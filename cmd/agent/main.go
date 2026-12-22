package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
)

const workflowLocalRoot = "/content/ComfyUI/user/default/workflows"
const pluginLocalRoot = "/content/ComfyUI/custom_nodes"

var (
	publicURL = strings.TrimRight(os.Getenv("AGENT_PUBLIC_URL"), "/")
	account   = os.Getenv("AGENT_ACCOUNT")
	sid       = os.Getenv("AGENT_SID")
	token     = os.Getenv("AGENT_TOKEN")
	comfyHost = envOr("COMFY_HOST", "127.0.0.1")
	comfyPort = envOr("COMFY_PORT", "8188")

	modelCategories = []string{
		"checkpoints",
		"diffusion_models",
		"text_encoders",
		"clip_vision",
		"vae",
		"loras",
		"controlnet",
		"upscale_models",
		"embeddings",
	}

	activeMu   sync.Mutex
	activeCmds = make(map[string]context.CancelFunc)
	httpClient = &http.Client{Timeout: 0}
	apiClient  = &http.Client{Timeout: 20 * time.Second}

	autoSyncOutputs atomic.Bool
	syncedOutputs   atomic.Int64
	outputSyncMu    sync.Mutex
	seenOutputs     = make(map[string]outputFileSig)
	uploadedOutputs = make(map[string]outputFileSig)

	workflowSyncMu    sync.Mutex
	workflowsPulled   atomic.Bool
	seenWorkflows     = make(map[string]outputFileSig)
	uploadedWorkflows = make(map[string]outputFileSig)
)

type outputFileSig struct {
	size    int64
	modUnix int64
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func authQuery() string {
	return fmt.Sprintf("account=%s&sid=%s&token=%s", url.QueryEscape(account), url.QueryEscape(sid), url.QueryEscape(token))
}

type CommandPayload struct {
	Action        string  `json:"action"` // exec | start_comfyui | stop_comfyui | generate_comfyui | download_to_drive | sync_model | list_models | delete_model | set_output_sync | sync_outputs_now
	Script        string  `json:"script,omitempty"`
	AccessToken   string  `json:"access_token,omitempty"`
	FileID        string  `json:"file_id,omitempty"`
	Category      string  `json:"category,omitempty"`
	Filename      string  `json:"filename,omitempty"`
	TotalBytes    int64   `json:"total_bytes,omitempty"`
	ComfyZipID    string  `json:"comfy_zip_id,omitempty"`
	ComfyZipSz    int64   `json:"comfy_zip_size,omitempty"`
	ComfyWheelsID string  `json:"comfy_wheels_id,omitempty"`
	ComfyWheelsSz int64   `json:"comfy_wheels_size,omitempty"`
	Enabled       *bool   `json:"enabled,omitempty"`
	URL           string  `json:"url,omitempty"`
	BearerToken   string  `json:"bearer_token,omitempty"`
	Checkpoint    string  `json:"checkpoint,omitempty"`
	CkptFileID    string  `json:"ckpt_file_id,omitempty"`
	CkptSize      int64   `json:"ckpt_size,omitempty"`
	Prompt        string  `json:"prompt,omitempty"`
	NegPrompt     string  `json:"neg_prompt,omitempty"`
	Width         int     `json:"width,omitempty"`
	Height        int     `json:"height,omitempty"`
	Steps         int     `json:"steps,omitempty"`
	CFG           float64  `json:"cfg,omitempty"`
	Seed          int64    `json:"seed,omitempty"`
	WorkflowFiles []string `json:"workflow_files,omitempty"`
	PluginFiles   []string `json:"plugin_files,omitempty"`
	InstallDeps   bool     `json:"install_deps,omitempty"`
	Overwrite     bool     `json:"overwrite,omitempty"`
	CWD           string   `json:"cwd,omitempty"`
	Path          string   `json:"path,omitempty"`
	Content       string   `json:"content,omitempty"`
	DataBase64    string   `json:"data_base64,omitempty"`
	Source        string   `json:"source,omitempty"`
	Lines         int      `json:"lines,omitempty"`
	TaskID        string   `json:"task_id,omitempty"`
	SourceType    string   `json:"source_type,omitempty"`
	Model         string   `json:"model,omitempty"`
	ComputeType   string   `json:"compute_type,omitempty"`
	Language      string   `json:"language,omitempty"`
	VADFilter     *bool    `json:"vad_filter,omitempty"`
	InitialPrompt string   `json:"initial_prompt,omitempty"`
}

type AgentEvent struct {
	Type       string         `json:"type"` // log | progress | data | done
	Log        string         `json:"log,omitempty"`
	BytesDone  int64          `json:"bytes_done,omitempty"`
	TotalBytes int64          `json:"total_bytes,omitempty"`
	SpeedMBps  float64        `json:"speed_mbps,omitempty"`
	Percent    float64        `json:"percent,omitempty"`
	OK         bool           `json:"ok,omitempty"`
	Canceled   bool           `json:"canceled,omitempty"`
	Error      string         `json:"error,omitempty"`
	Data       map[string]any `json:"data,omitempty"`
}

func postEvent(cmdID string, ev AgentEvent) {
	b, _ := json.Marshal(ev)
	u := fmt.Sprintf("%s/api/agent/cmd/%s/event?%s", publicURL, url.PathEscape(cmdID), authQuery())
	req, err := http.NewRequest("POST", u, bytes.NewReader(b))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := apiClient.Do(req)
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

func comfyAlive() bool {
	c := &http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(fmt.Sprintf("http://%s:%s/system_stats", comfyHost, comfyPort))
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == 200
}

func probeGPU() (string, int, int) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=name,memory.used,memory.total", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return "", 0, 0
	}
	line := strings.TrimSpace(strings.Split(string(out), "\n")[0])
	parts := strings.Split(line, ",")
	if len(parts) < 3 {
		return "", 0, 0
	}
	used, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
	total, _ := strconv.Atoi(strings.TrimSpace(parts[2]))
	return strings.TrimSpace(parts[0]), used, total
}

func probeDisk() (float64, float64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs("/content", &st); err != nil {
		return 0, 0
	}
	total := float64(st.Blocks*uint64(st.Bsize)) / (1024 * 1024 * 1024)
	free := float64(st.Bavail*uint64(st.Bsize)) / (1024 * 1024 * 1024)
	return free, total
}

func heartbeatLoop() {
	for {
		gpuName, vramUsed, vramTotal := probeGPU()
		diskFree, diskTotal := probeDisk()
		_, errStat := os.Stat("/content/ComfyUI/main.py")
		payload := map[string]any{
			"comfy_running":   comfyAlive(),
			"comfy_installed": errStat == nil,
			"gpu_name":        gpuName,
			"vram_used_mb":    vramUsed,
			"vram_total_mb":   vramTotal,
			"disk_free_gb":    diskFree,
			"disk_total_gb":   diskTotal,
			"synced_outputs":  syncedOutputs.Load(),
		}
		b, _ := json.Marshal(payload)
		u := fmt.Sprintf("%s/api/agent/heartbeat?%s", publicURL, authQuery())
		req, err := http.NewRequest("POST", u, bytes.NewReader(b))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			if resp, err := apiClient.Do(req); err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
		}
		time.Sleep(5 * time.Second)
	}
}

func handleCommand(cmdID, b64 string) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "decode payload: " + err.Error()})
		return
	}
	var p CommandPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "parse payload: " + err.Error()})
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	activeMu.Lock()
	activeCmds[cmdID] = cancel
	activeMu.Unlock()
	defer func() {
		cancel()
		activeMu.Lock()
		delete(activeCmds, cmdID)
		activeMu.Unlock()
	}()

	switch p.Action {
	case "start_comfyui":
		runStartComfyUI(ctx, cmdID, p)
	case "generate_comfyui":
		runGenerateComfyUI(ctx, cmdID, p)
	case "download_to_drive":
		runDownloadToDrive(ctx, cmdID, p)
	case "stop_comfyui":
		_ = exec.Command("pkill", "-f", "ComfyUI/main.py").Run()
		_ = exec.Command("pkill", "-f", "main.py --listen").Run()
		postEvent(cmdID, AgentEvent{Type: "done", OK: true})
	case "list_models":
		runListModels(cmdID)
	case "delete_model":
		runDeleteModel(cmdID, p)
	case "set_output_sync":
		if p.Enabled != nil {
			autoSyncOutputs.Store(*p.Enabled)
			log.Printf("[output-sync] auto_sync_outputs=%v", *p.Enabled)
		}
		postEvent(cmdID, AgentEvent{Type: "done", OK: true})
	case "sync_outputs_now":
		n, errMsg := scanAndUploadOutputs(true)
		if errMsg != "" {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: errMsg, Data: map[string]any{"uploaded": n}})
		} else {
			postEvent(cmdID, AgentEvent{Type: "done", OK: true, Data: map[string]any{"uploaded": n}})
		}
	case "push_model":
		runPushModelToDrive(ctx, cmdID, p)
	case "list_workflows":
		runListWorkflows(cmdID)
	case "pull_workflows":
		pulled, skipped, err := pullWorkflowsSelected(p.WorkflowFiles, p.Overwrite)
		if err != nil {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		} else {
			postEvent(cmdID, AgentEvent{Type: "done", OK: true, Data: map[string]any{"pulled": pulled, "skipped": skipped}})
		}
	case "archive_workflows":
		archived, err := archiveWorkflowsToDrive(p.WorkflowFiles)
		if err != nil {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error(), Data: map[string]any{"archived": archived}})
		} else {
			postEvent(cmdID, AgentEvent{Type: "done", OK: true, Data: map[string]any{"archived": archived}})
		}
	case "list_plugins":
		runListPlugins(cmdID)
	case "whisper_transcribe":
		runWhisperTranscribe(ctx, cmdID, p)
	case "whisper_setup":
		runWhisperSetup(ctx, cmdID, p)
	case "pull_plugins":
		pulled, skipped, err := pullPluginsFromDrive(ctx, p.PluginFiles, p.Overwrite, p.InstallDeps)
		if err != nil {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error(), Data: map[string]any{"pulled": pulled, "skipped": skipped}})
		} else {
			postEvent(cmdID, AgentEvent{Type: "done", OK: true, Data: map[string]any{"pulled": pulled, "skipped": skipped}})
		}
	case "archive_plugins":
		archived, err := archivePluginsToDrive(ctx, p.PluginFiles)
		if err != nil {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error(), Data: map[string]any{"archived": archived}})
		} else {
			postEvent(cmdID, AgentEvent{Type: "done", OK: true, Data: map[string]any{"archived": archived}})
		}
	case "shell_exec":
		runShellExec(ctx, cmdID, p)
	case "tail_log":
		runTailLog(cmdID, p)
	case "fs_list":
		runFSList(cmdID, p)
	case "fs_read":
		runFSRead(cmdID, p)
	case "fs_write":
		runFSWrite(cmdID, p)
	case "fs_mkdir":
		runFSMkdir(cmdID, p)
	case "fs_delete":
		runFSDelete(cmdID, p)
	case "fs_download":
		runFSDownload(cmdID, p)
	case "fs_upload":
		runFSUpload(cmdID, p)
	case "sync_model":
		if strings.Contains(p.Category, "..") || strings.Contains(p.Category, "/") ||
			strings.Contains(p.Filename, "..") || strings.Contains(p.Filename, "/") || p.Filename == "" {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "非法模型路径"})
			return
		}
		dest := filepath.Join("/content/ComfyUI/models", p.Category, p.Filename)
		err := downloadDriveFile(ctx, p.AccessToken, p.FileID, dest, p.TotalBytes, func(done, total int64, mbps, pct float64) {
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
	case "exec":
		cmd := exec.CommandContext(ctx, "bash", "-c", p.Script)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
			return
		}
		cmd.Stderr = cmd.Stdout
		if err := cmd.Start(); err != nil {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
			return
		}
		go func() {
			<-ctx.Done()
			if cmd.Process != nil {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
		}()
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			postEvent(cmdID, AgentEvent{Type: "log", Log: sc.Text()})
		}
		if err := cmd.Wait(); err != nil {
			canceled := ctx.Err() != nil
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Canceled: canceled, Error: err.Error()})
			return
		}
		postEvent(cmdID, AgentEvent{Type: "done", OK: true})
	default:
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "unknown action: " + p.Action})
	}
}

func main() {
	if publicURL == "" || account == "" || sid == "" || token == "" {
		log.Fatal("missing AGENT_PUBLIC_URL / AGENT_ACCOUNT / AGENT_SID / AGENT_TOKEN")
	}
	autoSyncOutputs.Store(true)
	log.Printf("[colab-agent] starting for %s/%s -> %s", account, sid, publicURL)

	go heartbeatLoop()
	go outputWatcherLoop()
	go workflowWatcherLoop()

	for {
		ctrlURL := fmt.Sprintf("%s/api/tunnel/control?%s", toWSURL(publicURL), authQuery())
		dialer := websocket.Dialer{
			HandshakeTimeout: 15 * time.Second,
		}
		ws, _, err := dialer.Dial(ctrlURL, nil)
		if err != nil {
			log.Printf("[colab-agent] ws control connect error: %v", err)
			time.Sleep(2 * time.Second)
			continue
		}

		log.Printf("[colab-agent] connected to ws control channel")
		_ = ws.SetReadDeadline(time.Now().Add(60 * time.Second))
		ws.SetPingHandler(func(appData string) error {
			_ = ws.SetReadDeadline(time.Now().Add(60 * time.Second))
			return ws.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(5*time.Second))
		})

		for {
			msgType, data, err := ws.ReadMessage()
			if err != nil {
				break
			}
			_ = ws.SetReadDeadline(time.Now().Add(60 * time.Second))
			if msgType != websocket.TextMessage {
				continue
			}
			line := strings.TrimSpace(string(data))
			if line == "" || line == "PING" {
				continue
			}
			if strings.HasPrefix(line, "DIAL ") {
				cid := strings.TrimSpace(strings.TrimPrefix(line, "DIAL "))
				go handleDial(cid)
			} else if strings.HasPrefix(line, "PTY ") {
				parts := strings.Fields(strings.TrimPrefix(line, "PTY "))
				if len(parts) >= 3 {
					go handlePTY(parts[0], parts[1], parts[2])
				}
			} else if strings.HasPrefix(line, "LOGTAIL ") {
				parts := strings.Fields(strings.TrimPrefix(line, "LOGTAIL "))
				if len(parts) >= 2 {
					go handleLogTail(parts[0], parts[1])
				}
			} else if strings.HasPrefix(line, "CMD ") {
				parts := strings.SplitN(strings.TrimPrefix(line, "CMD "), " ", 2)
				if len(parts) == 2 {
					go handleCommand(parts[0], parts[1])
				}
			} else if strings.HasPrefix(line, "KILL ") {
				cmdID := strings.TrimSpace(strings.TrimPrefix(line, "KILL "))
				activeMu.Lock()
				if cancel, ok := activeCmds[cmdID]; ok {
					cancel()
				}
				activeMu.Unlock()
			}
		}
		_ = ws.Close()
		log.Printf("[colab-agent] ws control disconnected, retrying in 2s...")
		time.Sleep(2 * time.Second)
	}
}
