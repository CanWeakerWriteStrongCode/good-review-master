package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"good-review-master/onebot"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

// TestInternalQQSend按工作空间绑定出站地址 覆盖冒烟中暴露的问题：
// 根 Client 的 base 为空，/internal/qq/send 直接用它发送必然返回 502「该账号没有配置出站地址」。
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
	engine.POST("/internal/qq/send", s.handleInternalQQSend)

	post := func(body map[string]any) int {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/internal/qq/send", bytes.NewReader(raw))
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
	engine2.POST("/internal/qq/send", s2.handleInternalQQSend)
	raw, _ := json.Marshal(map[string]any{"workspace_id": "qq_bot_a", "group_id": "g1", "text": "x"})
	req := httptest.NewRequest(http.MethodPost, "/internal/qq/send", bytes.NewReader(raw))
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

// TestInternalTaskSync来源冲突破返回409 同一入站消息再派新 task_id 时 handler 返回 409 并带回已有任务，
// 插件收到 4xx 会直接报给模型而不是入离线队列无限重试（冒烟中曾 500 令队列被 133 次重试堵死）。
func TestInternalTaskSync来源冲突破返回409(t *testing.T) {
	env := newAdminTestEnv(t)
	st := env.server.harnessStore()
	if st == nil {
		t.Fatal("state 未初始化")
	}
	if _, err := st.UpsertTaskFromHarness(state.Task{
		TaskID: "q_old", ProjectID: "proj_a", WorkspaceID: "w1", GroupID: "g1",
		SourceMessageID: "m1", Kind: state.TaskKindProjectQuery, Status: state.TaskStatusQuerying, Brief: "查进程",
	}); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST("/internal/tasks/sync", env.server.handleInternalTaskSync)

	raw := []byte(`{"task_id":"q_new","kind":"project_query","project_id":"proj_a","workspace_id":"w1","group_id":"g1","source_message_id":"m1","status":"querying","brief":"重复派发"}`)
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
	if body.ExistingTask == nil || body.ExistingTask.TaskID != "q_old" {
		t.Fatalf("409 应带回已存在任务 q_old，实际 %s", rec.Body.String())
	}
	if body.Error == "" {
		t.Fatal("409 应带错误说明")
	}
}
