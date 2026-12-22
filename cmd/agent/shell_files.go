package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

var ansiCleanRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07]*\x07|\[[0-9]{1,3}(?:;[0-9]{1,3})*m`)

func cleanLogText(raw string) string {
	// Normalize \r overwrites (tqdm progress bars) line by line
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(raw, "\n")
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		if idx := strings.LastIndexByte(ln, '\r'); idx >= 0 {
			ln = ln[idx+1:]
		}
		ln = ansiCleanRe.ReplaceAllString(ln, "")
		out = append(out, ln)
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n")
}

const (
	shellMarker    = "__COLABUI_CWD_MARKER__:"
	maxReadBytes   = 512 * 1024
	maxBinaryBytes = 20 * 1024 * 1024
)

func runShellExec(ctx context.Context, cmdID string, p CommandPayload) {
	cwd := strings.TrimSpace(p.CWD)
	if cwd == "" {
		cwd = "/content"
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		cwd = "/content"
	}
	script := p.Script
	if strings.TrimSpace(script) == "" {
		postEvent(cmdID, AgentEvent{Type: "done", OK: true, Data: map[string]any{"stdout": "", "stderr": "", "exit_code": 0, "cwd": cwd}})
		return
	}

	execCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	wrapped := script + "\n__ec=$?\nprintf '\\n" + shellMarker + "%s\\n' \"$PWD\"\nexit $__ec"
	cmd := exec.CommandContext(execCtx, "bash", "-c", wrapped)
	cmd.Dir = cwd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	go func() {
		<-execCtx.Done()
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}()

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}

	outStr := stdoutBuf.String()
	newCWD := cwd
	if idx := strings.LastIndex(outStr, "\n"+shellMarker); idx >= 0 {
		tail := strings.TrimSpace(outStr[idx+1+len(shellMarker):])
		if lineEnd := strings.IndexByte(tail, '\n'); lineEnd >= 0 {
			tail = strings.TrimSpace(tail[:lineEnd])
		}
		if tail != "" {
			newCWD = tail
		}
		outStr = outStr[:idx]
	} else if strings.HasPrefix(outStr, shellMarker) {
		tail := strings.TrimSpace(outStr[len(shellMarker):])
		if tail != "" {
			newCWD = tail
		}
		outStr = ""
	}

	errStr := stderrBuf.String()
	if execCtx.Err() == context.DeadlineExceeded {
		errStr += "\n[命令超时（60s）已中止]"
	}
	if len(outStr) > maxReadBytes {
		outStr = outStr[len(outStr)-maxReadBytes:]
	}
	if len(errStr) > maxReadBytes {
		errStr = errStr[len(errStr)-maxReadBytes:]
	}

	postEvent(cmdID, AgentEvent{
		Type: "done",
		OK:   true,
		Data: map[string]any{
			"stdout":    outStr,
			"stderr":    errStr,
			"exit_code": exitCode,
			"cwd":       newCWD,
		},
	})
}

func runTailLog(cmdID string, p CommandPayload) {
	lines := p.Lines
	if lines <= 0 || lines > 1000 {
		lines = 200
	}
	src := strings.ToLower(strings.TrimSpace(p.Source))
	logPath := "/tmp/comfyui.log"
	if src == "agent" {
		logPath = "/tmp/colab-agent.log"
	} else if src == "gguf" {
		logPath = "/tmp/gguf_dl.log"
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		// Fallback check if ComfyUI wrote elsewhere
		postEvent(cmdID, AgentEvent{
			Type: "done",
			OK:   true,
			Data: map[string]any{"path": logPath, "content": "", "missing": true, "error": err.Error()},
		})
		return
	}
	all := strings.Split(cleanLogText(string(data)), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	postEvent(cmdID, AgentEvent{
		Type: "done",
		OK:   true,
		Data: map[string]any{"path": logPath, "content": strings.Join(all, "\n"), "line_count": len(all)},
	})
}

func normalizeFSPath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "/content"
	}
	return filepath.Clean(p)
}

func runFSList(cmdID string, p CommandPayload) {
	dir := normalizeFSPath(p.Path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	items := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		info, iErr := e.Info()
		size := int64(0)
		mod := ""
		mode := ""
		if iErr == nil {
			size = info.Size()
			mod = info.ModTime().UTC().Format("2006-01-02 15:04:05")
			mode = info.Mode().String()
		}
		items = append(items, map[string]any{
			"name":     e.Name(),
			"path":     filepath.Join(dir, e.Name()),
			"is_dir":   e.IsDir(),
			"size":     size,
			"mod_time": mod,
			"mode":     mode,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		di, _ := items[i]["is_dir"].(bool)
		dj, _ := items[j]["is_dir"].(bool)
		if di != dj {
			return di
		}
		ni, _ := items[i]["name"].(string)
		nj, _ := items[j]["name"].(string)
		return strings.ToLower(ni) < strings.ToLower(nj)
	})
	parent := filepath.Dir(dir)
	postEvent(cmdID, AgentEvent{
		Type: "done",
		OK:   true,
		Data: map[string]any{"path": dir, "parent": parent, "items": items},
	})
}

func runFSRead(cmdID string, p CommandPayload) {
	target := normalizeFSPath(p.Path)
	st, err := os.Stat(target)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	if st.IsDir() {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "目标是一个目录"})
		return
	}
	fh, err := os.Open(target)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	defer fh.Close()
	buf := make([]byte, maxReadBytes)
	n, _ := fh.Read(buf)
	truncated := st.Size() > int64(n)
	postEvent(cmdID, AgentEvent{
		Type: "done",
		OK:   true,
		Data: map[string]any{
			"path":      target,
			"size":      st.Size(),
			"truncated": truncated,
			"content":   string(buf[:n]),
		},
	})
}

func runFSWrite(cmdID string, p CommandPayload) {
	target := normalizeFSPath(p.Path)
	if target == "/" {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "非法路径"})
		return
	}
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	if err := os.WriteFile(target, []byte(p.Content), 0644); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	postEvent(cmdID, AgentEvent{Type: "done", OK: true, Data: map[string]any{"path": target, "size": len(p.Content)}})
}

func runFSMkdir(cmdID string, p CommandPayload) {
	target := normalizeFSPath(p.Path)
	if err := os.MkdirAll(target, 0755); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	postEvent(cmdID, AgentEvent{Type: "done", OK: true, Data: map[string]any{"path": target}})
}

func runFSDelete(cmdID string, p CommandPayload) {
	target := normalizeFSPath(p.Path)
	if target == "/" || target == "/content" || target == "/content/ComfyUI" {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "受保护目录，禁止删除"})
		return
	}
	if err := os.RemoveAll(target); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	postEvent(cmdID, AgentEvent{Type: "done", OK: true, Data: map[string]any{"path": target}})
}

func runFSDownload(cmdID string, p CommandPayload) {
	target := normalizeFSPath(p.Path)
	st, err := os.Stat(target)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	if st.IsDir() {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "暂不支持直接下载目录"})
		return
	}
	if st.Size() > maxBinaryBytes {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: fmt.Sprintf("文件超过 %.0f MB，请用 WebShell 或 Drive 同步", float64(maxBinaryBytes)/(1024*1024))})
		return
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	postEvent(cmdID, AgentEvent{
		Type: "done",
		OK:   true,
		Data: map[string]any{
			"name":        filepath.Base(target),
			"size":        st.Size(),
			"data_base64": base64.StdEncoding.EncodeToString(raw),
		},
	})
}

func runFSUpload(cmdID string, p CommandPayload) {
	target := normalizeFSPath(p.Path)
	if target == "/" {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "非法路径"})
		return
	}
	raw, err := base64.StdEncoding.DecodeString(p.DataBase64)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "base64 解码失败: " + err.Error()})
		return
	}
	if len(raw) > maxBinaryBytes {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "文件超过 20 MB 限制"})
		return
	}
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	if err := os.WriteFile(target, raw, 0644); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	postEvent(cmdID, AgentEvent{Type: "done", OK: true, Data: map[string]any{"path": target, "size": len(raw)}})
}
