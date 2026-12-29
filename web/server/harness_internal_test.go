package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"good-review-master/conversation"
	"good-review-master/onebot"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

// TestInternalQQSend按工作空间绑定出站地址 覆盖冒烟中暴露的问题：
// 根 Client 的 base 为空，/internal/channel/send 直接用它发送必然返回 502「该账号没有配置出站地址」。
func TestInternalQQSend按工作空间绑定出站地址(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var mu sync.Mutex
	var actions []string
	var lastBody map[string]any
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		actions = append(actions, r.URL.Path)
		body := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		lastBody = body
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":{}}`))
	}))
	defer fake.Close()

	// 全局地址 + 按账号覆盖：账号 B 用自己的地址。
	override := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		actions = append(actions, "override")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":{}}`))
	}))
	defer override.Close()

	root := onebot.NewClient(fake.URL, []onebot.Account{{ID: "qq_bot_b", APIBase: override.URL}}, "tok")
	engine := gin.New()
	s := &Server{obClient: root}
	engine.POST("/internal/channel/send", s.handleInternalChannelSend)

	post := func(body map[string]any) int {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/internal/channel/send", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		return rec.Code
	}

	// 1) 默认地址：workspace 未在 accounts 覆盖，走全局 im.api_base。
	if code := post(map[string]any{
		"workspace_id": "qq_bot_a", "group_id": "g1", "text": "hello", "reply_to": "m1", "mention_user_id": "u1",
	}); code != http.StatusOK {
		t.Fatalf("默认地址发送应成功，状态码 %d", code)
	}
	mu.Lock()
	if len(actions) != 1 || actions[0] != "/" {
		t.Fatalf("应请求全局出站地址一次，实际 %v", actions)
	}
	if lastBody["action"] != "send_message" {
		t.Fatalf("请求体不对：%v", lastBody)
	}
	params, _ := lastBody["params"].(map[string]any)
	if params["group_id"] != "g1" {
		t.Fatalf("请求 group_id 不对：%v", lastBody)
	}
	segments, _ := params["message"].([]any)
	if len(segments) != 3 {
		t.Fatalf("reply + mention + text 应为 3 段，实际 %d：%v", len(segments), segments)
	}
	mu.Unlock()

	// 2) 账号覆盖：qq_bot_b 走 override。
	if code := post(map[string]any{
		"workspace_id": "qq_bot_b", "group_id": "g2", "text": "override",
	}); code != http.StatusOK {
		t.Fatalf("账号覆盖地址发送应成功，状态码 %d", code)
	}
	mu.Lock()
	if len(actions) != 2 || actions[1] != "override" {
		t.Fatalf("账号 qq_bot_b 应使用覆盖地址，实际 %v", actions)
	}
	mu.Unlock()

	// 3) 没配任何出站地址：明确报 502「该账号没有配置出站地址」。
	empty := onebot.NewClient("", nil, "tok")
	engine2 := gin.New()
	s2 := &Server{obClient: empty}
	engine2.POST("/internal/channel/send", s2.handleInternalChannelSend)
	raw, _ := json.Marshal(map[string]any{"workspace_id": "qq_bot_a", "group_id": "g1", "text": "x"})
	req := httptest.NewRequest(http.MethodPost, "/internal/channel/send", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	engine2.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("未配置出站地址应返回 502，实际 %d", rec.Code)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("没有配置出站地址")) {
		t.Fatalf("错误文案应说明没有配置出站地址，实际 %s", rec.Body.String())
	}
}

// TestInternalTaskSync来源冲突破返回409 同一入站消息被另一条任务占用时 handler 返回 409 并带回已有任务，
// 插件收到 4xx 会直接报给模型而不是入离线队列无限重试（冒烟中曾 500 令队列被 133 次重试堵死）。
func TestInternalTaskSync来源冲突破返回409(t *testing.T) {
	env := newAdminTestEnv(t)
	st := env.server.harnessStore()
	if st == nil {
		t.Fatal("state 未初始化")
	}
	first, err := st.UpsertTaskFromHarness(state.Task{
		ProjectID: "proj_a", WorkspaceID: "w1", GroupID: "g1",
		SourceMessageID: "m1", Kind: state.TaskKindProjectQuery, Status: state.TaskStatusQuerying, Brief: "查进程",
	})
	if err != nil {
		t.Fatal(err)
	}
	orphan, err := st.UpsertTaskFromHarness(state.Task{Status: state.TaskStatusFailed})
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST("/internal/tasks/sync", env.server.handleInternalTaskSync)

	raw := []byte(`{"task_id":"t` + fmt.Sprintf("%d", orphan.ID) + `","kind":"project_query","project_id":"proj_a","workspace_id":"w1","group_id":"g1","source_message_id":"m1","status":"querying","brief":"重复派发"}`)
	req := httptest.NewRequest(http.MethodPost, "/internal/tasks/sync", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("来源冲突应返回 409，实际 %d：%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Error        string      `json:"error"`
		ExistingTask *state.Task `json:"existing_task"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析响应失败：%v", err)
	}
	if body.ExistingTask == nil || body.ExistingTask.ID != first.ID {
		t.Fatalf("409 应带回已存在任务 t%d，实际 %s", first.ID, rec.Body.String())
	}
	if body.Error == "" {
		t.Fatal("409 应带错误说明")
	}
}

// TestInternalTaskSync先建任务与短号解析 覆盖 5.8 派发顺序：不带 task_id 按来源幂等建行并
// 返回自增 id / mcp_scope；带短号（t<id>）更新同一行；短号查不到直接 404 不新建。
func TestInternalTaskSync先建任务与短号解析(t *testing.T) {
	env := newAdminTestEnv(t)
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST("/internal/tasks/sync", env.server.handleInternalTaskSync)
	engine.GET("/internal/tasks/get", env.server.handleInternalTaskGet)
	engine.POST("/internal/tasks/event", env.server.handleInternalTaskEvent)

	post := func(path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		return rec
	}
	createBody := map[string]any{
		"kind": "task", "project_id": "proj_a", "workspace_id": "w1", "group_id": "g1",
		"source_message_id": "m1", "requester_id": 1, "title": "写方案", "brief": "做点事", "status": "planning",
	}
	rec := post("/internal/tasks/sync", createBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("先建任务应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	var created struct {
		Task state.Task `json:"task"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	task := created.Task
	if task.ID <= 0 {
		t.Fatalf("应返回自增 id：%+v", task)
	}
	ref := state.TaskRef(task)

	// 同一来源再次建任务：幂等返回同一 id。
	rec = post("/internal/tasks/sync", createBody)
	var again struct {
		Task state.Task `json:"task"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &again); err != nil {
		t.Fatal(err)
	}
	if again.Task.ID != task.ID {
		t.Fatalf("同来源应幂等：%+v vs %+v", again.Task, task)
	}

	// 用短号回填子代理会话 id（模型上下文里不会出现 external_id UUID）。
	rec = post("/internal/tasks/sync", map[string]any{
		"task_id": ref, "external_id": "sub-uuid-1", "subagent_name": "agent-1",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("短号更新应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	// 短号更新状态与 doc_name。
	rec = post("/internal/tasks/sync", map[string]any{
		"task_id": ref, "status": "plan_review", "doc_name": "文档a.md", "plan": "计划正文", "plan_version": 1,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("短号更新计划应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}

	// 短号查不到：404，不新建任务。
	rec = post("/internal/tasks/sync", map[string]any{"task_id": "t999999", "status": "failed"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("不存在的短号应 404，实际 %d：%s", rec.Code, rec.Body.String())
	}

	// get 按短号读回同一行（带 artifacts 列表）。
	req := httptest.NewRequest(http.MethodGet, "/internal/tasks/get?task_id="+ref, nil)
	getRec := httptest.NewRecorder()
	engine.ServeHTTP(getRec, req)
	if getRec.Code != http.StatusOK {
		t.Fatalf("按短号 get 应 200，实际 %d：%s", getRec.Code, getRec.Body.String())
	}
	var got struct {
		Task state.Task `json:"task"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Task.ID != task.ID || got.Task.ExternalID != "sub-uuid-1" || got.Task.DocName != "文档a.md" {
		t.Fatalf("按短号读回的任务不对：%+v", got.Task)
	}

	// event 用短号追加到同一任务（task_events.task_id 存 tasks.id）。
	rec = post("/internal/tasks/event", map[string]any{"task_id": ref, "kind": "approved", "detail": "{}"})
	if rec.Code != http.StatusOK {
		t.Fatalf("短号追加事件应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	events, err := env.server.harnessStore().ListTaskEvents(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range events {
		if ev.Kind == "approved" {
			found = true
		}
	}
	if !found {
		t.Fatalf("事件应落在任务 t%d 上：%+v", task.ID, events)
	}
}

// TestInternalQQSend短号引用解析 m<id> / u<id> 换回平台 ID 并限定本群；别群的消息/成员拒绝。
func TestInternalQQSend短号引用解析(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var mu sync.Mutex
	var lastBody map[string]any
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		lastBody = map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&lastBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":{}}`))
	}))
	defer fake.Close()

	env := newAdminTestEnv(t)
	st := env.server.harnessStore()
	ws := "qq_official_bot_a"
	_ = st.Scope(ws).SaveMessage(conversation.Message{
		MessageID: "ROBOT1.0_platform_msg_g1", GroupID: "g1", UserID: "openid-a", Content: "hi", Time: 1,
	})
	_ = st.Scope(ws).SaveMessage(conversation.Message{
		MessageID: "ROBOT1.0_platform_msg_g2", GroupID: "g2", UserID: "openid-b", Content: "hi", Time: 2,
	})
	msgG1 := st.MessageRef(ws, "g1", "ROBOT1.0_platform_msg_g1")
	msgG2 := st.MessageRef(ws, "g2", "ROBOT1.0_platform_msg_g2")
	userG1 := st.EnsureMemberRef(ws, "g1", "openid-a", "张三")
	userG2 := st.EnsureMemberRef(ws, "g2", "openid-b", "李四")

	env.server.obClient = onebot.NewClient(fake.URL, nil, "tok")
	engine := gin.New()
	engine.POST("/internal/channel/send", env.server.handleInternalChannelSend)
	post := func(body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/internal/channel/send", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		return rec
	}

	rec := post(map[string]any{
		"workspace_id": ws, "group_id": "g1", "text": "报告", "reply_to": msgG1, "mention": userG1,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("短号引用发群应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	params, _ := lastBody["params"].(map[string]any)
	segments, _ := params["message"].([]any)
	mu.Unlock()
	if len(segments) != 3 {
		t.Fatalf("应解析出 reply + mention + text 三段，实际 %v", segments)
	}
	replyData, _ := segments[0].(map[string]any)["data"].(map[string]any)
	mentionData, _ := segments[1].(map[string]any)["data"].(map[string]any)
	if replyData["message_id"] != "ROBOT1.0_platform_msg_g1" {
		t.Fatalf("reply_to 短号应换回平台 message_id，实际 %v", replyData)
	}
	if mentionData["user_id"] != "openid-a" {
		t.Fatalf("mention 短号应换回平台 user_id，实际 %v", mentionData)
	}

	// 别群的成员/消息短号：拒绝。
	if rec := post(map[string]any{"workspace_id": ws, "group_id": "g1", "text": "x", "mention": userG2}); rec.Code != http.StatusBadRequest {
		t.Fatalf("别群成员短号应 400，实际 %d：%s", rec.Code, rec.Body.String())
	}
	if rec := post(map[string]any{"workspace_id": ws, "group_id": "g1", "text": "x", "reply_to": msgG2}); rec.Code != http.StatusBadRequest {
		t.Fatalf("别群消息短号应 400，实际 %d：%s", rec.Code, rec.Body.String())
	}
	// 纯数字/平台 ID 仍按原样透传（兼容旧调用）。
	if rec := post(map[string]any{"workspace_id": ws, "group_id": "g1", "text": "x", "reply_to": "m1", "mention_user_id": "u1"}); rec.Code != http.StatusOK {
		t.Fatalf("平台 ID 透传应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
}

// TestInternalQQSettings返回短引用 设置接口带回模型侧短号（root_id/workspace_ref/group_ref/project_ref）。
func TestInternalQQSettings返回短引用(t *testing.T) {
	env := newAdminTestEnv(t)
	st := env.server.harnessStore()
	ws, group := "qq_official_bot_a", "g1"
	if _, err := st.SaveProject(state.Project{ProjectID: "proj_a", Name: "项目A"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MapGroup("proj_a", ws, group, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHarnessSession(ws, group, "qq-root-uuid"); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/internal/channel/settings", env.server.handleInternalChannelSettings)
	req := httptest.NewRequest(http.MethodGet, "/internal/channel/settings?workspace_id="+ws+"&group_id="+group, nil)
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("settings 应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	gs, _, _ := st.GroupSettingsOf(ws, group)
	if body["root_id"] != state.RootRef(gs.ID) {
		t.Fatalf("root_id 不对：%v vs %+v", body, gs)
	}
	if _, leaked := body["root_scope"]; leaked {
		t.Fatalf("不应再返回随机 root_scope：%v", body)
	}
	for _, key := range []string{"workspace_ref", "group_ref", "project_ref"} {
		if v, _ := body[key].(string); v == "" {
			t.Fatalf("应返回 %s：%v", key, body)
		}
	}
	if !strings.HasPrefix(body["group_ref"].(string), "g") || !strings.HasPrefix(body["project_ref"].(string), "p") {
		t.Fatalf("短引用前缀不对：%v", body)
	}
}
