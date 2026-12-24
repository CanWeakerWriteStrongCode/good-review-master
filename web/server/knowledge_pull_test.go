package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"good-review-master/secretbox"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

func Test内部按需下载文档接口鉴权与拉取(t *testing.T) {
	env := newAdminTestEnv(t)
	st := env.server.harnessStore()
	p, err := st.SaveProject(state.Project{ProjectID: "proj_pull", Name: "拉取项目", Status: state.ProjectStatusActive})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.MapGroup("proj_pull", "ws1", "g_pull", nil); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHarnessSession("ws1", "g_pull", "sess-pull-1"); err != nil {
		t.Fatal(err)
	}
	gs, ok, err := st.GroupSettingsOf("ws1", "g_pull")
	if err != nil || !ok {
		t.Fatalf("GroupSettingsOf: ok=%v err=%v", ok, err)
	}

	enc, err := state.EncryptProjectKnowledgeSecrets(state.ProjectKnowledgeConfig{
		Type: state.KnowledgeTypeObjectStorage,
		Storage: &state.ProjectObjectStorage{
			Provider: state.StorageProviderMinIO, Endpoint: "http://127.0.0.1:1", Bucket: "b",
			AccessKeyID: "ak", SecretAccessKey: "sk", PathStyle: "path",
		},
	}, secretbox.DeriveKey("test-credential-key"))
	if err != nil {
		t.Fatal(err)
	}
	rawKc, _ := json.Marshal(enc)
	p.Knowledge = string(rawKc)
	if _, err := st.SaveProject(p); err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	env.server.registerHarnessInternalRoutes(engine)

	post := func(path string, token string, body map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		return rec
	}
	rootScope := state.RootRef(gs.ID)

	if rec := post("/internal/knowledge/doc/download", "", map[string]any{"scope": rootScope, "path": "a.md"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("无 token 应 401，实际 %d", rec.Code)
	}
	rec := post("/internal/knowledge/doc/download", "test-harness-token", map[string]any{"scope": rootScope, "path": "a.md"})
	if rec.Code < 400 || rec.Code == http.StatusUnauthorized || rec.Body.Len() == 0 {
		t.Fatalf("不可达对象存储应返回 JSON 错误，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var errBody map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil || errBody["error"] == nil {
		t.Fatalf("错误响应应为含 error 的 JSON：%s", rec.Body.String())
	}

	rec = post("/internal/knowledge/doc/download", "test-harness-token", map[string]any{"scope": rootScope, "path": "../etc/passwd"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("路径穿越应 400，实际 %d: %s", rec.Code, rec.Body.String())
	}

	rec = post("/internal/knowledge/repo/git-source", "test-harness-token", map[string]any{"scope": rootScope})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未配仓库应 400，实际 %d: %s", rec.Code, rec.Body.String())
	}
}
