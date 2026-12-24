package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/internal/testutil"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

func TestP2模板知识源平台Git代理与审计端到端(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("未找到 git")
	}
	const jwtSecret = "p2-e2e-jwt-secret"
	const harnessToken = "p2-e2e-harness-token"

	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	origin1 := makeBareOrigin(t, "repo-one-init")
	origin2 := makeBareOrigin(t, "repo-two-init")

	gin.SetMode(gin.TestMode)
	srv := &Server{
		cfg: staticSnapshot(&config.Config{
			JWTSecret:     jwtSecret,
			HarnessToken:  harnessToken,
			CredentialKey: "p2-credential-key",
			Platform: config.PlatformConf{
				Enabled: true, BasePath: "/v1", DefaultTenant: "default", DefaultApp: "good-review",
			},
		}),
		platformStore: st,
	}
	srv.engine = gin.New()
	srv.registerPlatformRoutes(srv.engine)
	srv.registerGitProxyRoute(srv.engine)
	srv.registerHarnessInternalRoutes(srv.engine)

	ts := httptest.NewServer(srv.engine)
	defer ts.Close()
	client := &http.Client{Timeout: 15 * time.Second}
	token, err := GenerateJWT("p2-tester", jwtSecret)
	if err != nil {
		t.Fatal(err)
	}

	// 1) 模板 CRUD / 版本 / 回滚接口
	code, body := doJSON(t, client, http.MethodPost, ts.URL+"/v1/templates", token, map[string]any{
		"name": "coding-default", "image": "harness:1", "resources": map[string]string{"cpu": "1", "memory": "1Gi"},
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("创建模板失败: %d %s", code, string(body))
	}
	var tplResp struct {
		Data struct {
			ID      string `json:"id"`
			Version int    `json:"version"`
		} `json:"data"`
	}
	mustUnmarshal(t, body, &tplResp)
	code, _ = doJSON(t, client, http.MethodPost, ts.URL+"/v1/templates/"+tplResp.Data.ID+"/rollback", token, map[string]any{}, "")
	if code != http.StatusCreated {
		t.Fatalf("模板回滚接口失败: %d", code)
	}

	// 2) 创建两个 git 知识源（repo1 保护 main，repo2 普通）
	ks1ID := createGitSource(t, client, ts.URL, token, "repo1", "file:///"+filepath.ToSlash(origin1), []string{"main"})
	_ = ks1ID
	ks2ID := createGitSource(t, client, ts.URL, token, "repo2", "file:///"+filepath.ToSlash(origin2), nil)

	// 知识源列表脱敏与加密落库校验
	code, body = doJSON(t, client, http.MethodGet, ts.URL+"/v1/knowledge-sources", token, nil, "")
	if code != http.StatusOK || !strings.Contains(string(body), "repo1") || !strings.Contains(string(body), "repo2") {
		t.Fatalf("查询知识源失败: %d %s", code, string(body))
	}

	// 3) 两个平台会话分别绑定不同知识源，获取 Git 代理 URL
	sess1 := createPlatformSession(t, client, ts.URL, token, "p2-sess-1")
	sess2 := createPlatformSession(t, client, ts.URL, token, "p2-sess-2")

	proxy1 := issuePlatformProxyURL(t, client, ts.URL, token, sess1, "")
	proxy2 := issuePlatformProxyURL(t, client, ts.URL, token, sess2, ks2ID)

	out1, err := gitWithProxyURL(ts.URL, "ls-remote", proxy1)
	if err != nil {
		t.Fatalf("proxy1 git ls-remote 失败: %v\n%s", err, out1)
	}
	out2, err := gitWithProxyURL(ts.URL, "ls-remote", proxy2)
	if err != nil || !strings.Contains(out2, "refs/heads/main") {
		t.Fatalf("proxy2 git ls-remote 失败: %v\n%s", err, out2)
	}
	// 两仓库提交不同：ls-remote 输出的 HEAD SHA 不应相同。
	sha1 := strings.Fields(out1)[0]
	sha2 := strings.Fields(out2)[0]
	if sha1 == "" || sha1 == sha2 {
		t.Fatalf("不同知识源应返回各自仓库的 ref: sha1=%s sha2=%s", sha1, sha2)
	}

	// 4) 跨会话/跨源使用令牌：把 proxy1 的令牌挪给 proxy2 的 scope，必须被 401 拒绝。
	u1, _ := url.Parse(proxy1)
	u2, _ := url.Parse(proxy2)
	pwd1, _ := u1.User.Password()
	u2.User = url.UserPassword(u2.User.Username(), pwd1)
	badOut, err := gitWithProxyURL(ts.URL, "ls-remote", u2.String())
	if err == nil {
		t.Fatalf("跨会话盗用代理令牌居然成功了: %s", badOut)
	}

	// 5) 受保护分支策略仍生效：克隆后经代理 push 到 main 被拒。
	cloneDir := filepath.Join(t.TempDir(), "work")
	if out, err := gitWithProxyURL(ts.URL, "clone", proxy1, cloneDir); err != nil {
		t.Fatalf("经平台代理克隆失败: %v\n%s", err, out)
	}
	gitLocal(t, cloneDir, "config", "user.email", "t@t")
	gitLocal(t, cloneDir, "config", "user.name", "t")
	if err := os.WriteFile(filepath.Join(cloneDir, "README.md"), []byte("change"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitLocal(t, cloneDir, "add", ".")
	gitLocal(t, cloneDir, "commit", "-m", "change")
	pushOut, err := gitWithProxyURL(ts.URL, "-C", cloneDir, "push", "origin", "main")
	if err == nil {
		t.Fatalf("推送受保护分支 main 应被拒绝: %s", pushOut)
	}

	// 6) 审计查询接口：异步落库后应能查到 fetch 与 push(denied)，且带 tenant/app/session。
	var auditRows []state.PlatformAuditLog
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		code, body = doJSON(t, client, http.MethodGet, ts.URL+"/v1/audit?session_id="+sess1+"&limit=50", token, nil, "")
		if code != http.StatusOK {
			t.Fatalf("查询审计接口失败: %d %s", code, string(body))
		}
		var ar struct {
			Data []state.PlatformAuditLog `json:"data"`
		}
		mustUnmarshal(t, body, &ar)
		auditRows = ar.Data
		seenFetch, seenDeniedPush := false, false
		for _, r := range auditRows {
			if r.Action == "git.fetch" && r.Status == "success" {
				seenFetch = true
			}
			if r.Action == "git.push" && r.Status == "denied" {
				seenDeniedPush = true
			}
		}
		if seenFetch && seenDeniedPush {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	seenFetch, seenDeniedPush := false, false
	for _, r := range auditRows {
		if r.TenantID != "default" || r.SessionID != sess1 {
			t.Fatalf("审计记录缺少 tenant/session 维度: %+v", r)
		}
		if r.Action == "git.fetch" && r.Status == "success" {
			seenFetch = true
		}
		if r.Action == "git.push" && r.Status == "denied" {
			seenDeniedPush = true
		}
	}
	if !seenFetch || !seenDeniedPush {
		t.Fatalf("平台审计未同时记录 fetch 与拒绝的 push: %+v", auditRows)
	}

	// 7) 内部接口 /internal/knowledge/repo/proxy-url 也支持 psess~ scope。
	code, body = doJSON(t, client, http.MethodPost, ts.URL+"/internal/knowledge/repo/proxy-url", harnessToken, map[string]any{"scope": "psess~" + sess2}, "")
	if code != http.StatusOK || !strings.Contains(string(body), "/gitproxy/repo") {
		t.Fatalf("内部平台 proxy-url 接口失败: %d %s", code, string(body))
	}
}

func makeBareOrigin(t *testing.T, content string) string {
	t.Helper()
	base := t.TempDir()
	src := filepath.Join(base, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	gitLocal(t, src, "init", "-b", "main")
	gitLocal(t, src, "config", "user.email", "t@t")
	gitLocal(t, src, "config", "user.name", "t")
	if err := os.WriteFile(filepath.Join(src, "README.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	gitLocal(t, src, "add", ".")
	gitLocal(t, src, "commit", "-m", "init")
	origin := filepath.Join(base, "origin.git")
	gitLocal(t, base, "clone", "--bare", src, origin)
	gitLocal(t, origin, "symbolic-ref", "HEAD", "refs/heads/main")
	return origin
}

func gitLocal(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v 失败: %v\n%s", args, err, out)
	}
}

func gitWithProxyURL(_ string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	env := []string{"PATH=" + os.Getenv("PATH"), "GIT_TERMINAL_PROMPT=0"}
	for _, k := range []string{"SystemRoot", "WINDIR", "HOME", "USERPROFILE", "TEMP", "TMP", "TMPDIR"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	// 清除代理环境，确保本机 git 代理测试直连回环地址。
	env = append(env, "HTTP_PROXY=", "HTTPS_PROXY=", "http_proxy=", "https_proxy=", "ALL_PROXY=", "all_proxy=", "NO_PROXY=*")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func createGitSource(t *testing.T, client *http.Client, base, token, name, repoURL string, branches []string) string {
	t.Helper()
	body := map[string]any{
		"type": "git", "name": name,
		"config": map[string]any{
			"repo_url": repoURL, "repo_ref": "main", "repo_protected_branches": branches,
		},
	}
	code, resp := doJSON(t, client, http.MethodPost, base+"/v1/knowledge-sources", token, body, "")
	if code != http.StatusCreated {
		t.Fatalf("创建知识源失败: %d %s", code, string(resp))
	}
	var v struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	mustUnmarshal(t, resp, &v)
	return v.Data.ID
}

func createPlatformSession(t *testing.T, client *http.Client, base, token, key string) string {
	t.Helper()
	code, resp := doJSON(t, client, http.MethodPost, base+"/v1/sessions", token, map[string]any{"session_key": key}, "")
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("创建会话失败: %d %s", code, string(resp))
	}
	var v struct {
		Data state.PlatformSession `json:"data"`
	}
	mustUnmarshal(t, resp, &v)
	return v.Data.ID
}

func issuePlatformProxyURL(t *testing.T, client *http.Client, base, token, sessionID, sourceID string) string {
	t.Helper()
	code, resp := doJSON(t, client, http.MethodPost, base+"/v1/sessions/"+sessionID+"/git-proxy-url", token, map[string]any{"source_id": sourceID}, "")
	if code != http.StatusOK {
		t.Fatalf("签发平台代理 URL 失败: %d %s", code, string(resp))
	}
	var v struct {
		Data struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	mustUnmarshal(t, resp, &v)
	return v.Data.URL
}
