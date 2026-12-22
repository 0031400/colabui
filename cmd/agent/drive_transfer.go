package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func downloadDriveFile(ctx context.Context, accessToken, fileID, destPath string, totalBytes int64, onProgress func(done, total int64, mbps, pct float64)) error {
	if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
		return err
	}
	partPath := destPath + ".part"
	_ = os.Remove(partPath)

	driveURL := fmt.Sprintf("https://www.googleapis.com/drive/v3/files/%s?alt=media", url.PathEscape(fileID))

	if totalBytes <= 0 {
		hReq, _ := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("https://www.googleapis.com/drive/v3/files/%s?fields=size", url.PathEscape(fileID)), nil)
		hReq.Header.Set("Authorization", "Bearer "+accessToken)
		if resp, err := apiClient.Do(hReq); err == nil {
			var meta struct {
				Size string `json:"size"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&meta)
			_ = resp.Body.Close()
			totalBytes, _ = strconv.ParseInt(meta.Size, 10, 64)
		}
	}

	t0 := time.Now()
	var downloaded atomic.Int64
	stopProg := make(chan struct{})
	if onProgress != nil {
		go func() {
			ticker := time.NewTicker(800 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stopProg:
					return
				case <-ticker.C:
					done := downloaded.Load()
					dt := time.Since(t0).Seconds()
					mbps := 0.0
					if dt > 0.05 {
						mbps = (float64(done) / (1024 * 1024)) / dt
					}
					pct := 0.0
					if totalBytes > 0 {
						pct = float64(done) * 100.0 / float64(totalBytes)
						if pct > 99.9 {
							pct = 99.9
						}
					}
					onProgress(done, totalBytes, mbps, pct)
				}
			}
		}()
	}

	cleanup := func(err error) error {
		close(stopProg)
		_ = os.Remove(partPath)
		return err
	}

	workers := 6
	if totalBytes < 32*1024*1024 || totalBytes <= 0 {
		workers = 1
	}

	if workers == 1 {
		req, err := http.NewRequestWithContext(ctx, "GET", driveURL, nil)
		if err != nil {
			return cleanup(err)
		}
		req.Header.Set("Authorization", "Bearer "+accessToken)
		resp, err := httpClient.Do(req)
		if err != nil {
			return cleanup(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return cleanup(fmt.Errorf("Drive HTTP %d", resp.StatusCode))
		}
		f, err := os.Create(partPath)
		if err != nil {
			return cleanup(err)
		}
		buf := make([]byte, 512*1024)
		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				if _, werr := f.Write(buf[:n]); werr != nil {
					_ = f.Close()
					return cleanup(werr)
				}
				downloaded.Add(int64(n))
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				_ = f.Close()
				return cleanup(rerr)
			}
		}
		_ = f.Close()
	} else {
		f, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0644)
		if err != nil {
			return cleanup(err)
		}
		if err := f.Truncate(totalBytes); err != nil {
			_ = f.Close()
			return cleanup(err)
		}
		_ = f.Close()

		partSize := (totalBytes + int64(workers) - 1) / int64(workers)
		dlCtx, dlCancel := context.WithCancel(ctx)
		defer dlCancel()

		var wg sync.WaitGroup
		var errMu sync.Mutex
		var firstErr error
		setErr := func(e error) {
			errMu.Lock()
			if firstErr == nil {
				firstErr = e
				dlCancel()
			}
			errMu.Unlock()
		}

		for i := 0; i < workers; i++ {
			start := int64(i) * partSize
			end := start + partSize - 1
			if end >= totalBytes {
				end = totalBytes - 1
			}
			if start > end {
				continue
			}
			wg.Add(1)
			go func(s, e int64) {
				defer wg.Done()
				req, err := http.NewRequestWithContext(dlCtx, "GET", driveURL, nil)
				if err != nil {
					setErr(err)
					return
				}
				req.Header.Set("Authorization", "Bearer "+accessToken)
				req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", s, e))
				resp, err := httpClient.Do(req)
				if err != nil {
					setErr(err)
					return
				}
				defer resp.Body.Close()
				if resp.StatusCode != 206 && resp.StatusCode != 200 {
					setErr(fmt.Errorf("Drive Range HTTP %d", resp.StatusCode))
					return
				}
				fh, err := os.OpenFile(partPath, os.O_WRONLY, 0644)
				if err != nil {
					setErr(err)
					return
				}
				defer fh.Close()
				offset := s
				buf := make([]byte, 1024*1024)
				for {
					n, rerr := resp.Body.Read(buf)
					if n > 0 {
						if _, werr := fh.WriteAt(buf[:n], offset); werr != nil {
							setErr(werr)
							return
						}
						offset += int64(n)
						downloaded.Add(int64(n))
					}
					if rerr == io.EOF {
						break
					}
					if rerr != nil {
						setErr(rerr)
						return
					}
				}
			}(start, end)
		}
		wg.Wait()
		if firstErr != nil {
			return cleanup(firstErr)
		}
	}

	close(stopProg)
	if err := os.Rename(partPath, destPath); err != nil {
		_ = os.Remove(partPath)
		return err
	}
	if onProgress != nil {
		dt := time.Since(t0).Seconds()
		mbps := 0.0
		if dt > 0.05 {
			mbps = (float64(downloaded.Load()) / (1024 * 1024)) / dt
		}
		onProgress(downloaded.Load(), totalBytes, mbps, 100.0)
	}
	return nil
}

type progressReader struct {
	r    io.Reader
	done *atomic.Int64
}

func (pr *progressReader) Read(p []byte) (int, error) {
	n, err := pr.r.Read(p)
	if n > 0 {
		pr.done.Add(int64(n))
	}
	return n, err
}

// uploadResumableToDrive streams localPath into Drive folderID (or updates existingFileID in-place).
func uploadResumableToDrive(ctx context.Context, accessToken, folderID, existingFileID, driveName, localPath string) (int, error) {
	return uploadResumableToDriveWithProgress(ctx, accessToken, folderID, existingFileID, driveName, localPath, nil)
}

func uploadResumableToDriveWithProgress(ctx context.Context, accessToken, folderID, existingFileID, driveName, localPath string, onProgress func(done, total int64, mbps, pct float64)) (int, error) {
	st, err := os.Stat(localPath)
	if err != nil {
		return 0, err
	}
	size := st.Size()
	mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(localPath)))
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	var initURL, method string
	var metaBytes []byte
	if existingFileID != "" {
		method = "PATCH"
		initURL = fmt.Sprintf("https://www.googleapis.com/upload/drive/v3/files/%s?uploadType=resumable", url.PathEscape(existingFileID))
		metaBytes = []byte("{}")
	} else {
		method = "POST"
		initURL = "https://www.googleapis.com/upload/drive/v3/files?uploadType=resumable"
		metaBytes, _ = json.Marshal(map[string]any{
			"name":    driveName,
			"parents": []string{folderID},
		})
	}

	initReq, err := http.NewRequestWithContext(ctx, method, initURL, bytes.NewReader(metaBytes))
	if err != nil {
		return 0, err
	}
	initReq.Header.Set("Authorization", "Bearer "+accessToken)
	initReq.Header.Set("Content-Type", "application/json; charset=UTF-8")
	initReq.Header.Set("X-Upload-Content-Type", mimeType)
	initReq.Header.Set("X-Upload-Content-Length", strconv.FormatInt(size, 10))

	initResp, err := apiClient.Do(initReq)
	if err != nil {
		return 0, err
	}
	loc := initResp.Header.Get("Location")
	status := initResp.StatusCode
	raw, _ := io.ReadAll(io.LimitReader(initResp.Body, 512))
	_ = initResp.Body.Close()
	if status < 200 || status >= 300 || loc == "" {
		return status, fmt.Errorf("drive resumable init HTTP %d: %s", status, strings.TrimSpace(string(raw)))
	}

	fh, err := os.Open(localPath)
	if err != nil {
		return 0, err
	}
	defer fh.Close()

	var uploaded atomic.Int64
	t0 := time.Now()
	stopProg := make(chan struct{})
	if onProgress != nil {
		go func() {
			ticker := time.NewTicker(800 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stopProg:
					return
				case <-ticker.C:
					done := uploaded.Load()
					dt := time.Since(t0).Seconds()
					mbps := 0.0
					if dt > 0.05 {
						mbps = (float64(done) / (1024 * 1024)) / dt
					}
					pct := 0.0
					if size > 0 {
						pct = float64(done) * 100.0 / float64(size)
						if pct > 99.9 {
							pct = 99.9
						}
					}
					onProgress(done, size, mbps, pct)
				}
			}
		}()
	}

	var bodyReader io.Reader = fh
	if onProgress != nil {
		bodyReader = &progressReader{r: fh, done: &uploaded}
	}
	putReq, err := http.NewRequestWithContext(ctx, "PUT", loc, bodyReader)
	if err != nil {
		close(stopProg)
		return 0, err
	}
	putReq.ContentLength = size
	putReq.Header.Set("Content-Type", mimeType)

	putResp, err := httpClient.Do(putReq)
	close(stopProg)
	if err != nil {
		return 0, err
	}
	putBody, _ := io.ReadAll(io.LimitReader(putResp.Body, 512))
	_ = putResp.Body.Close()
	if putResp.StatusCode < 200 || putResp.StatusCode >= 300 {
		return putResp.StatusCode, fmt.Errorf("drive upload PUT HTTP %d: %s", putResp.StatusCode, strings.TrimSpace(string(putBody)))
	}
	if onProgress != nil {
		dt := time.Since(t0).Seconds()
		mbps := 0.0
		if dt > 0.05 {
			mbps = (float64(size) / (1024 * 1024)) / dt
		}
		onProgress(size, size, mbps, 100.0)
	}
	return putResp.StatusCode, nil
}

func runPushModelToDrive(ctx context.Context, cmdID string, p CommandPayload) {
	if strings.Contains(p.Category, "..") || strings.Contains(p.Category, "/") ||
		strings.Contains(p.Filename, "..") || strings.Contains(p.Filename, "/") || p.Filename == "" {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "非法模型路径"})
		return
	}
	localPath := filepath.Join("/content/ComfyUI/models", p.Category, p.Filename)
	if _, err := os.Stat(localPath); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "本地模型文件不存在: " + err.Error()})
		return
	}

	body, _ := json.Marshal(map[string]any{"category": p.Category, "filename": p.Filename})
	u := fmt.Sprintf("%s/api/agent/models/upload-target?%s", publicURL, authQuery())
	req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(body))
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := apiClient.Do(req)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "获取 Drive 上传目标失败: " + err.Error()})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: fmt.Sprintf("upload-target HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))})
		return
	}
	var target struct {
		AccessToken string `json:"access_token"`
		FolderID    string `json:"folder_id"`
		FileID      string `json:"file_id"`
		Name        string `json:"name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&target); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}

	_, err = uploadResumableToDriveWithProgress(ctx, target.AccessToken, target.FolderID, target.FileID, target.Name, localPath, func(done, total int64, mbps, pct float64) {
		postEvent(cmdID, AgentEvent{
			Type:       "progress",
			BytesDone:  done,
			TotalBytes: total,
			SpeedMBps:  mbps,
			Percent:    pct,
		})
	})
	if err != nil {
		canceled := errors.Is(err, context.Canceled) || ctx.Err() != nil
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Canceled: canceled, Error: err.Error()})
		return
	}
	postEvent(cmdID, AgentEvent{Type: "done", OK: true})
}

// downloadURLToFile streams a remote HTTP URL (with optional Bearer token) to destPath with progress logs.
func downloadURLToFile(ctx context.Context, rawURL, bearerToken, destPath string, logLine func(string)) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "ColabUI-Agent/1.0")
	if strings.TrimSpace(bearerToken) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(bearerToken))
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return 0, fmt.Errorf("远程下载 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	total := resp.ContentLength
	f, err := os.Create(destPath)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	var written int64
	t0 := time.Now()
	lastLog := time.Now()
	lastPct := -15.0
	buf := make([]byte, 1024*1024)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return written, werr
			}
			written += int64(n)
			if total > 0 {
				pct := float64(written) * 100.0 / float64(total)
				if pct-lastPct >= 15.0 || time.Since(lastLog) >= 5*time.Second {
					lastPct = pct
					lastLog = time.Now()
					mbps := (float64(written) / (1024 * 1024)) / maxFloat(time.Since(t0).Seconds(), 0.1)
					logLine(fmt.Sprintf("  拉取进度: %.0f%% (%.1f / %.1f MB · %.1f MB/s)", pct, float64(written)/(1024*1024), float64(total)/(1024*1024), mbps))
				}
			} else if time.Since(lastLog) >= 5*time.Second {
				lastLog = time.Now()
				mbps := (float64(written) / (1024 * 1024)) / maxFloat(time.Since(t0).Seconds(), 0.1)
				logLine(fmt.Sprintf("  已拉取 %.1f MB (%.1f MB/s)", float64(written)/(1024*1024), mbps))
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return written, rerr
		}
	}
	if written <= 0 {
		return 0, errors.New("下载内容为空")
	}
	return written, nil
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
