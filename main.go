package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		next.ServeHTTP(w, r)
	})
}

func main() {
	baseDir := "/home/lxz/service/colabui"
	if envDir := os.Getenv("COLABUI_DIR"); envDir != "" {
		baseDir = envDir
	}

	auth, initPass, err := NewAuthManager(baseDir)
	if err != nil {
		log.Fatalf("init auth: %v", err)
	}
	if len(os.Args) >= 2 && os.Args[1] == "set-admin-password" {
		var newPass string
		if len(os.Args) >= 3 {
			newPass = os.Args[2]
		} else {
			fmt.Print("请输入新的 admin 密码（至少 8 位）: ")
			var buf [256]byte
			n, _ := os.Stdin.Read(buf[:])
			newPass = strings.TrimSpace(string(buf[:n]))
		}
		if err := auth.ForceSetPassword(newPass); err != nil {
			fmt.Fprintf(os.Stderr, "设置失败: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("已更新 admin (%s) 密码，写入 %s/config.json\n", auth.Config().Username, baseDir)
		return
	}

	if initPass != "" {
		fmt.Printf("\n========================================\n")
		fmt.Printf("ColabUI 首次初始化完成！\n")
		fmt.Printf("管理员账号: %s\n", auth.Config().Username)
		fmt.Printf("初始随机密码: %s\n", initPass)
		fmt.Printf("配置文件: %s/config.json\n", baseDir)
		fmt.Printf("========================================\n\n")
	}

	var dbStore *DBStore
	if dsn := strings.TrimSpace(auth.Config().MySQLDSN); dsn != "" {
		s, dbErr := OpenDBStore(dsn, auth.Config().EncryptionKey)
		if dbErr != nil {
			log.Printf("[mysql] init failed (continuing without DB): %v", dbErr)
		} else {
			dbStore = s
			defer dbStore.Close()
			auth.SetDB(dbStore)
			log.Printf("[mysql] connected & schema migrated successfully")
		}
	}
	googleAuth := NewGoogleAuthHandler(auth, dbStore)
	userAccounts := NewUserAccountHandler(auth, dbStore, googleAuth)

	colab := NewColabManager(baseDir)
	colab.SetDB(dbStore)
	colab.SetMasterEmail(auth.Config().MasterGoogleEmail)
	drive := NewDriveManager(baseDir)
	drive.SetDB(dbStore, auth.Config().MasterGoogleEmail)
	googleAuth.SetDrive(drive)
	tunnels := NewTunnelManager(baseDir)
	jobs := NewJobManager(baseDir, colab, drive, tunnels, auth)
	jobs.SetDB(dbStore)
	jobs.SetUserAccounts(userAccounts)
	syncQueue := NewSyncQueueManager(drive, tunnels)
	whisper := NewWhisperManager(baseDir, tunnels, auth)
	whisper.SetMultiUser(dbStore, userAccounts)
	keepalive := NewKeepaliveManager(baseDir, colab, 4*time.Minute)
	keepalive.Start()
	defer keepalive.Stop()

	// Recover Colab runtime state & warm Drive cache immediately on startup
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		accs, err := colab.ListAccounts(ctx, true)
		if err != nil {
			log.Printf("[recovery] failed to scan accounts: %v", err)
		} else {
			for _, a := range accs {
				log.Printf("[recovery] account=%s has_token=%v balance=%q active_sessions=%d",
					a.Name, a.HasToken, a.Balance, len(a.Sessions))
				for _, s := range a.Sessions {
					if !s.Orphan && s.Name != "?" && s.Name != "" {
						keepalive.Ensure(a.Name, s.Name)
					}
				}
			}
		}
		_, _ = drive.Quota(ctx, true)
		_, _ = drive.Models(ctx, true)
		_, _ = drive.Outputs(ctx, true)
		log.Printf("[recovery] Drive cache warmed")
	}()

	enrichAccount := func(a *AccountStatus) {
		seen := make(map[string]bool)
		for j := range a.Sessions {
			s := &a.Sessions[j]
			if !s.Orphan && s.Name != "?" && s.Name != "" {
				seen[s.Name] = true
				key := a.Name + "/" + s.Name
				s.AgentOnline = tunnels.IsConnected(key)
				s.Telemetry = tunnels.GetTelemetry(key)
				if s.Telemetry != nil {
					s.ComfyRunning = s.Telemetry.ComfyRunning
				} else {
					s.ComfyRunning = colab.IsComfyRunning(a.Name, s.Name)
				}
				s.TunnelEnabled = tunnels.IsProxyEnabled(key)
				s.TunnelConnected = s.TunnelEnabled && s.AgentOnline
				s.AutoSyncOutputs = tunnels.IsAutoSyncOutputs(key)
				s.ProxyPath = fmt.Sprintf("/comfyui/%s/%s/", a.Name, s.Name)
				keepalive.Ensure(a.Name, s.Name)
				ka := keepalive.Status(a.Name, s.Name)
				s.KeepaliveEnabled = ka.Enabled
				s.KeepaliveCount = ka.Count
				s.KeepaliveLastAt = ka.LastPingAt
				s.KeepaliveError = ka.LastError
			}
		}
		for _, tr := range tunnels.ListPublic() {
			if tr.Account == a.Name && tr.Connected && !seen[tr.SID] {
				hw := tr.Hardware
				if hw == "" && tr.Telemetry != nil && tr.Telemetry.GPUName != "" {
					hw = tr.Telemetry.GPUName
				}
				if hw == "" {
					hw = "CPU"
				}
				comfyRun := false
				if tr.Telemetry != nil {
					comfyRun = tr.Telemetry.ComfyRunning
				}
				keepalive.Ensure(tr.Account, tr.SID)
				ka := keepalive.Status(tr.Account, tr.SID)
				a.Sessions = append(a.Sessions, ColabSession{
					Name:             tr.SID,
					Endpoint:         "agent-connected",
					Hardware:         hw,
					AgentOnline:      true,
					ComfyRunning:     comfyRun,
					TunnelEnabled:    tr.ProxyEnabled,
					TunnelConnected:  tr.ProxyEnabled,
					AutoSyncOutputs:  !tr.AutoSyncOff,
					KeepaliveEnabled: ka.Enabled,
					KeepaliveCount:   ka.Count,
					KeepaliveLastAt:  ka.LastPingAt,
					KeepaliveError:   ka.LastError,
					ProxyPath:        fmt.Sprintf("/comfyui/%s/%s/", tr.Account, tr.SID),
					Telemetry:        tr.Telemetry,
				})
			}
		}
	}

	isAdminUser := func(r *http.Request) bool {
		_, ok := auth.CurrentLocalAdmin(r)
		return ok
	}

	canAccessAccount := func(r *http.Request, acc string) bool {
		if u, ok := auth.CurrentGoogleUser(r); ok {
			return UserOwnsAccount(u.ID, acc)
		}
		return true
	}

	requireAccountAccess := func(param string, next http.HandlerFunc) http.HandlerFunc {
		return auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
			acc := r.PathValue(param)
			if !canAccessAccount(r, acc) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "无权操作该账号"})
				return
			}
			next(w, r)
		})
	}

	agentKeyAccount := func(key string) string {
		if idx := strings.IndexByte(key, '/'); idx > 0 {
			return key[:idx]
		}
		return key
	}

	mux := http.NewServeMux()

	// Auth routes
	mux.HandleFunc("POST /api/auth/login", auth.HandleLogin)
	mux.HandleFunc("POST /api/auth/logout", auth.HandleLogout)
	mux.HandleFunc("GET /api/auth/me", auth.HandleMe)
	mux.HandleFunc("GET /auth/google/login", googleAuth.HandleLogin)
	mux.HandleFunc("GET /auth/google/bind-drive", googleAuth.HandleBindDrive)
	mux.HandleFunc("GET /auth/google/bind-master-drive", googleAuth.HandleBindMasterDrive)
	mux.HandleFunc("GET /auth/google/callback", googleAuth.HandleCallback)
	mux.HandleFunc("POST /api/auth/delete-account", googleAuth.HandleDeleteAccount)
	mux.HandleFunc("GET /api/user/accounts", userAccounts.HandleList)
	mux.HandleFunc("POST /api/user/accounts/colab/start", userAccounts.HandleStartColabBind)
	mux.HandleFunc("POST /api/user/accounts/colab/complete", userAccounts.HandleCompleteColabBind)
	mux.HandleFunc("POST /api/user/accounts/{id}/{kind}/unbind", userAccounts.HandleUnbind)
	mux.HandleFunc("DELETE /api/user/accounts/{id}", userAccounts.HandleDeleteSubAccount)
	mux.HandleFunc("PUT /api/user/storage", userAccounts.HandleSaveStorage)
	mux.HandleFunc("POST /api/auth/password", auth.RequireAuth(auth.HandleChangePassword))

	// Config routes (public_url for reverse tunnel)
	mux.HandleFunc("GET /api/config", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		cfg := auth.Config()
		writeJSON(w, http.StatusOK, map[string]any{
			"public_url":     cfg.PublicURL,
			"active_account": cfg.ActiveAccount,
			"listen":         cfg.Listen,
		})
	}))

	mux.HandleFunc("POST /api/config", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !isAdminUser(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "仅管理员可修改全局服务配置"})
			return
		}
		var req struct {
			PublicURL string `json:"public_url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		if err := auth.SetPublicURL(req.PublicURL); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"public_url": auth.Config().PublicURL,
		})
	}))

	// Reverse-dial tunnel & Go agent endpoints (authenticated by per-session secret token)
	mux.HandleFunc("GET /api/tunnel/control", tunnels.HandleControl)
	mux.HandleFunc("GET /api/tunnel/data", tunnels.HandleData)
	mux.HandleFunc("GET /api/agent/binary", tunnels.HandleAgentBinary)
	whisper.RegisterRoutes(mux)
	mux.HandleFunc("GET /api/agent/whisper/assets", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := tunnels.VerifyAgentRequest(r); !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		res, err := drive.WhisperAssetsForAgent(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("GET /api/whisper/drive-assets", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		res, err := drive.WhisperAssetsForAgent(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"models": res.Models,
			"wheels": res.Wheels,
		})
	}))
	mux.HandleFunc("POST /api/agent/whisper/upload-target", func(w http.ResponseWriter, r *http.Request) {
		key, ok := tunnels.VerifyAgentRequest(r)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if _, _, isUser := parseUserScopedAccount(agentKeyAccount(key)); isUser {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "普通用户会话仅可读取公共 Whisper 模型/Wheels，不可回传主仓"})
			return
		}
		var req struct {
			Subdir   string `json:"subdir"`
			Filename string `json:"filename"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid body"})
			return
		}
		res, err := drive.WhisperUploadTarget(r.Context(), req.Subdir, req.Filename)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/agent/heartbeat", tunnels.HandleHeartbeat)
	mux.HandleFunc("POST /api/agent/cmd/{id}/event", tunnels.HandleAgentEvent)
	mux.HandleFunc("POST /api/agent/output/upload-target", func(w http.ResponseWriter, r *http.Request) {
		key, ok := tunnels.VerifyAgentRequest(r)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			Subdir       string `json:"subdir"`
			ForceRefresh bool   `json:"force_refresh"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if uid, _, isUser := parseUserScopedAccount(agentKeyAccount(key)); isUser {
			target, err := userAccounts.EnsureUserOutputTarget(r.Context(), uid, req.Subdir)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, target)
			return
		}
		target, err := drive.EnsureOutputTarget(r.Context(), req.Subdir, req.ForceRefresh)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, target)
	})
	mux.HandleFunc("POST /api/agent/output/uploaded", func(w http.ResponseWriter, r *http.Request) {
		key, ok := tunnels.VerifyAgentRequest(r)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			DrivePath string `json:"drive_path"`
			Filename  string `json:"filename"`
			SizeBytes int64  `json:"size_bytes"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if _, _, isUser := parseUserScopedAccount(agentKeyAccount(key)); !isUser {
			drive.InvalidateOutputs()
		}
		msg := fmt.Sprintf("uploaded %s/%s (%d bytes)", req.DrivePath, req.Filename, req.SizeBytes)
		log.Printf("[output-sync] %s %s", key, msg)
		sessionLogs.Append(key, "output", msg)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("GET /api/agent/workflows/list", func(w http.ResponseWriter, r *http.Request) {
		key, ok := tunnels.VerifyAgentRequest(r)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if uid, _, isUser := parseUserScopedAccount(agentKeyAccount(key)); isUser {
			res, err := userAccounts.ListUserWorkflows(r.Context(), uid)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, res)
			return
		}
		res, err := drive.ListWorkflowsForAgent(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/agent/workflows/upload-target", func(w http.ResponseWriter, r *http.Request) {
		key, ok := tunnels.VerifyAgentRequest(r)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			RelPath string `json:"rel_path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		if uid, _, isUser := parseUserScopedAccount(agentKeyAccount(key)); isUser {
			res, err := userAccounts.UserWorkflowUploadTarget(r.Context(), uid, req.RelPath)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, res)
			return
		}
		res, err := drive.WorkflowUploadTarget(r.Context(), req.RelPath)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("GET /api/agent/plugins/list", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := tunnels.VerifyAgentRequest(r); !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		res, err := drive.ListPluginsForAgent(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/agent/plugins/upload-target", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := tunnels.VerifyAgentRequest(r); !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		res, err := drive.PluginUploadTarget(r.Context(), req.Name)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/agent/models/upload-target", func(w http.ResponseWriter, r *http.Request) {
		key, ok := tunnels.VerifyAgentRequest(r)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			Category string `json:"category"`
			Filename string `json:"filename"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		if uid, _, isUser := parseUserScopedAccount(agentKeyAccount(key)); isUser {
			res, err := userAccounts.UserModelUploadTarget(r.Context(), uid, req.Category, req.Filename)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, res)
			return
		}
		res, err := drive.ModelUploadTarget(r.Context(), req.Category, req.Filename)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	// Per-session output auto-sync controls
	mux.HandleFunc("POST /api/accounts/{name}/sessions/{sid}/output-sync", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		acc := r.PathValue("name")
		sid := r.PathValue("sid")
		var req struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		if _, err := tunnels.EnsureTunnel(acc, sid, sid, ""); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		en := tunnels.SetAutoSyncOutputs(acc, sid, req.Enabled)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "auto_sync_outputs": en})
	}))
	mux.HandleFunc("POST /api/accounts/{name}/sessions/{sid}/output-sync/now", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		acc := r.PathValue("name")
		sid := r.PathValue("sid")
		key := acc + "/" + sid
		if !tunnels.IsConnected(key) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "该会话 Go Agent 未在线"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
		defer cancel()
		ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{"action": "sync_outputs_now"})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": ev.Data})
	}))

	// Per-session Colab shell keepalive controls
	mux.HandleFunc("POST /api/accounts/{name}/sessions/{sid}/keepalive", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		acc := r.PathValue("name")
		sid := r.PathValue("sid")
		var req struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		st := keepalive.SetEnabled(acc, sid, req.Enabled)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "keepalive": st})
	}))
	mux.HandleFunc("POST /api/accounts/{name}/sessions/{sid}/keepalive/now", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		acc := r.PathValue("name")
		sid := r.PathValue("sid")
		ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		st := keepalive.PingNow(ctx, acc, sid)
		if st.LastError != "" {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": st.LastError, "keepalive": st})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "keepalive": st})
	}))

	// Per-session Logs, WebShell, and File Manager routes
	mux.HandleFunc("GET /api/accounts/{name}/sessions/{sid}/logs", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		acc := r.PathValue("name")
		sid := r.PathValue("sid")
		key := acc + "/" + sid
		source := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("source")))
		if source == "" {
			source = "all"
		}
		limit := 300
		if lStr := r.URL.Query().Get("limit"); lStr != "" {
			var parsed int
			if _, err := fmt.Sscanf(lStr, "%d", &parsed); err == nil && parsed > 0 && parsed <= 1000 {
				limit = parsed
			}
		}
		entries := sessionLogs.List(key, source, limit)
		remoteContent := ""
		if (source == "all" || source == "comfyui" || source == "agent") && tunnels.IsConnected(key) {
			tailSrc := "comfyui"
			if source == "agent" {
				tailSrc = "agent"
			}
			ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
			defer cancel()
			if ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{"action": "tail_log", "source": tailSrc, "lines": limit}); err == nil {
				if txt, ok := ev.Data["content"].(string); ok {
					remoteContent = txt
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "remote_content": remoteContent})
	}))

	mux.HandleFunc("DELETE /api/accounts/{name}/sessions/{sid}/logs", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("name") + "/" + r.PathValue("sid")
		sessionLogs.Clear(key)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("GET /api/accounts/{name}/sessions/{sid}/shell/ws", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		handleBrowserPTYWS(tunnels, w, r)
	}))

	mux.HandleFunc("GET /api/agent/pty/{id}", func(w http.ResponseWriter, r *http.Request) {
		handleAgentPTYWS(tunnels, w, r)
	})

	mux.HandleFunc("GET /api/accounts/{name}/sessions/{sid}/logs/ws", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		handleBrowserLogsWS(tunnels, w, r)
	}))

	mux.HandleFunc("GET /api/agent/logtail/{id}", func(w http.ResponseWriter, r *http.Request) {
		handleAgentLogTailWS(tunnels, w, r)
	})

	mux.HandleFunc("POST /api/accounts/{name}/sessions/{sid}/shell/exec", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("name") + "/" + r.PathValue("sid")
		var req struct {
			Cmd string `json:"cmd"`
			CWD string `json:"cwd"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		sessionLogs.Append(key, "shell", "$ "+strings.TrimSpace(req.Cmd))
		ctx, cancel := context.WithTimeout(r.Context(), 75*time.Second)
		defer cancel()
		ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{
			"action": "shell_exec",
			"script": req.Cmd,
			"cwd":    req.CWD,
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, ev.Data)
	}))

	mux.HandleFunc("GET /api/accounts/{name}/sessions/{sid}/fs/list", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("name") + "/" + r.PathValue("sid")
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{
			"action": "fs_list",
			"path":   r.URL.Query().Get("path"),
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, ev.Data)
	}))

	mux.HandleFunc("GET /api/accounts/{name}/sessions/{sid}/fs/read", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("name") + "/" + r.PathValue("sid")
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{
			"action": "fs_read",
			"path":   r.URL.Query().Get("path"),
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, ev.Data)
	}))

	mux.HandleFunc("POST /api/accounts/{name}/sessions/{sid}/fs/write", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("name") + "/" + r.PathValue("sid")
		var req struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{
			"action":  "fs_write",
			"path":    req.Path,
			"content": req.Content,
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		sessionLogs.Append(key, "server", "saved file: "+req.Path)
		writeJSON(w, http.StatusOK, ev.Data)
	}))

	mux.HandleFunc("POST /api/accounts/{name}/sessions/{sid}/fs/mkdir", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("name") + "/" + r.PathValue("sid")
		var req struct {
			Path string `json:"path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{
			"action": "fs_mkdir",
			"path":   req.Path,
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, ev.Data)
	}))

	mux.HandleFunc("DELETE /api/accounts/{name}/sessions/{sid}/fs/delete", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("name") + "/" + r.PathValue("sid")
		var req struct {
			Path string `json:"path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{
			"action": "fs_delete",
			"path":   req.Path,
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		sessionLogs.Append(key, "server", "deleted path: "+req.Path)
		writeJSON(w, http.StatusOK, ev.Data)
	}))

	mux.HandleFunc("GET /api/accounts/{name}/sessions/{sid}/fs/download", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("name") + "/" + r.PathValue("sid")
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{
			"action": "fs_download",
			"path":   r.URL.Query().Get("path"),
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		b64, _ := ev.Data["data_base64"].(string)
		name, _ := ev.Data["name"].(string)
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			http.Error(w, "decode failed", http.StatusInternalServerError)
			return
		}
		if name == "" {
			name = "download.bin"
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, strings.ReplaceAll(name, `"`, "")))
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(raw)
	}))

	mux.HandleFunc("POST /api/accounts/{name}/sessions/{sid}/fs/upload", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("name") + "/" + r.PathValue("sid")
		var req struct {
			Path       string `json:"path"`
			DataBase64 string `json:"data_base64"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32*1024*1024)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误或文件过大"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{
			"action":      "fs_upload",
			"path":        req.Path,
			"data_base64": req.DataBase64,
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		sessionLogs.Append(key, "server", "uploaded file: "+req.Path)
		writeJSON(w, http.StatusOK, ev.Data)
	}))

	// Tunnel management routes (authenticated by session cookie)
	mux.HandleFunc("GET /api/tunnels", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		all := tunnels.ListPublic()
		filtered := make([]TunnelRecord, 0, len(all))
		for _, tr := range all {
			if canAccessAccount(r, tr.Account) {
				filtered = append(filtered, tr)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"public_url": auth.Config().PublicURL,
			"tunnels":    filtered,
		})
	}))

	mux.HandleFunc("POST /api/tunnels/{acc}/{sid}/stop", requireAccountAccess("acc", func(w http.ResponseWriter, r *http.Request) {
		acc := r.PathValue("acc")
		sid := r.PathValue("sid")
		tunnels.RemoveTunnel(acc, sid)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	// Accounts routes
	mux.HandleFunc("GET /api/accounts", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		force := r.URL.Query().Get("refresh") == "1"
		var (
			list []AccountStatus
			err  error
		)
		activeAcc := auth.Config().ActiveAccount
		if u, ok := auth.CurrentGoogleUser(r); ok {
			list, err = colab.ListUserAccounts(r.Context(), u.ID, force)
			if !UserOwnsAccount(u.ID, activeAcc) {
				activeAcc = ""
				if len(list) > 0 {
					activeAcc = list[0].Name
				}
			}
		} else {
			list, err = colab.ListAccounts(r.Context(), force)
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		for i := range list {
			enrichAccount(&list[i])
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"active_account": activeAcc,
			"public_url":     auth.Config().PublicURL,
			"accounts":       list,
		})
	}))

	mux.HandleFunc("POST /api/accounts/switch", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Account string `json:"account"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		if !canAccessAccount(r, req.Account) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "无权操作该账号"})
			return
		}
		if err := colab.ValidateAccountName(req.Account); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		if _, isGoogle := auth.CurrentGoogleUser(r); !isGoogle {
			if err := auth.SetActiveAccount(req.Account); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "active_account": req.Account})
	}))

	mux.HandleFunc("POST /api/accounts/{name}/refresh", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		st := colab.RefreshAccount(r.Context(), name)
		enrichAccount(&st)
		writeJSON(w, http.StatusOK, st)
	}))

	mux.HandleFunc("POST /api/accounts/{name}/start", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		var req struct {
			Session string `json:"session"`
			GPU     string `json:"gpu"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		sid, out, err := colab.StartSession(r.Context(), name, req.Session, req.GPU)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": strings.TrimSpace(out)})
			return
		}
		keepalive.Ensure(name, sid)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sid": sid, "output": out})
	}))

	mux.HandleFunc("POST /api/accounts/{name}/stop", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		tunnels.RemoveAccountTunnels(name)
		keepalive.RemoveAccount(name)
		out, err := colab.StopAllSessions(r.Context(), name)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": out})
	}))

	// Per-session management routes
	mux.HandleFunc("POST /api/accounts/{name}/sessions", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		var req struct {
			SID string `json:"sid"`
			GPU string `json:"gpu"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		sid, out, err := colab.StartSession(r.Context(), name, req.SID, req.GPU)
		if err != nil {
			msg := strings.TrimSpace(out)
			if msg == "" {
				msg = err.Error()
			}
			log.Printf("[session] create failed %s/%s (%s): %s", name, sid, req.GPU, msg)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": msg})
			return
		}
		keepalive.Ensure(name, sid)
		// Auto-bootstrap Go colab-agent in background so session comes online quickly
		fallbackURL := ""
		if r.Host != "" {
			scheme := "http"
			if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
				scheme = "https"
			}
			fallbackURL = scheme + "://" + r.Host
		}
		go func(accName, sID, fb string) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			if _, bErr := jobs.BootstrapAgent(ctx, accName, sID, fb); bErr != nil {
				log.Printf("[agent] auto-bootstrap %s/%s failed: %v", accName, sID, bErr)
			}
		}(name, sid, fallbackURL)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sid": sid, "output": out})
	}))

	mux.HandleFunc("DELETE /api/accounts/{name}/sessions/{sid}", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		sid := r.PathValue("sid")
		target := r.URL.Query().Get("endpoint")
		if target == "" {
			target = sid
		}
		tunnels.RemoveTunnel(name, sid)
		keepalive.Remove(name, sid)
		out, err := colab.StopSession(r.Context(), name, target)
		if err != nil {
			msg := strings.TrimSpace(out)
			if msg == "" {
				msg = err.Error()
			}
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": msg})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": out})
	}))

	mux.HandleFunc("POST /api/accounts/{name}/sessions/{sid}/comfyui/start", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		sid := r.PathValue("sid")
		var req struct {
			Checkpoint string `json:"checkpoint"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		fallbackURL := ""
		if r.Host != "" {
			scheme := "http"
			if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
				scheme = "https"
			}
			fallbackURL = scheme + "://" + r.Host
		}
		j, err := jobs.StartSessionComfyUI(name, sid, req.Checkpoint, fallbackURL)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job": j})
	}))

	mux.HandleFunc("POST /api/accounts/{name}/sessions/{sid}/comfyui/stop", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		sid := r.PathValue("sid")
		if err := jobs.StopSessionComfyUI(r.Context(), name, sid); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("POST /api/accounts/{name}/sessions/{sid}/tunnel/start", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		sid := r.PathValue("sid")
		fallbackURL := ""
		if r.Host != "" {
			scheme := "http"
			if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
				scheme = "https"
			}
			fallbackURL = scheme + "://" + r.Host
		}
		rec, err := jobs.StartSessionTunnel(r.Context(), name, sid, fallbackURL)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tunnel": rec})
	}))

	mux.HandleFunc("POST /api/accounts/{name}/sessions/{sid}/tunnel/stop", requireAccountAccess("name", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		sid := r.PathValue("sid")
		if err := jobs.StopSessionTunnel(r.Context(), name, sid); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	// Model Sync & Task Queue routes (fast Go Agent RPC)
	mux.HandleFunc("GET /api/sync/session/{acc}/{sid}/models", requireAccountAccess("acc", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("acc") + "/" + r.PathValue("sid")
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{"action": "list_models"})
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, ev.Data)
	}))

	mux.HandleFunc("DELETE /api/sync/session/{acc}/{sid}/models", requireAccountAccess("acc", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("acc") + "/" + r.PathValue("sid")
		var req struct {
			Category string `json:"category"`
			Filename string `json:"filename"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		if _, err := tunnels.RunAgentRPC(ctx, key, map[string]any{
			"action":   "delete_model",
			"category": req.Category,
			"filename": req.Filename,
		}); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("GET /api/sync/tasks", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		all := syncQueue.List()
		out := make([]*SyncTask, 0, len(all))
		for _, t := range all {
			if canAccessAccount(r, t.Account) {
				out = append(out, t)
			}
		}
		writeJSON(w, http.StatusOK, out)
	}))

	mux.HandleFunc("POST /api/sync/enqueue", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Account string            `json:"account"`
			SID     string            `json:"sid"`
			Items   []SyncItemRequest `json:"items"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		if !canAccessAccount(r, req.Account) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "无权操作该账号"})
			return
		}
		tasks, err := syncQueue.Enqueue(req.Account, req.SID, req.Items)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tasks": tasks})
	}))

	mux.HandleFunc("POST /api/sync/push", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Account string            `json:"account"`
			SID     string            `json:"sid"`
			Items   []SyncItemRequest `json:"items"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		if !canAccessAccount(r, req.Account) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "无权操作该账号"})
			return
		}
		if !isAdminUser(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "仅管理员可推送模型至公共主仓库"})
			return
		}
		tasks, err := syncQueue.EnqueuePush(req.Account, req.SID, req.Items)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tasks": tasks})
	}))

	// Workflow management & sync routes
	mux.HandleFunc("GET /api/drive/workflows", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if u, ok := auth.CurrentGoogleUser(r); ok {
			res, err := userAccounts.ListUserWorkflows(r.Context(), u.ID)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"files": res.Files, "scope": "personal"})
			return
		}
		res, err := drive.ListWorkflowsForAgent(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"files": res.Files, "scope": "master"})
	}))

	mux.HandleFunc("GET /api/sync/session/{acc}/{sid}/workflows", requireAccountAccess("acc", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("acc") + "/" + r.PathValue("sid")
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{"action": "list_workflows"})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, ev.Data)
	}))

	mux.HandleFunc("POST /api/sync/session/{acc}/{sid}/workflows/pull", requireAccountAccess("acc", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("acc") + "/" + r.PathValue("sid")
		var req struct {
			Files     []string `json:"files"`
			Overwrite bool     `json:"overwrite"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{
			"action":         "pull_workflows",
			"workflow_files": req.Files,
			"overwrite":      req.Overwrite,
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": ev.Data})
	}))

	mux.HandleFunc("POST /api/sync/session/{acc}/{sid}/workflows/archive", requireAccountAccess("acc", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("acc") + "/" + r.PathValue("sid")
		var req struct {
			Files []string `json:"files"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{
			"action":         "archive_workflows",
			"workflow_files": req.Files,
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": ev.Data})
	}))

	// Custom node (plugin) zip management & sync routes
	mux.HandleFunc("GET /api/drive/plugins", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		res, err := drive.ListPluginsForAgent(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"files": res.Files})
	}))

	mux.HandleFunc("GET /api/sync/session/{acc}/{sid}/plugins", requireAccountAccess("acc", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("acc") + "/" + r.PathValue("sid")
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{"action": "list_plugins"})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, ev.Data)
	}))

	mux.HandleFunc("POST /api/sync/session/{acc}/{sid}/plugins/pull", requireAccountAccess("acc", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("acc") + "/" + r.PathValue("sid")
		var req struct {
			Files       []string `json:"files"`
			Overwrite   bool     `json:"overwrite"`
			InstallDeps bool     `json:"install_deps"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		ctx, cancel := context.WithTimeout(r.Context(), 180*time.Second)
		defer cancel()
		ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{
			"action":       "pull_plugins",
			"plugin_files": req.Files,
			"overwrite":    req.Overwrite,
			"install_deps": req.InstallDeps,
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": ev.Data})
	}))

	mux.HandleFunc("POST /api/sync/session/{acc}/{sid}/plugins/archive", requireAccountAccess("acc", func(w http.ResponseWriter, r *http.Request) {
		if !isAdminUser(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "仅管理员可归档插件至公共主仓库"})
			return
		}
		key := r.PathValue("acc") + "/" + r.PathValue("sid")
		var req struct {
			Files []string `json:"files"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		ctx, cancel := context.WithTimeout(r.Context(), 180*time.Second)
		defer cancel()
		ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{
			"action":       "archive_plugins",
			"plugin_files": req.Files,
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": ev.Data})
	}))

	mux.HandleFunc("POST /api/sync/tasks/{id}/cancel", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if t := syncQueue.Get(id); t != nil && !canAccessAccount(r, t.Account) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "无权取消该同步任务"})
			return
		}
		if err := syncQueue.Cancel(id); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("POST /api/sync/tasks/clear", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		syncQueue.ClearFinishedMatching(func(acc string) bool {
			return canAccessAccount(r, acc)
		})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("POST /api/accounts/oauth/start", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if _, isGoogle := auth.CurrentGoogleUser(r); isGoogle {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "请前往「个人设置」绑定或管理 Google 算力账号"})
			return
		}
		var req struct {
			Account string `json:"account"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		u, err := colab.StartAccountOAuth(strings.TrimSpace(req.Account))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "url": u})
	}))

	mux.HandleFunc("POST /api/accounts/oauth/complete", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if _, isGoogle := auth.CurrentGoogleUser(r); isGoogle {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "请前往「个人设置」绑定或管理 Google 算力账号"})
			return
		}
		var req struct {
			Account string `json:"account"`
			Code    string `json:"code"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		st, err := colab.CompleteAccountOAuth(r.Context(), strings.TrimSpace(req.Account), req.Code)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
	}))

	// Drive routes (in-memory cached by default; pass ?refresh=1 to force live fetch)
	mux.HandleFunc("GET /api/drive/quota", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		force := r.URL.Query().Get("refresh") == "1"
		raw, err := drive.Quota(r.Context(), force)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(raw)
	}))

	mux.HandleFunc("GET /api/drive/models", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		force := r.URL.Query().Get("refresh") == "1"
		raw, err := drive.Models(r.Context(), force)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(raw)
	}))

	mux.HandleFunc("POST /api/drive/models/{id}/rename", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !isAdminUser(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "仅管理员可修改公共模型仓库"})
			return
		}
		id := r.PathValue("id")
		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		raw, err := drive.RenameFile(r.Context(), id, req.Name)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(raw)
	}))

	mux.HandleFunc("POST /api/drive/models/{id}/move", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !isAdminUser(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "仅管理员可修改公共模型仓库"})
			return
		}
		id := r.PathValue("id")
		var req struct {
			Category string `json:"category"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		raw, err := drive.MoveModel(r.Context(), id, req.Category)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(raw)
	}))

	mux.HandleFunc("DELETE /api/drive/models/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !isAdminUser(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "仅管理员可删除公共模型仓库文件"})
			return
		}
		id := r.PathValue("id")
		raw, err := drive.DeleteFile(r.Context(), id)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(raw)
	}))

	mux.HandleFunc("GET /api/drive/outputs", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if u, ok := auth.CurrentGoogleUser(r); ok {
			list, err := userAccounts.ListUserOutputs(r.Context(), u.ID)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, list)
			return
		}
		force := r.URL.Query().Get("refresh") == "1"
		raw, err := drive.Outputs(r.Context(), force)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(raw)
	}))

	mux.HandleFunc("GET /api/drive/file/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if u, ok := auth.CurrentGoogleUser(r); ok {
			if err := userAccounts.StreamUserDriveFile(r.Context(), w, u.ID, id); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			}
			return
		}
		p, err := drive.CachedFile(r.Context(), id)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		w.Header().Set("Cache-Control", "private, max-age=86400")
		http.ServeFile(w, r, p)
	}))

	mux.HandleFunc("POST /api/drive/download", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !isAdminUser(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "仅管理员可向公共主仓库下载模型"})
			return
		}
		var req DownloadModelRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		if req.Account == "" {
			req.Account = auth.Config().ActiveAccount
		}
		j, err := jobs.StartDownloadModel(req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, j)
	}))

	// Dedicated Admin APIs (strictly local /admin session only, separated from /console)
	mux.HandleFunc("GET /api/admin/drive/quota", auth.RequireLocalAdmin(func(w http.ResponseWriter, r *http.Request) {
		force := r.URL.Query().Get("refresh") == "1"
		raw, err := drive.Quota(r.Context(), force)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(raw)
	}))

	mux.HandleFunc("GET /api/admin/drive/models", auth.RequireLocalAdmin(func(w http.ResponseWriter, r *http.Request) {
		force := r.URL.Query().Get("refresh") == "1"
		raw, err := drive.Models(r.Context(), force)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(raw)
	}))

	mux.HandleFunc("POST /api/admin/drive/models/{id}/rename", auth.RequireLocalAdmin(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		raw, err := drive.RenameFile(r.Context(), id, req.Name)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(raw)
	}))

	mux.HandleFunc("POST /api/admin/drive/models/{id}/move", auth.RequireLocalAdmin(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var req struct {
			Category string `json:"category"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		raw, err := drive.MoveModel(r.Context(), id, req.Category)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(raw)
	}))

	mux.HandleFunc("DELETE /api/admin/drive/models/{id}", auth.RequireLocalAdmin(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		raw, err := drive.DeleteFile(r.Context(), id)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(raw)
	}))

	mux.HandleFunc("POST /api/admin/drive/download", auth.RequireLocalAdmin(func(w http.ResponseWriter, r *http.Request) {
		var req DownloadModelRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		if req.Account == "" {
			req.Account = auth.Config().ActiveAccount
		}
		j, err := jobs.StartDownloadModel(req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, j)
	}))

	mux.HandleFunc("GET /api/admin/auth-status", auth.RequireLocalAdmin(func(w http.ResponseWriter, r *http.Request) {
		driveOK := false
		driveEmail := ""
		if q, err := drive.Quota(r.Context(), false); err == nil && len(q) > 0 {
			driveOK = true
			var qr struct {
				Email string `json:"email"`
			}
			if json.Unmarshal(q, &qr) == nil {
				driveEmail = qr.Email
			}
		}
		acc := auth.Config().ActiveAccount
		if acc == "" {
			acc = "acc1"
		}
		colabOK := colab.hasAccountToken(acc)
		colabEmail := ""
		if tok, err := colab.loadAccountToken(acc); err == nil && tok != nil {
			colabEmail = tok.Email
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"master_drive": map[string]any{"authorized": driveOK, "email": driveEmail},
			"master_colab": map[string]any{"authorized": colabOK, "account": acc, "email": colabEmail},
		})
	}))

	mux.HandleFunc("POST /api/admin/colab/oauth/start", auth.RequireLocalAdmin(func(w http.ResponseWriter, r *http.Request) {
		acc := auth.Config().ActiveAccount
		if acc == "" {
			acc = "acc1"
		}
		authURL, err := colab.StartAccountOAuth(acc)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"account": acc, "url": authURL})
	}))

	mux.HandleFunc("POST /api/admin/colab/oauth/complete", auth.RequireLocalAdmin(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Code string `json:"code"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		acc := auth.Config().ActiveAccount
		if acc == "" {
			acc = "acc1"
		}
		st, err := colab.CompleteAccountOAuth(r.Context(), acc, strings.TrimSpace(req.Code))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "account": st})
	}))

	mux.HandleFunc("GET /api/admin/accounts", auth.RequireLocalAdmin(func(w http.ResponseWriter, r *http.Request) {
		force := r.URL.Query().Get("refresh") == "1"
		list, err := colab.ListAccounts(r.Context(), force)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		for i := range list {
			enrichAccount(&list[i])
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"active_account": auth.Config().ActiveAccount,
			"public_url":     auth.Config().PublicURL,
			"accounts":       list,
		})
	}))

	mux.HandleFunc("GET /api/admin/jobs", auth.RequireLocalAdmin(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, jobs.List())
	}))

	mux.HandleFunc("POST /api/admin/jobs/{id}/cancel", auth.RequireLocalAdmin(func(w http.ResponseWriter, r *http.Request) {
		j, err := jobs.Cancel(r.PathValue("id"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, j)
	}))

	mux.HandleFunc("DELETE /api/admin/jobs/{id}", auth.RequireLocalAdmin(func(w http.ResponseWriter, r *http.Request) {
		if err := jobs.Delete(r.PathValue("id")); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("POST /api/admin/jobs/clear-finished", auth.RequireLocalAdmin(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Type string `json:"type"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		n := jobs.ClearFinished(0, strings.TrimSpace(req.Type))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": n})
	}))

	// Personal user Drive model library routes (Google user session only)
	mux.HandleFunc("GET /api/user/models", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		u, ok := auth.CurrentGoogleUser(r)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "请先在 /console 使用 Google 账号登录"})
			return
		}
		list, err := userAccounts.ListUserModels(r.Context(), u.ID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, list)
	}))

	mux.HandleFunc("POST /api/user/models/{id}/rename", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		u, ok := auth.CurrentGoogleUser(r)
		if !ok {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "请使用 Google 账号登录操作个人模型库"})
			return
		}
		id := r.PathValue("id")
		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		if err := userAccounts.RenameUserModel(r.Context(), u.ID, id, req.Name); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("POST /api/user/models/{id}/move", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		u, ok := auth.CurrentGoogleUser(r)
		if !ok {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "请使用 Google 账号登录操作个人模型库"})
			return
		}
		id := r.PathValue("id")
		var req struct {
			Category string `json:"category"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		if err := userAccounts.MoveUserModel(r.Context(), u.ID, id, req.Category); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("DELETE /api/user/models/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		u, ok := auth.CurrentGoogleUser(r)
		if !ok {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "请使用 Google 账号登录操作个人模型库"})
			return
		}
		id := r.PathValue("id")
		if err := userAccounts.DeleteUserModel(r.Context(), u.ID, id); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("POST /api/user/models/import-master", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		u, ok := auth.CurrentGoogleUser(r)
		if !ok {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "请使用 Google 账号登录后导入到个人模型库"})
			return
		}
		var req struct {
			FileID    string `json:"file_id"`
			Category  string `json:"category"`
			Filename  string `json:"filename"`
			SizeBytes int64  `json:"size_bytes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		j, err := jobs.StartCopyMasterModel(u.ID, req.FileID, req.Category, req.Filename, req.SizeBytes)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, j)
	}))

	mux.HandleFunc("POST /api/user/models/download", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		u, ok := auth.CurrentGoogleUser(r)
		if !ok {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "请使用 Google 账号登录后下载到个人模型库"})
			return
		}
		var req DownloadModelRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		if req.Account == "" {
			if list, err := colab.ListUserAccounts(r.Context(), u.ID, false); err == nil && len(list) > 0 {
				req.Account = list[0].Name
			}
		}
		j, err := jobs.StartUserDownloadModel(u.ID, req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, j)
	}))

	// Jobs routes
	mux.HandleFunc("GET /api/jobs", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if u, ok := auth.CurrentGoogleUser(r); ok {
			writeJSON(w, http.StatusOK, jobs.ListForUser(u.ID))
			return
		}
		writeJSON(w, http.StatusOK, jobs.List())
	}))

	mux.HandleFunc("GET /api/jobs/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		j := jobs.Get(r.PathValue("id"))
		if j == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "任务不存在"})
			return
		}
		if u, ok := auth.CurrentGoogleUser(r); ok && j.UserID != u.ID {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "无权查看该任务"})
			return
		}
		writeJSON(w, http.StatusOK, j)
	}))

	mux.HandleFunc("POST /api/jobs/{id}/cancel", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if u, ok := auth.CurrentGoogleUser(r); ok {
			j := jobs.Get(id)
			if j == nil || j.UserID != u.ID {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "无权取消该任务"})
				return
			}
		}
		j, err := jobs.Cancel(id)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, j)
	}))

	mux.HandleFunc("DELETE /api/jobs/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if u, ok := auth.CurrentGoogleUser(r); ok {
			j := jobs.Get(id)
			if j == nil || j.UserID != u.ID {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "无权删除该任务"})
				return
			}
		}
		if err := jobs.Delete(id); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("POST /api/jobs/clear-finished", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Type string `json:"type"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var uid int64
		if u, ok := auth.CurrentGoogleUser(r); ok {
			uid = u.ID
		}
		n := jobs.ClearFinished(uid, strings.TrimSpace(req.Type))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": n})
	}))

	mux.HandleFunc("POST /api/jobs/clear-failed", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Type string `json:"type"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var uid int64
		if u, ok := auth.CurrentGoogleUser(r); ok {
			uid = u.ID
		}
		n := jobs.ClearFailed(uid, strings.TrimSpace(req.Type))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": n})
	}))

	mux.HandleFunc("POST /api/jobs/clear-queued", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Type string `json:"type"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var uid int64
		if u, ok := auth.CurrentGoogleUser(r); ok {
			uid = u.ID
		}
		n := jobs.ClearQueued(uid, strings.TrimSpace(req.Type))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": n})
	}))

	mux.HandleFunc("GET /api/jobs/{id}/image", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		j := jobs.Get(id)
		if j == nil {
			http.Error(w, "任务不存在", http.StatusNotFound)
			return
		}
		if u, ok := auth.CurrentGoogleUser(r); ok && j.UserID != u.ID {
			http.Error(w, "无权查看该图片", http.StatusForbidden)
			return
		}
		if j.OutputPath == "" {
			http.Error(w, "该任务暂无输出图片", http.StatusNotFound)
			return
		}
		cacheDir := filepath.Join(baseDir, "data", "studio_outputs")
		_ = os.MkdirAll(cacheDir, 0o700)
		cachePath := filepath.Join(cacheDir, j.ID+".png")
		if b, err := os.ReadFile(cachePath); err == nil && len(b) > 0 {
			pngHeader := []byte("\x89PNG\r\n\x1a\n")
			pngEnd := []byte("IEND\xaeB`\x82")
			if bytes.HasPrefix(b, pngHeader) && bytes.HasSuffix(b, pngEnd) {
				w.Header().Set("Content-Type", "image/png")
				_, _ = w.Write(b)
				return
			}
			_ = os.Remove(cachePath)
		}
		key := j.Account + "/" + j.Hardware
		if !tunnels.IsConnected(key) {
			http.Error(w, "生成图片未缓存，且对应会话当前不在线", http.StatusBadGateway)
			return
		}
		// Fetch in 256 KB raw chunks (~341 KB base64) to stay safely under shell_exec's 512 KB stdout limit
		const chunkSize = 256 * 1024
		ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		defer cancel()
		var buf bytes.Buffer
		for offset := 0; offset < 32*1024*1024; offset += chunkSize {
			script := fmt.Sprintf(`python3 - <<'PYEOF'
import base64, sys
p = %q
with open(p, "rb") as f:
    f.seek(%d)
    data = f.read(%d)
sys.stdout.write(base64.b64encode(data).decode("ascii"))
PYEOF`, j.OutputPath, offset, chunkSize)
			ev, err := tunnels.RunAgentRPC(ctx, key, map[string]any{
				"action": "shell_exec",
				"script": script,
			})
			if err != nil {
				http.Error(w, "拉取图片失败: "+err.Error(), http.StatusBadGateway)
				return
			}
			stdout, _ := ev.Data["stdout"].(string)
			trimmed := strings.TrimSpace(stdout)
			if trimmed == "" {
				break
			}
			part, decErr := base64.StdEncoding.DecodeString(trimmed)
			if decErr != nil {
				http.Error(w, "解码图片分片失败", http.StatusBadGateway)
				return
			}
			buf.Write(part)
			if len(part) < chunkSize {
				break
			}
		}
		raw := buf.Bytes()
		if len(raw) == 0 {
			http.Error(w, "读取图片内容失败（文件可能已被清理）", http.StatusNotFound)
			return
		}
		_ = os.WriteFile(cachePath, raw, 0o600)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(raw)
	}))

	mux.HandleFunc("POST /api/jobs/generate", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var req GenerateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		if req.Account == "" {
			req.Account = auth.Config().ActiveAccount
		}
		if !canAccessAccount(r, req.Account) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "无权操作该账号"})
			return
		}
		list, err := jobs.StartGenerateBatch(req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		if len(list) == 1 {
			writeJSON(w, http.StatusOK, list[0])
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"jobs": list})
	}))

	// Authenticated ComfyUI reverse proxy: /comfyui/{acc}/{sid}/
	requireComfyAuth := func(w http.ResponseWriter, r *http.Request) bool {
		if _, ok := auth.CurrentUser(r); ok {
			return true
		}
		if strings.Contains(r.Header.Get("Accept"), "text/html") {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprint(w, `<!doctype html><html><body style="background:#0b0d12;color:#e6ebf5;font-family:sans-serif;padding:40px">
<h2>需要登录后访问 ComfyUI</h2>
<p>当前未登录 ColabUI 控制台，请先登录管理员账号后再打开转发页面。</p>
<p><a href="/" style="color:#818cf8">前往登录页</a></p>
</body></html>`)
			return false
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "请先登录"})
		return false
	}

	mux.HandleFunc("GET /comfyui/{acc}/{sid}", func(w http.ResponseWriter, r *http.Request) {
		if !requireComfyAuth(w, r) {
			return
		}
		acc := r.PathValue("acc")
		sid := r.PathValue("sid")
		if !canAccessAccount(r, acc) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/comfyui/%s/%s/", acc, sid), http.StatusFound)
	})

	mux.HandleFunc("/comfyui/{acc}/{sid}/", func(w http.ResponseWriter, r *http.Request) {
		if !requireComfyAuth(w, r) {
			return
		}
		acc := r.PathValue("acc")
		sid := r.PathValue("sid")
		if !canAccessAccount(r, acc) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		tunnels.ProxyTo(w, r, acc, sid, fmt.Sprintf("/comfyui/%s/%s", acc, sid))
	})

	// Static React SPA from web/dist + authenticated ComfyUI root-path fallback (/ws, /api/prompt, /assets/...)
	distDir := filepath.Join(baseDir, "web", "dist")
	fileServer := http.FileServer(http.Dir(distDir))
	mux.HandleFunc("GET /privacy", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(privacyPolicyHTML))
	})

	serveConsole := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		http.ServeFile(w, r, filepath.Join(distDir, "index.html"))
	}
	mux.HandleFunc("GET /console", serveConsole)
	mux.HandleFunc("GET /console/{path...}", serveConsole)
	mux.HandleFunc("GET /admin", serveConsole)
	mux.HandleFunc("GET /admin/{path...}", serveConsole)

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		clean := filepath.Clean(r.URL.Path)
		if clean == "/" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
			_, _ = w.Write([]byte(homeLandingHTML))
			return
		}
		target := filepath.Join(distDir, clean)
		if st, err := os.Stat(target); err == nil && !st.IsDir() {
			fileServer.ServeHTTP(w, r)
			return
		}
		// Forward ComfyUI root-level API/WS/assets requests when user is authenticated
		if _, ok := auth.CurrentUser(r); ok {
			if acc, sid, matched := tunnels.ResolveComfyFallback(r); matched {
				tunnels.ProxyTo(w, r, acc, sid, "")
				return
			}
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "API 路径不存在"})
			return
		}
		serveConsole(w, r)
	})

	srv := &http.Server{
		Addr:    auth.Config().Listen,
		Handler: securityHeaders(mux),
	}

	// Graceful shutdown on SIGINT/SIGTERM without killing live Colab runtimes
	stopCh := make(chan os.Signal, 1)
	signal.Notify(stopCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		sig := <-stopCh
		log.Printf("Received %v, gracefully shutting down HTTP server (Colab runtimes preserved)...", sig)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()

	log.Printf("ColabUI server listening on http://%s", srv.Addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server error: %v", err)
	}
	log.Printf("ColabUI server exited cleanly.")
}

const homeLandingHTML = `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>ColabUI Studio</title>
  <style>
    :root { color-scheme: light dark; }
    * { box-sizing: border-box; }
    body {
      margin: 0;
      font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif;
      line-height: 1.65;
      color: #1f2328;
      background: #f6f8fa;
    }
    @media (prefers-color-scheme: dark) {
      body { color: #e6edf3; background: #0d1117; }
      .card, .hero { background: #161b22 !important; border-color: #30363d !important; }
      .muted { color: #8b949e !important; }
      .btn { border-color: #30363d !important; color: #e6edf3 !important; background: #21262d !important; }
      .btn-primary { background: #2f81f7 !important; border-color: #2f81f7 !important; color: #fff !important; }
    }
    .wrap { max-width: 860px; margin: 48px auto; padding: 0 20px; }
    .hero {
      background: #fff;
      border: 1px solid #d0d7de;
      border-radius: 14px;
      padding: 40px 36px;
    }
    h1 { margin: 0 0 10px; font-size: 30px; letter-spacing: -0.02em; }
    .lead { margin: 0 0 24px; font-size: 16px; color: #57606a; }
    .actions { display: flex; flex-wrap: wrap; gap: 10px; margin-bottom: 8px; }
    .btn {
      display: inline-flex;
      align-items: center;
      height: 38px;
      padding: 0 16px;
      border-radius: 8px;
      border: 1px solid #d0d7de;
      background: #fff;
      color: #1f2328;
      font-size: 14px;
      font-weight: 500;
      text-decoration: none;
    }
    .btn-primary { background: #0969da; border-color: #0969da; color: #fff; }
    .grid {
      display: grid;
      grid-template-columns: repeat(auto-fit, minmax(240px, 1fr));
      gap: 14px;
      margin-top: 16px;
    }
    .card {
      background: #fff;
      border: 1px solid #d0d7de;
      border-radius: 12px;
      padding: 20px 22px;
    }
    .card h2 { margin: 0 0 6px; font-size: 15.5px; }
    .card p { margin: 0; font-size: 13.5px; color: #57606a; }
    .section { margin-top: 18px; }
    .muted { color: #57606a; font-size: 13px; }
    footer {
      margin-top: 24px;
      display: flex;
      flex-wrap: wrap;
      justify-content: space-between;
      gap: 8px;
      font-size: 13px;
      color: #57606a;
    }
    footer a { color: inherit; }
  </style>
</head>
<body>
  <div class="wrap">
    <section class="hero">
      <h1>ColabUI Studio</h1>
      <p class="lead muted">面向个人与团队的自托管 Google Colab 工作台，统一管理 Colab 会话、ComfyUI 生图工作流、Faster-Whisper 语音转文本以及关联 Google Drive 的文件仓库。</p>
      <div class="actions">
        <a class="btn btn-primary" href="/console">进入控制台</a>
        <a class="btn" href="/privacy">隐私权政策</a>
      </div>
    </section>

    <div class="grid">
      <div class="card">
        <h2>Colab 会话管理</h2>
        <p class="muted">查看算力余额与活跃会话状态，支持按需创建/停止、保活、实时日志推送、WebShell 与文件管理。</p>
      </div>
      <div class="card">
        <h2>ComfyUI 工作台</h2>
        <p class="muted">通过主 Google Drive（<code>AI_Studio/</code>）集中管理并同步模型、工作流与插件压缩包，自动存档生成结果。</p>
      </div>
      <div class="card">
        <h2>Faster-Whisper 转写</h2>
        <p class="muted">支持上传音视频或通过 <code>yt-dlp</code> 提取音频，在 Colab GPU 上运行语音识别并将 TXT/SRT 保存到服务器。</p>
      </div>
    </div>

    <div class="card section">
      <h2>Google 账号与数据使用说明（About Google Data Usage）</h2>
      <p class="muted">ColabUI Studio 仅在用户主动授权后，于完成用户发起的操作所需的最小范围内访问其 Google 邮箱（用于识别多账号）、Colab 会话/配额信息以及 Google Drive 中 <code>AI_Studio/</code> 目录下的文件。所有授权凭证均隔离保存在私有服务器本地，不出售、不出租、不用于广告或共享给任何第三方。详情请参阅 <a href="/privacy">隐私权政策</a>。</p>
    </div>

    <footer>
      <span>ColabUI Studio · Self-hosted Google Colab Workspace</span>
      <span>
        <a href="/console">控制台 (/console)</a> ·
        <a href="/privacy">隐私权政策 (/privacy)</a>
      </span>
    </footer>
  </div>
</body>
</html>
`

const privacyPolicyHTML = `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>隐私权政策 - ColabUI Studio</title>
  <style>
    :root { color-scheme: light dark; }
    body {
      margin: 0;
      font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif;
      line-height: 1.75;
      color: #1f2328;
      background: #f6f8fa;
    }
    @media (prefers-color-scheme: dark) {
      body { color: #e6edf3; background: #0d1117; }
      main { background: #161b22 !important; border-color: #30363d !important; }
      .muted { color: #8b949e !important; }
      hr { border-color: #30363d !important; }
    }
    main {
      max-width: 780px;
      margin: 36px auto;
      padding: 36px 40px;
      background: #fff;
      border: 1px solid #d0d7de;
      border-radius: 12px;
    }
    h1 { margin: 0 0 6px; font-size: 26px; }
    h2 { margin: 28px 0 8px; font-size: 17px; }
    p, li { font-size: 14.5px; }
    ul { padding-left: 22px; margin: 8px 0; }
    .muted { color: #57606a; font-size: 13px; }
    hr { border: none; border-top: 1px solid #e5e7eb; margin: 28px 0; }
    code { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 13px; padding: 1px 5px; border-radius: 4px; background: rgba(128,128,128,.14); }
  </style>
</head>
<body>
  <main>
    <h1>隐私权政策（Privacy Policy）</h1>
    <div class="muted">应用名称：ColabUI Studio · 最后更新：2026 年 12 月 22 日</div>

    <p>ColabUI Studio 是一款自托管的个人/团队工作台应用，用于管理用户本人授权的 Google Colab 会话、ComfyUI 任务、Faster-Whisper 语音转写以及关联的 Google Drive 文件。本政策说明我们如何访问、使用、存储和保护您的数据。</p>

    <h2>1. 我们访问与收集的数据</h2>
    <p>仅在您主动完成 Google OAuth 2.0 授权后，本应用会在完成您所发起操作所需的最小范围内访问以下数据：</p>
    <ul>
      <li><strong>账号基本信息</strong>：您的 Google 邮箱地址，仅用于在面板中标识和管理您绑定的多个账号。</li>
      <li><strong>Google Colab 状态与会话管理</strong>：算力余额、活跃会话列表，以及由您主动发起的创建/停止/保活/运行任务操作。</li>
      <li><strong>Google Drive 文件（仅限应用仓库目录）</strong>：在您明确授权后，用于管理 <code>AI_Studio/</code> 目录下的模型、工作流、插件压缩包、生成输出与 Whisper 缓存文件（上传、下载、重命名、移动、删除及配额查询）。</li>
      <li><strong>本地媒体与转写文本</strong>：您在语音转写功能中上传的临时音视频文件仅用于完成当次转写任务，任务完成后自动清理；生成的文本/字幕保存在您自托管的服务器本地。</li>
    </ul>

    <h2>2. 数据使用方式</h2>
    <ul>
      <li>所有从 Google API 获取的数据<strong>仅用于执行您本人主动触发的功能</strong>（如启动会话、同步模型、存档输出或管理文件）。</li>
      <li>我们<strong>不会</strong>将您的 Google 数据用于广告投放、画像分析、训练第三方模型，也<strong>不会</strong>出售、出租或共享给任何第三方。</li>
    </ul>

    <h2>3. 数据存储与安全</h2>
    <ul>
      <li>OAuth 授权凭证与会话状态仅保存在该自托管服务器的受限本地目录中（按账号隔离存储，仅管理员进程可读写），不会向浏览器前端明文返回或传输给第三方。</li>
      <li>Colab 运行时仅在单次上传/下载时按需获取短期访问令牌（<code>access_token</code>），不保存您的长期 Refresh Token。</li>
      <li>Web 管理面板需经管理员账号登录鉴权后方可访问，本隐私权政策页面为公开只读页面。</li>
    </ul>

    <h2>4. 数据保留与删除</h2>
    <ul>
      <li>您可以随时前往 <a href="https://myaccount.google.com/permissions" target="_blank" rel="noopener">Google 账号权限管理页面</a> 撤销本应用的授权，撤销后应用将立即无法访问您的 Google 数据。</li>
      <li>您也可以在应用内或服务器本地直接删除对应账号的授权凭证目录与已保存的转写文本。</li>
    </ul>

    <h2>5. 遵守 Google API 服务用户数据政策</h2>
    <p>ColabUI Studio 对从 Google API 获取的信息的使用与传输，均严格遵守 <em>Google API Services User Data Policy</em>（包括其中的 <strong>Limited Use / 限制使用</strong> 要求）。</p>

    <hr />
    <h2>Privacy Policy Summary (English)</h2>
    <p>ColabUI Studio is a self-hosted workspace tool for managing user-authorized Google Colab sessions, ComfyUI workflows, Faster-Whisper transcription jobs, and files inside the user's Google Drive (<code>AI_Studio/</code> folder).</p>
    <ul>
      <li><strong>Data Accessed:</strong> Account email (for identifying connected accounts), Colab session/usage status, and Google Drive files/quota solely within user-initiated operations.</li>
      <li><strong>Use &amp; Sharing:</strong> Google user data is used strictly to perform actions requested by the user. We never sell, rent, advertise with, or transfer Google user data to third parties.</li>
      <li><strong>Storage &amp; Deletion:</strong> OAuth credentials remain exclusively on the self-hosted server in isolated, restricted directories. Users may revoke access at any time via <a href="https://myaccount.google.com/permissions" target="_blank" rel="noopener">Google Account Permissions</a> or remove local credential files.</li>
      <li><strong>Limited Use:</strong> ColabUI Studio's use and transfer of information received from Google APIs adheres to the Google API Services User Data Policy, including the Limited Use requirements.</li>
    </ul>
  </main>
</body>
</html>
`
