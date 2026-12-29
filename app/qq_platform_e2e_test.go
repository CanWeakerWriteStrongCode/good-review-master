package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/conversation"
	"good-review-master/internal/testutil"
	"good-review-master/knowledge"
	"good-review-master/mcpserver"
	"good-review-master/onebot"
	"good-review-master/projectworkspace"
	"good-review-master/speech"
	"good-review-master/state"
	webserver "good-review-master/web/server"
	"good-review-master/workspace"
)

type statusCapture struct {
	http.ResponseWriter
	code int
}

func (s *statusCapture) WriteHeader(code int) {
	s.code = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusCapture) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func flattenLLMText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		var sb strings.Builder
		for _, item := range x {
			sb.WriteString(flattenLLMText(item))
			sb.WriteByte(' ')
		}
		return sb.String()
	case map[string]any:
		if t, ok := x["text"].(string); ok {
			return t
		}
		if c, ok := x["content"]; ok {
			return flattenLLMText(c)
		}
	}
	return ""
}

func TestQQ平台真实OpenSandbox群任务全链路(t *testing.T) {
	if os.Getenv("OPENSANDBOX_E2E") != "1" {
		t.Skip("set OPENSANDBOX_E2E=1 to run real OpenSandbox QQ platform e2e")
	}
	domain := os.Getenv("OPENSANDBOX_DOMAIN")
	if domain == "" {
		domain = "localhost:8080"
	}
	osbKey := os.Getenv("OPENSANDBOX_API_KEY")
	if osbKey == "" {
		osbKey = "d3ddb5348a4d93a1f1498c15120aac09"
	}

	t.Chdir(t.TempDir())
	ctx := context.Background()

	webPort := freeLoopbackPort(t)
	mcpPort := freeLoopbackPort(t)
	llmPort := freeLoopbackPort(t)
	wsID, groupID := "ws_qq_e2e", "g_e2e_1"
	groupContent := "qq-e2e-group-file-content-7788"
	finalText := "E2E_OK: 群文件下载与MCP查询均完成"

	var mu sync.Mutex
	var toolResults []string
	var mcpToolName string
	var lastToolNames []string
	var llmErrs []string
	var mcpTokenChecks int32

	// Mock OpenAI LLM：第 1 轮调 download_group_file，第 2 轮调本群 search_project_messages MCP，第 3 轮输出终稿。
	llmLn, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", llmPort))
	if err != nil {
		t.Fatal(err)
	}
	llmSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		msgs, _ := body["messages"].([]any)
		var allText strings.Builder
		toolCnt := 0
		for _, m := range msgs {
			mm, _ := m.(map[string]any)
			role, _ := mm["role"].(string)
			txt := flattenLLMText(mm["content"])
			if role == "tool" {
				toolCnt++
				mu.Lock()
				toolResults = append(toolResults, txt)
				mu.Unlock()
			}
			allText.WriteString(txt)
			allText.WriteByte('\n')
		}
		// 从 tools 列表里找 MCP search_project_messages 的真实注册名
		mu.Lock()
		if tools, ok := body["tools"].([]any); ok {
			lastToolNames = lastToolNames[:0]
			for _, tl := range tools {
				tm, _ := tl.(map[string]any)
				fn, _ := tm["function"].(map[string]any)
				name, _ := fn["name"].(string)
				lastToolNames = append(lastToolNames, name)
				if strings.Contains(name, "search_project_messages") {
					mcpToolName = name
				}
			}
		}
		curMCPTool := mcpToolName
		mu.Unlock()

		scope := ""
		re := regexp.MustCompile(`scope=(r\d+)`)
		if m := re.FindStringSubmatch(allText.String()); len(m) > 1 {
			scope = m[1]
		}

		var toolName string
		var toolArgs map[string]any
		switch {
		case toolCnt == 0:
			toolName = "download_group_file"
			toolArgs = map[string]any{"path": "knowledge/files/e2e-note.txt"}
		case toolCnt == 1 && curMCPTool != "" && scope != "":
			toolName = curMCPTool
			toolArgs = map[string]any{"scope": scope, "limit": 5}
		case toolCnt == 1 && curMCPTool == "":
			mu.Lock()
			llmErrs = append(llmErrs, "沙箱 LLM 请求 tools 中未找到 search_project_messages（MCP 未挂载）")
			mu.Unlock()
		}

		model := "mock-qq-model"
		if m, ok := body["model"].(string); ok && m != "" {
			model = m
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		fl, _ := w.(http.Flusher)
		writeChunk := func(delta map[string]any, finish any) {
			b, _ := json.Marshal(map[string]any{
				"id": "chatcmpl-e2e", "object": "chat.completion.chunk", "created": time.Now().Unix(), "model": model,
				"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
			if fl != nil {
				fl.Flush()
			}
		}
		if toolName != "" {
			argsRaw, _ := json.Marshal(toolArgs)
			writeChunk(map[string]any{"role": "assistant", "content": nil}, nil)
			writeChunk(map[string]any{"tool_calls": []any{map[string]any{
				"index": 0, "id": fmt.Sprintf("call_e2e_%d", toolCnt), "type": "function",
				"function": map[string]any{"name": toolName, "arguments": string(argsRaw)},
			}}}, nil)
			writeChunk(map[string]any{}, "tool_calls")
		} else {
			outText := finalText
			mu.Lock()
			if len(llmErrs) > 0 {
				outText = "E2E_FAIL: " + strings.Join(llmErrs, ";")
			}
			mu.Unlock()
			writeChunk(map[string]any{"role": "assistant", "content": outText}, nil)
			writeChunk(map[string]any{}, "stop")
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		if fl != nil {
			fl.Flush()
		}
	})}
	go func() { _ = llmSrv.Serve(llmLn) }()
	t.Cleanup(func() { _ = llmSrv.Close() })

	// Mock OneBot 出站（不会触碰真实 QQ）
	var obMu sync.Mutex
	var obSent []string
	obSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf, _ := io.ReadAll(r.Body)
		obMu.Lock()
		obSent = append(obSent, r.URL.Path+" "+string(buf))
		obMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":{"message_id":8888}}`))
	})}
	obLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = obSrv.Serve(obLn) }()
	t.Cleanup(func() { _ = obSrv.Close() })
	obClient := onebot.NewClient("http://"+obLn.Addr().String(), nil, "")

	// 准备 workspace.Manager（独立测试 schema）与群/项目/资料种子数据
	cfg := &config.Config{
		HarnessToken:    "e2e-harness-token",
		CredentialKey:   "e2e-credential-key",
		McpBuiltinToken: "e2e-mcp-main-token",
		WebPort:         webPort,
		WebUsername:     "admin",
		WebPassword:     "e2e-web-pass",
		JWTSecret:       "e2e-jwt-secret",
		LLMConfig: config.LLMConf{
			APIBase: fmt.Sprintf("http://127.0.0.1:%d/v1", llmPort), APIKey: "mock-key",
			ModelName: "mock-qq-model", ContextWindow: 32768, ReasoningEffort: "off",
		},
		AppHarness: config.AppHarnessConf{
			Enabled: false, WorkspaceRoot: t.TempDir(),
			MCPListenAddr: fmt.Sprintf("0.0.0.0:%d", mcpPort), AgentPreset: "minimal",
			ChannelTaskEnabled: true, ChannelTaskImage: "harness-hub/harness-sandbox:latest",
		},
		Platform: config.PlatformConf{
			Enabled: true, BasePath: "/v1", DefaultTenant: "default", DefaultApp: "default",
			PublicBaseURL: fmt.Sprintf("http://172.17.0.1:%d", webPort),
			Runtime:       "opensandbox", OpenSandboxDomain: domain, OpenSandboxAPIKey: osbKey,
			SandboxImage: "harness-hub/harness-sandbox:latest", SandboxTTLSeconds: 600,
		},
	}
	cfg.Database = testutil.Database(t)
	cfgSnap := config.Snapshot(func() *config.Config { return cfg })

	sysPrompt := filepath.Join(t.TempDir(), "prompt_system.yaml")
	_ = os.WriteFile(sysPrompt, []byte("cmd: {}\nrules: {}\n"), 0o644)
	mgr, err := workspace.New(cfgSnap, sysPrompt, filepath.Join(t.TempDir(), "prompt_custom.yaml"),
		testutil.NewFakeLLM(), nil, nil, ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	st := mgr.StateStore()
	if _, err := st.SaveProject(state.Project{ProjectID: "proj_e2e", Name: "E2E项目"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MapGroup("proj_e2e", wsID, groupID, []string{"user_admin"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGroupTaskEnabled(wsID, groupID, true); err != nil {
		t.Fatal(err)
	}
	groupRef := st.GroupRef(wsID, groupID)
	kdir := projectworkspace.KnowledgeDir(cfg.AppHarness.WorkspaceRoot, wsID, "proj_e2e", groupRef)
	if err := os.MkdirAll(filepath.Join(kdir, "files"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kdir, "files", "e2e-note.txt"), []byte(groupContent), 0o644); err != nil {
		t.Fatal(err)
	}
	manifestRaw, _ := json.Marshal(projectworkspace.Manifest{
		WorkspaceID: wsID, ProjectID: "proj_e2e", GroupID: groupID, GeneratedAt: time.Now().Unix(),
		Files:  []projectworkspace.ManifestEntry{{Kind: "file", Name: "e2e-note.txt", Path: "knowledge/files/e2e-note.txt"}},
		Images: []projectworkspace.ManifestEntry{}, Docs: []projectworkspace.ManifestEntry{},
	})
	_ = os.WriteFile(filepath.Join(kdir, projectworkspace.ManifestFileName), manifestRaw, 0o644)
	_ = st.Scope(wsID).SaveMessage(conversation.Message{
		MessageID: "hist-1", GroupID: groupID, UserID: "user_admin", Nickname: "管理员",
		Content: "上次群聊约定：E2E方案使用海豚平台", Time: time.Now().Unix() - 60,
	})

	// 启动真实 web/server（含 /v1 与 /internal/*）
	webSrv := webserver.New(cfgSnap, obClient, mgr)
	go func() { _ = webSrv.Start() }()
	t.Cleanup(func() { _ = webSrv.Shutdown(context.Background()) })

	mcpSrv := mcpserver.NewWithKnowledge(nil, cfg.McpBuiltinToken, knowledge.New(st, cfgSnap))
	var mcpTraffic []string
	mcpTrafficMu := sync.Mutex{}
	mcpHandler := mcpSrv.Handler()
	mcpTrafficWrap := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(rawBody)))
		rw := &statusCapture{ResponseWriter: w, code: http.StatusOK}
		mcpHandler.ServeHTTP(rw, r)
		snippet := strings.Join(strings.Fields(string(rawBody)), " ")
		if len(snippet) > 220 {
			snippet = snippet[:220]
		}
		mcpTrafficMu.Lock()
		mcpTraffic = append(mcpTraffic, fmt.Sprintf("%s sess=%s status=%d body=%s", r.Method, r.Header.Get("Mcp-Session-Id"), rw.code, snippet))
		mcpTrafficMu.Unlock()
	})
	mcpLn, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", mcpPort))
	if err != nil {
		t.Fatal(err)
	}
	mcpHTTPSrv := &http.Server{Handler: mcpTrafficWrap}
	go func() { _ = mcpHTTPSrv.Serve(mcpLn) }()
	t.Cleanup(func() { _ = mcpHTTPSrv.Close() })
	t.Logf("MCP 监听: 0.0.0.0:%d (URL http://172.17.0.1:%d/mcp)", mcpPort, mcpPort)

	svc, err := webSrv.PlatformSessionServiceForApp()
	if err != nil {
		t.Fatal(err)
	}
	mcpSrv.SetExtraTokenValidator(func(tok string) bool {
		atomic.AddInt32(&mcpTokenChecks, 1)
		return webSrv.VerifyPlatformMCPToken(tok)
	})
	mcpSrv.SetExtraTokenScopeValidator(webSrv.VerifyPlatformMCPScope)

	// 等待 web 就绪
	readyDeadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(readyDeadline) {
		resp, rerr := http.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", webPort))
		if rerr == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}

	// SSH 反向隧道：让容器可通过 172.17.0.1 回连控制面、MCP 与 Mock LLM（绕过 Windows 防火墙）
	keyPath := `C:/Users/xcxia/.ssh/wsl_workbuddy_ed25519`
	sshArgs := []string{
		"-N", "-T", "-i", keyPath, "-p", "2222",
		"-o", "StrictHostKeyChecking=no", "-o", "ExitOnForwardFailure=yes", "-o", "ServerAliveInterval=15",
		"-R", fmt.Sprintf("172.17.0.1:%d:127.0.0.1:%d", webPort, webPort),
		"-R", fmt.Sprintf("172.17.0.1:%d:127.0.0.1:%d", mcpPort, mcpPort),
		"-R", fmt.Sprintf("172.17.0.1:%d:127.0.0.1:%d", llmPort, llmPort),
		"xcxia@localhost",
	}
	tunCmd := exec.Command("ssh", sshArgs...)
	tunStdout := &strings.Builder{}
	tunStderr := &strings.Builder{}
	tunCmd.Stdout = tunStdout
	tunCmd.Stderr = tunStderr
	if err := tunCmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = tunCmd.Process.Kill()
		_, _ = tunCmd.Process.Wait()
	})

	// 确认隧道建立且 WSL 侧能访问 172.17.0.1:<webPort>（GatewayPorts clientspecified）
	probeOK := false
	for i := 0; i < 30; i++ {
		out, err := exec.Command("ssh", "-i", keyPath, "-p", "2222", "-o", "StrictHostKeyChecking=no",
			"xcxia@localhost", fmt.Sprintf("curl -s --max-time 3 -o /dev/null -w '%%{http_code}' http://172.17.0.1:%d/healthz", webPort)).CombinedOutput()
		if err == nil && strings.TrimSpace(string(out)) == "200" {
			probeOK = true
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !probeOK {
		t.Fatalf("SSH 反向隧道未就绪：stdout=%s stderr=%s", tunStdout.String(), tunStderr.String())
	}
	bridge := newQQChannelTaskBridge(cfgSnap, mgr, webSrv.PlatformSessionServiceForApp)
	externalRef := "qq:" + wsID + ":" + groupID

	runOnce := func(msgID string, timeout time.Duration) (state.PlatformRun, string) {
		ev := onebot.Event{
			ID: msgID, Time: float64(time.Now().Unix()), Type: "message", DetailType: "group",
			GroupID: groupID, UserID: "user_admin", MessageID: msgID,
			Sender: &onebot.Sender{UserID: "user_admin", Nickname: "管理员"},
		}
		if err := bridge(ctx, wsID, ev, groupID, speech.KeywordTaskQuery, "查一下群文件和上次约定的平台方案"); err != nil {
			t.Fatalf("投递平台桥接失败：%v", err)
		}
		sess, ok, err := st.FindLatestActivePlatformSessionByExternalRef(ctx, "default", externalRef)
		if err != nil || !ok {
			t.Fatalf("查找平台会话失败：ok=%v err=%v", ok, err)
		}
		active, err := st.ListActivePlatformRuns(ctx, sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		var targetID string
		for _, r := range active {
			if strings.Contains(r.InputJSON, msgID) {
				targetID = r.ID
			}
		}
		if targetID == "" {
			t.Fatalf("未找到刚创建的 Run（input 含 %s）：%+v", msgID, active)
		}
		waitCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		fin, err := svc.WaitRun(waitCtx, "default", targetID)
		if err != nil {
			// 拉一下沙箱内 DSH 日志辅助排障
			sbx, _, _ := st.GetActivePlatformSandboxForSession(ctx, sess.ID)
			t.Logf("当前沙箱台账：sandbox=%s status=%s", sess.SandboxID, sbx.Status)
			if logRes, exErr := svc.Provider().Exec(context.Background(), sess.SandboxID, []string{"tail", "-n", "80", "/tmp/harness-dsh.log"}); exErr == nil {
				t.Logf("沙箱 DSH 日志：\n%s\n%s", logRes.Stdout, logRes.Stderr)
			}
			t.Fatalf("等待平台 Run 终态超时/失败：%v", err)
		}
		return fin, sess.ID
	}

	var trackedSessionID string
	t.Cleanup(func() {
		if trackedSessionID != "" {
			stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_, _ = svc.StopSession(stopCtx, "default", trackedSessionID)
		}
	})

	run1, sessID1 := runOnce("msg-e2e-001", 3*time.Minute)
	trackedSessionID = sessID1
	t.Logf("第 1 轮平台 Run：status=%s result=%s error=%s mcpTokenChecks=%d tools=%v",
		run1.Status, run1.ResultJSON, run1.Error, atomic.LoadInt32(&mcpTokenChecks), lastToolNames)
	mcpTrafficMu.Lock()
	t.Logf("MCP 流量 (%d 条):\n%s", len(mcpTraffic), strings.Join(mcpTraffic, "\n"))
	mcpTrafficMu.Unlock()
	if run1.Status != state.PlatformRunCompleted {
		t.Fatalf("第 1 轮 Run 未完成：status=%s err=%s", run1.Status, run1.Error)
	}
	if !strings.Contains(run1.ResultJSON, finalText) {
		t.Fatalf("第 1 轮 Run 结果不含预期终稿：%s", run1.ResultJSON)
	}
	mu.Lock()
	if len(toolResults) < 2 || !strings.Contains(toolResults[0], `"ok":true`) {
		t.Fatalf("download_group_file 工具结果异常：%+v", toolResults)
	}
	if strings.Contains(toolResults[1], "权限不足") || strings.Contains(toolResults[1], "unauthorized") {
		t.Fatalf("MCP search_project_messages 鉴权/scope 失败：%s", toolResults[1])
	}
	mu.Unlock()

	// 到容器内核实群文件确实已按需落盘且字节完全一致
	sess1Row, _, err := st.GetPlatformSession(ctx, sessID1)
	if err != nil {
		t.Fatal(err)
	}
	catRes, err := svc.Provider().Exec(ctx, sess1Row.SandboxID, []string{"sh", "-c", "find /workspace -path '*knowledge/files/e2e-note.txt' -exec cat {} \\; -quit"})
	if err != nil || strings.TrimSpace(catRes.Stdout) != groupContent {
		t.Fatalf("沙箱内群文件字节不匹配：err=%v stdout=%q stderr=%q", err, catRes.Stdout, catRes.Stderr)
	}

	// 第 2 轮：复用同一平台会话与沙箱（TTL 内不重建）
	run2, sessID2 := runOnce("msg-e2e-002", 2*time.Minute)
	if sessID2 != sessID1 {
		t.Fatalf("TTL 内应复用同一平台会话：first=%s second=%s", sessID1, sessID2)
	}
	if run2.Status != state.PlatformRunCompleted {
		t.Fatalf("第 2 轮 Run 未完成：%s %s", run2.Status, run2.Error)
	}
	// 显式停止会话销毁沙箱，确保测试结束后 docker ps -a 无残留
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer stopCancel()
	_, _ = svc.StopSession(stopCtx, "default", sessID1)
	t.Logf("联调通过：会话复用 %s，MCP 工具名 %s，Mock OneBot 收到出站 %d 次", sessID1, func() string { mu.Lock(); defer mu.Unlock(); return mcpToolName }(), len(obSent))
}
