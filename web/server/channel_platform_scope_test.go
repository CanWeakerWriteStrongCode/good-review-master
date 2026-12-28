package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/projectworkspace"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

func TestChannel平台短期令牌群窗口隔离与资料按需拉取(t *testing.T) {
	env := newAdminTestEnv(t)
	st := env.mgr.StateStore()
	wsRoot := t.TempDir()

	srv := env.server
	srv.platformStore = st
	srv.cfg = staticSnapshot(&config.Config{
		HarnessToken:  "global-harness-token",
		CredentialKey: "qq-platform-cred-key",
		Harness:       config.HarnessConf{WorkspaceRoot: wsRoot, MCPListenAddr: "127.0.0.1:19100"},
		Platform: config.PlatformConf{
			Enabled: true, BasePath: "/v1", DefaultTenant: "default", DefaultApp: "good-review",
			Runtime: "local", SandboxTTLSeconds: 600,
		},
	})

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	srv.registerHarnessInternalRoutes(engine)
	ts := httptest.NewServer(engine)
	defer ts.Close()

	ctx := context.Background()
	// 群 A / 群 B 配置、根会话、项目映射与任务
	gsA, err := st.EnsureGroupSettings("ws1", "g1")
	if err != nil {
		t.Fatal(err)
	}
	gsB, err := st.EnsureGroupSettings("ws1", "g2")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetHarnessSession("ws1", "g1", "dsh-root-a"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHarnessSession("ws1", "g2", "dsh-root-b"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []state.Project{{ProjectID: "proj_a", Name: "项目A"}, {ProjectID: "proj_b", Name: "项目B"}} {
		if _, err := st.SaveProject(p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.MapGroup("proj_a", "ws1", "g1", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MapGroup("proj_b", "ws1", "g2", nil); err != nil {
		t.Fatal(err)
	}
	taskA, err := st.UpsertTaskFromHarness(state.Task{WorkspaceID: "ws1", GroupID: "g1", Title: "A任务", SourceMessageID: "src-a"})
	if err != nil {
		t.Fatal(err)
	}
	taskB, err := st.UpsertTaskFromHarness(state.Task{WorkspaceID: "ws1", GroupID: "g2", Title: "B任务", SourceMessageID: "src-b"})
	if err != nil {
		t.Fatal(err)
	}

	// 群 A / 群 B 本地资料目录与 manifest
	wsRootAbs, _ := filepath.Abs(wsRoot)
	writeGroupKnowledge := func(wsID, gid, projID, filename, content string) {
		groupRef := projectworkspace.GroupDirSegment(st, wsID, gid)
		kdir := projectworkspace.KnowledgeDir(wsRootAbs, wsID, projID, groupRef)
		rel := "knowledge/files/" + filename
		full := filepath.Join(kdir, "files", filename)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		m := projectworkspace.Manifest{
			WorkspaceID: "spoofed-ws", ProjectID: "spoofed-proj", GroupID: "spoofed-group",
			Files: []projectworkspace.ManifestEntry{{Kind: "file", Name: filename, Path: rel}},
		}
		raw, _ := json.Marshal(m)
		if err := os.WriteFile(filepath.Join(kdir, projectworkspace.ManifestFileName), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeGroupKnowledge("ws1", "g1", "proj_a", "a.md", "group-a-secret")
	writeGroupKnowledge("ws1", "g2", "proj_b", "b.md", "group-b-secret")
	if err := os.WriteFile(filepath.Join(wsRootAbs, "outside.txt"), []byte("root-secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	mkSession := func(id, meta string) state.PlatformSession {
		row, _, err := st.CreatePlatformSession(ctx, state.PlatformSession{
			ID: id, SessionKey: "sk-" + id, TenantID: "default", AppID: "good-review",
			Status: state.PlatformSessionReady, MetadataJSON: meta,
		})
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	sessA := mkSession("sess_qq_a", `{"channel":"qq","channel_workspace_id":"ws1","channel_group_id":"g1","channel_project_id":"proj_a"}`)
	sessPlain := mkSession("sess_plain_no_qq", `{"foo":"bar"}`)
	sessStopped := mkSession("sess_qq_stopped", `{"channel":"qq","channel_workspace_id":"ws1","channel_group_id":"g1"}`)
	if _, err := st.UpdatePlatformSessionFields(ctx, sessStopped.ID, map[string]any{"status": state.PlatformSessionStopped}); err != nil {
		t.Fatal(err)
	}

	svc := srv.getPlatformService(st)
	tokA := svc.IssueInternalToken(sessA.ID, time.Hour)
	tokPlain := svc.IssueInternalToken(sessPlain.ID, time.Hour)
	tokStopped := svc.IssueInternalToken(sessStopped.ID, time.Hour)
	tokExpired := svc.IssueInternalToken(sessA.ID, -time.Minute)
	tampered := tokA[:len(tokA)-2] + "zz"

	type result struct {
		code int
		body string
	}
	call := func(method, path, token string, body any) result {
		var rd io.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rd = bytes.NewReader(raw)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rd)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		buf, _ := io.ReadAll(resp.Body)
		return result{code: resp.StatusCode, body: string(buf)}
	}
	wantCode := func(r result, want int, label string) {
		t.Helper()
		if r.code != want {
			t.Fatalf("%s：期望 HTTP %d，实际 %d，body=%s", label, want, r.code, r.body)
		}
	}

	// 1) 认证层：无 token / 篡改 / 过期 / 已停止 / 非 QQ 平台令牌均 401
	for name, tok := range map[string]string{"empty": "", "tampered": tampered, "expired": tokExpired, "stopped": tokStopped, "plain": tokPlain} {
		wantCode(call("GET", "/internal/channel/health", tok, nil), http.StatusUnauthorized, "拒绝 "+name)
	}
	wantCode(call("GET", "/internal/channel/health", tokA, nil), http.StatusOK, "tokA health")
	wantCode(call("GET", "/internal/channel/health", "global-harness-token", nil), http.StatusOK, "全局 token health")

	// 2) 群配置与根会话映射隔离
	ownSettings := call("GET", "/internal/channel/settings?workspace_id=ws1&group_id=g1", tokA, nil)
	wantCode(ownSettings, http.StatusOK, "本群 settings")
	rootScope := state.RootRef(gsA.ID)
	if !bytes.Contains([]byte(ownSettings.body), []byte(`"root_id":"`+rootScope+`"`)) {
		t.Fatalf("本群 settings 应含 root_id %s：%s", rootScope, ownSettings.body)
	}
	wantCode(call("GET", "/internal/channel/settings?workspace_id=ws1&group_id=g2", tokA, nil), http.StatusForbidden, "跨群 settings 403")
	wantCode(call("GET", "/internal/channel/settings?workspace_id=ws1&group_id=g1", "global-harness-token", nil), http.StatusOK, "全局 token 访问本群")
	wantCode(call("GET", "/internal/channel/settings?workspace_id=ws1&group_id=g2", "global-harness-token", nil), http.StatusOK, "全局 token 访问别群不受限")

	sessList := call("GET", "/internal/channel/sessions", tokA, nil)
	wantCode(sessList, http.StatusOK, "sessions 列表")
	var listed struct {
		Sessions []internalSessionRow `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(sessList.body), &listed); err != nil || len(listed.Sessions) != 1 || listed.Sessions[0].GroupID != "g1" {
		t.Fatalf("平台令牌只能看到本群会话映射：%+v err=%v", listed, err)
	}
	wantCode(call("POST", "/internal/channel/session", tokA, map[string]any{"workspace_id": "ws1", "group_id": "g2", "session_id": "hijack"}), http.StatusForbidden, "跨群写 session 403")
	wantCode(call("POST", "/internal/channel/session", tokA, map[string]any{"workspace_id": "ws1", "group_id": "g1", "session_id": "dsh-root-a-new"}), http.StatusOK, "本群写 session 200")
	wantCode(call("POST", "/internal/channel/send", tokA, map[string]any{"workspace_id": "ws1", "group_id": "g2", "text": "越界消息"}), http.StatusForbidden, "跨群发消息 403（先于 obClient 判空）")

	// 3) 任务读写隔离（业务 task_id、短号 t<id> 均覆盖）
	otherTaskGet := call("GET", "/internal/tasks/get?task_id="+taskB.TaskID, tokA, nil)
	wantCode(otherTaskGet, http.StatusForbidden, "读别群 task_id 403")
	shortRefB := fmt.Sprintf("t%d", taskB.ID)
	shortRefA := fmt.Sprintf("t%d", taskA.ID)
	wantCode(call("GET", "/internal/tasks/get?task_id="+shortRefB, tokA, nil), http.StatusForbidden, "读别群短号 403")
	wantCode(call("GET", "/internal/tasks/get?task_id="+shortRefA, tokA, nil), http.StatusOK, "读本群短号 200")
	wantCode(call("GET", "/internal/tasks/list", tokA, nil), http.StatusOK, "不带过滤条件 list 默认本群")
	if r := call("GET", "/internal/tasks/list", tokA, nil); bytes.Contains([]byte(r.body), []byte(taskB.TaskID)) {
		t.Fatalf("list 不应泄露别群任务：%s", r.body)
	}
	wantCode(call("GET", "/internal/tasks/list?group_id=g2", tokA, nil), http.StatusForbidden, "list 显式指定别群 403")
	wantCode(call("POST", "/internal/tasks/sync", tokA, map[string]any{"workspace_id": "ws1", "group_id": "g1", "title": "本群新任务"}), http.StatusOK, "本群建任务")
	wantCode(call("POST", "/internal/tasks/sync", tokA, map[string]any{"workspace_id": "ws1", "group_id": "g2", "title": "越界建任务"}), http.StatusForbidden, "别群建任务 403")
	wantCode(call("POST", "/internal/tasks/sync", tokA, map[string]any{"task_id": shortRefB, "status": "cancelled"}), http.StatusForbidden, "用短号更新别群任务 403")
	// 验证 B 任务未被修改
	if bAfter, _, _ := st.GetTask(taskB.TaskID); bAfter.Status != taskB.Status {
		t.Fatalf("别群任务状态不应被改：before=%s after=%s", taskB.Status, bAfter.Status)
	}
	wantCode(call("POST", "/internal/tasks/event", tokA, map[string]any{"task_id": shortRefB, "kind": "hack"}), http.StatusForbidden, "别群任务写事件 403")

	// 4) 群资料 manifest 与文件流下载
	mf := call("GET", "/internal/knowledge/group-manifest?workspace_id=ws1&group_id=g1", tokA, nil)
	wantCode(mf, http.StatusOK, "本群 manifest")
	var parsedM projectworkspace.Manifest
	if err := json.Unmarshal([]byte(mf.body), &parsedM); err != nil {
		t.Fatal(err)
	}
	if parsedM.WorkspaceID != "ws1" || parsedM.GroupID != "g1" || parsedM.ProjectID != "proj_a" || len(parsedM.Files) != 1 {
		t.Fatalf("manifest 标识应强制回写绑定群且包含索引：%+v", parsedM)
	}
	wantCode(call("GET", "/internal/knowledge/group-manifest?workspace_id=ws1&group_id=g2", tokA, nil), http.StatusForbidden, "别群 manifest 403")

	fOk := call("GET", "/internal/knowledge/group-file?workspace_id=ws1&group_id=g1&path=knowledge/files/a.md", tokA, nil)
	wantCode(fOk, http.StatusOK, "下载本群文件")
	if fOk.body != "group-a-secret" {
		t.Fatalf("文件字节不匹配：%q", fOk.body)
	}
	wantCode(call("GET", "/internal/knowledge/group-file?workspace_id=ws1&group_id=g2&path=knowledge/files/b.md", tokA, nil), http.StatusForbidden, "下载别群文件 403")
	wantCode(call("GET", "/internal/knowledge/group-file?workspace_id=ws1&group_id=g1&path=knowledge/../manifest.json", tokA, nil), http.StatusBadRequest, "路径含 .. 400")
	wantCode(call("GET", "/internal/knowledge/group-file?workspace_id=ws1&group_id=g1&path=knowledge/manifest.json", tokA, nil), http.StatusBadRequest, "非 files/images 目录 400")
	wantCode(call("GET", "/internal/knowledge/group-file?workspace_id=ws1&group_id=g1&path=knowledge/files/missing.md", tokA, nil), http.StatusNotFound, "不存在文件 404")

	// 5) 云文档/代码 scope 参数校验在真实调用前拦截越界
	wantCode(call("POST", "/internal/knowledge/doc/download", tokA, map[string]any{"scope": state.RootRef(gsB.ID), "path": "a.md"}), http.StatusForbidden, "跨群云文档 scope 403")
	wantCode(call("POST", "/internal/knowledge/repo/proxy-url", tokA, map[string]any{"scope": state.RootRef(gsB.ID)}), http.StatusForbidden, "跨群 git 代理 scope 403")

	// 6) 内嵌 MCP 令牌与 scope 校验器
	if !srv.VerifyPlatformMCPToken(tokA) || srv.VerifyPlatformMCPToken(tokPlain) || srv.VerifyPlatformMCPToken(tokStopped) || srv.VerifyPlatformMCPToken(tampered) {
		t.Fatal("VerifyPlatformMCPToken 校验结果异常")
	}
	if !srv.VerifyPlatformMCPScope(tokA, rootScope) || !srv.VerifyPlatformMCPScope(tokA, shortRefA) {
		t.Fatal("本群根/任务 scope 应放行")
	}
	for _, bad := range []string{state.RootRef(gsB.ID), shortRefB, "r999999", "", "ws1:g1"} {
		if srv.VerifyPlatformMCPScope(tokA, bad) {
			t.Fatalf("scope %q 不应放行", bad)
		}
	}
}
