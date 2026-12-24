package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"good-review-master/knowledge"
	"good-review-master/mcpserver"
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

	rec = post("/internal/knowledge/repo/branches", "test-harness-token", map[string]any{"scope": rootScope})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未配仓库应 400，实际 %d: %s", rec.Code, rec.Body.String())
	}
	rec = post("/internal/knowledge/repo/proxy-url", "test-harness-token", map[string]any{"scope": rootScope})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未配仓库 proxy-url 应 400，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

func Test内部代理地址接口与Git代理路由鉴权(t *testing.T) {
	env := newAdminTestEnv(t)
	st := env.server.harnessStore()
	p, err := st.SaveProject(state.Project{ProjectID: "proj_gitproxy", Name: "代理项目", Status: state.ProjectStatusActive})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.MapGroup("proj_gitproxy", "ws1", "g_proxy", nil); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHarnessSession("ws1", "g_proxy", "sess-proxy-1"); err != nil {
		t.Fatal(err)
	}
	gs, ok, err := st.GroupSettingsOf("ws1", "g_proxy")
	if err != nil || !ok {
		t.Fatalf("GroupSettingsOf: ok=%v err=%v", ok, err)
	}
	enc, err := state.EncryptProjectKnowledgeSecrets(state.ProjectKnowledgeConfig{
		RepoURL: "https://git.example.com/org/repo.git",
		RepoRef: "main",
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
	env.server.registerGitProxyRoute(engine)

	rootScope := state.RootRef(gs.ID)
	raw, _ := json.Marshal(map[string]any{"scope": rootScope})
	req := httptest.NewRequest(http.MethodPost, "/internal/knowledge/repo/proxy-url", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-harness-token")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy-url 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		OK        bool   `json:"ok"`
		URL       string `json:"url"`
		ExpiresAt int64  `json:"expires_at"`
		Branch    string `json:"branch"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || !body.OK {
		t.Fatalf("proxy-url 响应不对：%s", rec.Body.String())
	}
	if !strings.Contains(body.URL, "://"+rootScope+":") || !strings.Contains(body.URL, "@") || !strings.HasSuffix(body.URL, "/gitproxy/repo") {
		t.Fatalf("代理地址格式不对：%s", body.URL)
	}
	if body.ExpiresAt <= 0 || body.Branch != "main" {
		t.Fatalf("proxy-url 字段不对：%+v", body)
	}

	// /gitproxy 路由：无 Basic 鉴权必须 401（且不泄露任何项目信息）
	req2 := httptest.NewRequest(http.MethodGet, "/gitproxy/repo/info/refs?service=git-upload-pack", nil)
	rec2 := httptest.NewRecorder()
	engine.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("无凭据访问 gitproxy 应 401，实际 %d: %s", rec2.Code, rec2.Body.String())
	}
	// 伪造 Basic 令牌也必须 401
	req3 := httptest.NewRequest(http.MethodGet, "/gitproxy/repo/info/refs?service=git-upload-pack", nil)
	req3.SetBasicAuth(rootScope, "9999999999.bad")
	rec3 := httptest.NewRecorder()
	engine.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusUnauthorized {
		t.Fatalf("错误令牌访问 gitproxy 应 401，实际 %d: %s", rec3.Code, rec3.Body.String())
	}
}

func TestGit代理审计接口(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("未找到 git")
	}
	env := newAdminTestEnv(t)
	st := env.server.harnessStore()

	// 准备一个本地 bare 仓库（含一个提交）作为代理上游
	base := t.TempDir()
	work := filepath.Join(base, "work")
	bare := filepath.Join(base, "origin.git")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		if dir != "" {
			cmd.Dir = dir
		}
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v 失败：%v\n%s", args, err, out)
		}
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	run(work, "init", "-b", "main")
	run(work, "config", "user.email", "t@t")
	run(work, "config", "user.name", "t")
	if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(work, "add", ".")
	run(work, "commit", "-m", "init")
	run(base, "clone", "--bare", work, bare)

	p, err := st.SaveProject(state.Project{ProjectID: "proj_audit", Name: "审计项目", Status: state.ProjectStatusActive})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.MapGroup("proj_audit", "ws1", "g_audit", nil); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHarnessSession("ws1", "g_audit", "sess-audit-1"); err != nil {
		t.Fatal(err)
	}
	gs, ok, err := st.GroupSettingsOf("ws1", "g_audit")
	if err != nil || !ok {
		t.Fatalf("GroupSettingsOf: ok=%v err=%v", ok, err)
	}
	enc, err := state.EncryptProjectKnowledgeSecrets(state.ProjectKnowledgeConfig{
		RepoURL: "file:///" + filepath.ToSlash(bare),
	}, secretbox.DeriveKey("test-credential-key"))
	if err != nil {
		t.Fatal(err)
	}
	rawKc, _ := json.Marshal(enc)
	p.Knowledge = string(rawKc)
	if _, err := st.SaveProject(p); err != nil {
		t.Fatal(err)
	}

	env.server.registerGitProxyRoute(env.engine)
	ts := httptest.NewServer(env.engine)
	defer ts.Close()
	svc, err := env.server.pullKnowledgeService()
	if err != nil {
		t.Fatal(err)
	}
	info, err := svc.ProxyURLForScope(mcpserver.KnowledgeScope{Scope: state.RootRef(gs.ID)}, ts.URL)
	if err != nil {
		t.Fatal(err)
	}

	// 触发一次真实的经代理 ls-remote（产生 fetch 审计记录）
	cmd := exec.Command("git", "ls-remote", info.URL)
	envVars := make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		k := strings.SplitN(kv, "=", 2)[0]
		if k == "HTTP_PROXY" || k == "HTTPS_PROXY" || k == "http_proxy" || k == "https_proxy" {
			continue
		}
		envVars = append(envVars, kv)
	}
	cmd.Env = append(envVars, "GIT_TERMINAL_PROMPT=0", "NO_PROXY=*", "no_proxy=*")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("经代理 ls-remote 失败：%v\n%s", err, out)
	}

	res := env.do(t, http.MethodGet, "/api/gitproxy/audits?project_id=proj_audit&limit=10", nil)
	if res.Code != 200 {
		t.Fatalf("审计接口应 200，实际 %+v", res)
	}
	data := decodeData[struct {
		Items []knowledge.GitProxyAudit `json:"items"`
	}](t, res)
	if len(data.Items) == 0 {
		t.Fatal("审计接口应返回至少一条代理记录")
	}
	first := data.Items[0]
	if first.ProjectID != "proj_audit" || first.Action != "fetch" || first.Status != 200 || first.Scope != state.RootRef(gs.ID) {
		t.Fatalf("审计记录字段不对：%+v", first)
	}
	// 过滤其他项目应返回空
	res2 := env.do(t, http.MethodGet, "/api/gitproxy/audits?project_id=other_proj", nil)
	data2 := decodeData[struct {
		Items []knowledge.GitProxyAudit `json:"items"`
	}](t, res2)
	if len(data2.Items) != 0 {
		t.Fatalf("其他项目不应有审计记录：%+v", data2.Items)
	}
}
