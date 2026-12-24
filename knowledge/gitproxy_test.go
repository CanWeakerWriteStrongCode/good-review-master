package knowledge

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"good-review-master/config"
	"good-review-master/internal/testutil"
	"good-review-master/mcpserver"
	"good-review-master/secretbox"
	"good-review-master/state"
)

func cleanGitEnv(extra ...string) []string {
	drop := map[string]bool{
		"HTTP_PROXY": true, "HTTPS_PROXY": true, "ALL_PROXY": true,
		"http_proxy": true, "https_proxy": true, "all_proxy": true,
	}
	env := make([]string, 0, len(os.Environ())+8)
	for _, kv := range os.Environ() {
		k := strings.SplitN(kv, "=", 2)[0]
		if drop[k] {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "GIT_TERMINAL_PROMPT=0", "NO_PROXY=*", "no_proxy=*")
	return append(env, extra...)
}

func runGitCmd(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = cleanGitEnv()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func proxyURLWithUser(raw, scope, pass string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u.User = url.UserPassword(scope, pass)
	return u.String()
}

func mustGitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := runGitCmd(t, dir, args...)
	if err != nil {
		t.Fatalf("git %v 失败：%v\n%s", args, err, out)
	}
	return strings.TrimSpace(out)
}

func TestGit代理原生克隆提交推送与策略(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("未找到 git")
	}
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fx := seedScopeFixture(t, st)
	key := secretbox.DeriveKey("proxy-test-key")

	// 1) 造一个 bare 远端仓库：main 有初始提交，另有 feature-x 分支
	base := t.TempDir()
	src := filepath.Join(base, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	mustGitCmd(t, src, "init", "-b", "main")
	mustGitCmd(t, src, "config", "user.email", "t@t")
	mustGitCmd(t, src, "config", "user.name", "t")
	if err := os.WriteFile(filepath.Join(src, "README.md"), []byte("hello proxy v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGitCmd(t, src, "add", ".")
	mustGitCmd(t, src, "commit", "-m", "init")
	mustGitCmd(t, src, "checkout", "-b", "feature-x")
	if err := os.WriteFile(filepath.Join(src, "feature.txt"), []byte("feature"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGitCmd(t, src, "add", ".")
	mustGitCmd(t, src, "commit", "-m", "feat")
	mustGitCmd(t, src, "checkout", "main")
	origin := filepath.Join(base, "origin.git")
	mustGitCmd(t, base, "clone", "--bare", src, origin)
	mustGitCmd(t, origin, "symbolic-ref", "HEAD", "refs/heads/main")

	repoURL := "file:///" + filepath.ToSlash(origin)
	enc, err := state.EncryptProjectKnowledgeSecrets(state.ProjectKnowledgeConfig{
		RepoURL:               repoURL,
		RepoRef:               "main",
		RepoProtectedBranches: []string{"main"},
	}, key)
	if err != nil {
		t.Fatal(err)
	}
	rawKc, _ := json.Marshal(enc)
	p1, _, _ := st.GetProject("p1")
	p1.Knowledge = string(rawKc)
	if _, err := st.SaveProject(p1); err != nil {
		t.Fatal(err)
	}

	svc := New(st, func() *config.Config { return &config.Config{CredentialKey: "proxy-test-key"} })
	mux := http.NewServeMux()
	mux.HandleFunc("/gitproxy/", svc.ServeGitProxy)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	scope := mcpserver.KnowledgeScope{Scope: fx.root1Scope}
	info, err := svc.ProxyURLForScope(scope, ts.URL)
	if err != nil {
		t.Fatalf("ProxyURLForScope: %v", err)
	}
	if !strings.Contains(info.URL, "/gitproxy/repo") || !strings.HasPrefix(info.URL, "http://") {
		t.Fatalf("代理地址格式不对：%s", info.URL)
	}

	// 2) 原生 git clone（走代理 -> Go 桥接本地 git-upload-pack）
	dst := filepath.Join(base, "clone")
	out, err := runGitCmd(t, base, "clone", info.URL, dst)
	if err != nil {
		t.Fatalf("git clone 经代理失败：%v\n%s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(dst, "README.md"))
	if err != nil || string(data) != "hello proxy v1" {
		t.Fatalf("克隆内容不对：%q err=%v", data, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "feature.txt")); err == nil {
		t.Fatal("默认分支 main 不应包含 feature.txt")
	}
	// 切到远端已有分支（走代理 fetch）
	if out, err := runGitCmd(t, dst, "checkout", "feature-x"); err != nil {
		t.Fatalf("checkout feature-x 失败：%v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dst, "feature.txt")); err != nil {
		t.Fatal("feature-x 应包含 feature.txt")
	}
	mustGitCmd(t, dst, "checkout", "main")

	// 3) 本地建分支、提交并原生 git push 回远端（经代理 -> Go 桥接 git-receive-pack）
	mustGitCmd(t, dst, "config", "user.email", "ai@local")
	mustGitCmd(t, dst, "config", "user.name", "ai")
	mustGitCmd(t, dst, "checkout", "-b", "feat/ai-work")
	if err := os.WriteFile(filepath.Join(dst, "ai.txt"), []byte("from ai"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGitCmd(t, dst, "add", ".")
	mustGitCmd(t, dst, "commit", "-m", "ai commit")
	if out, err := runGitCmd(t, dst, "push", "origin", "feat/ai-work"); err != nil {
		t.Fatalf("原生 git push 经代理失败：%v\n%s", err, out)
	}
	if sha := mustGitCmd(t, origin, "rev-parse", "refs/heads/feat/ai-work"); sha == "" {
		t.Fatal("远端未收到 feat/ai-work 分支")
	}

	// 4) 受保护分支 main 拒绝推送
	mustGitCmd(t, dst, "checkout", "main")
	if err := os.WriteFile(filepath.Join(dst, "main-edit.txt"), []byte("edit main"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGitCmd(t, dst, "add", ".")
	mustGitCmd(t, dst, "commit", "-m", "edit main")
	out, err = runGitCmd(t, dst, "push", "origin", "main")
	if err == nil {
		t.Fatalf("受保护分支 main 推送应被拒绝，实际成功：\n%s", out)
	}
	if !strings.Contains(out, "受保护") {
		t.Fatalf("受保护分支拒绝应带可读原因，实际输出：%s", out)
	}
	if sha := mustGitCmd(t, origin, "rev-parse", "refs/heads/main"); sha != mustGitCmd(t, dst, "rev-parse", "HEAD~1") {
		t.Fatal("远端 main 不应被更新")
	}

	// 5) 禁止删除远端分支
	out, err = runGitCmd(t, dst, "push", "origin", "--delete", "feat/ai-work")
	if err == nil {
		t.Fatalf("删除远端分支应被代理拒绝，实际成功：\n%s", out)
	}
	if !strings.Contains(out, "禁止删除") {
		t.Fatalf("删除分支拒绝应带可读原因，实际输出：%s", out)
	}
	if sha, err := runGitCmd(t, origin, "rev-parse", "--verify", "refs/heads/feat/ai-work"); err != nil || strings.TrimSpace(sha) == "" {
		t.Fatal("远端 feat/ai-work 不应被删除")
	}

	// 6) 禁止推送 tag 等非分支 ref
	mustGitCmd(t, dst, "tag", "v1")
	out, err = runGitCmd(t, dst, "push", "origin", "refs/tags/v1")
	if err == nil {
		t.Fatalf("推送 tag 应被代理拒绝，实际成功：\n%s", out)
	}
	if !strings.Contains(out, "仅允许推送分支") {
		t.Fatalf("推送 tag 拒绝应带可读原因，实际输出：%s", out)
	}

	// 7) 令牌错误 / 过期 / 跨项目：401 且不泄露任何凭据
	pu, _ := url.Parse(info.URL)
	tok, _ := pu.User.Password()
	badURL := proxyURLWithUser(info.URL, scope.Scope, "9999999999.deadbeef")
	if out, err := runGitCmd(t, base, "ls-remote", badURL); err == nil {
		t.Fatalf("错误令牌不应成功：%s", out)
	}
	expiredTok := "1." + svc.signGitProxyToken(scope.Scope, "p1", 1)
	expiredURL := proxyURLWithUser(info.URL, scope.Scope, expiredTok)
	if out, err := runGitCmd(t, base, "ls-remote", expiredURL); err == nil {
		t.Fatalf("过期令牌不应成功：%s", out)
	}
	// 用 p2 的 scope 配 p1 的令牌：项目绑定不匹配，必须拒绝
	crossURL := proxyURLWithUser(info.URL, fx.root2Scope, tok)
	if out, err := runGitCmd(t, base, "ls-remote", crossURL); err == nil {
		t.Fatalf("跨项目 scope 不应成功：%s", out)
	}
	// 合法令牌直接访问 info/refs 应 200
	req, _ := http.NewRequest(http.MethodGet, strings.Replace(info.URL, "/gitproxy/repo", "/gitproxy/repo/info/refs?service=git-upload-pack", 1), nil)
	req.SetBasicAuth(scope.Scope, tok)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("合法令牌访问 info/refs 应 200，实际 %d", resp.StatusCode)
	}
	// 错误令牌访问 info/refs 应 401
	req2, _ := http.NewRequest(http.MethodGet, strings.Replace(info.URL, "/gitproxy/repo", "/gitproxy/repo/info/refs?service=git-upload-pack", 1), nil)
	req2.SetBasicAuth(scope.Scope, "bad")
	resp2, err := ts.Client().Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("错误令牌应 401，实际 %d", resp2.StatusCode)
	}

	// 8) 审计记录：包含 fetch/push 成功与策略拒绝（403），按项目过滤且支持 limit
	audits := svc.RecentGitProxyAudits("p1", 200)
	sawFetch, sawPush, sawDenied := false, false, false
	for _, a := range audits {
		if a.Action == "fetch" && a.Status == 200 {
			sawFetch = true
		}
		if a.Action == "push" && a.Status == 200 && len(a.Refs) > 0 {
			for _, r := range a.Refs {
				if r == "refs/heads/feat/ai-work" {
					sawPush = true
				}
			}
		}
		if a.Action == "push" && a.Status == 403 && strings.Contains(a.Error, "受保护") {
			sawDenied = true
		}
	}
	if !sawFetch || !sawPush || !sawDenied {
		t.Fatalf("审计记录不完整：fetch=%v push=%v denied=%v audits=%+v", sawFetch, sawPush, sawDenied, audits)
	}
	if got := svc.RecentGitProxyAudits("p2", 50); len(got) != 0 {
		t.Fatalf("按其他项目过滤应无记录，实际 %+v", got)
	}
	if got := svc.RecentGitProxyAudits("p1", 1); len(got) != 1 {
		t.Fatalf("limit=1 应只返回 1 条，实际 %d", len(got))
	}
}

func TestGit代理HTTP上游转发注入凭据且不透传客户端令牌(t *testing.T) {
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fx := seedScopeFixture(t, st)
	key := secretbox.DeriveKey("proxy-http-key")

	var gotAuth, gotPath, gotService string
	var gotGitProtocol string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		gotService = r.URL.Query().Get("service")
		gotGitProtocol = r.Header.Get("Git-Protocol")
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		_, _ = w.Write([]byte("001e# service=git-upload-pack\n0000fake-advert"))
	}))
	defer upstream.Close()

	enc, err := state.EncryptProjectKnowledgeSecrets(state.ProjectKnowledgeConfig{
		RepoURL: upstream.URL + "/org/repo.git",
		RepoCredential: &state.ProjectRepoCredential{
			Type: "token", Username: "oauth2", Token: "real-secret-token",
		},
	}, key)
	if err != nil {
		t.Fatal(err)
	}
	rawKc, _ := json.Marshal(enc)
	p1, _, _ := st.GetProject("p1")
	p1.Knowledge = string(rawKc)
	if _, err := st.SaveProject(p1); err != nil {
		t.Fatal(err)
	}
	svc := New(st, func() *config.Config { return &config.Config{CredentialKey: "proxy-http-key"} })
	mux := http.NewServeMux()
	mux.HandleFunc("/gitproxy/", svc.ServeGitProxy)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	info, err := svc.ProxyURLForScope(mcpserver.KnowledgeScope{Scope: fx.root1Scope}, ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	u := strings.Replace(info.URL, "/gitproxy/repo", "/gitproxy/repo/info/refs?service=git-upload-pack", 1)
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Git-Protocol", "version=2")
	// 用 URL userinfo 里的代理令牌做 Basic 认证
	pu, _ := url.Parse(info.URL)
	tokPart, _ := pu.User.Password()
	req.SetBasicAuth(pu.User.Username(), tokPart)

	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("代理应 200，实际 %d", resp.StatusCode)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("oauth2:real-secret-token"))
	if gotAuth != wantAuth {
		t.Fatalf("上游收到的 Authorization 不对：%q，want %q", gotAuth, wantAuth)
	}
	if gotPath != "/org/repo.git/info/refs" || gotService != "git-upload-pack" || gotGitProtocol != "version=2" {
		t.Fatalf("上游请求转发不对：path=%s service=%s proto=%s", gotPath, gotService, gotGitProtocol)
	}
}

func TestGit代理SSH命令构造与临时私钥清理(t *testing.T) {
	keyText := "-----BEGIN OPENSSH PRIVATE KEY-----\nAAAA\n-----END OPENSSH PRIVATE KEY-----\n"
	cred := &state.ProjectRepoCredential{Type: "ssh_key", PrivateKey: keyText}
	spec, err := buildGitBridge("git@git.example.com:team/repo.git", cred, "info/refs", "git-upload-pack")
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(spec.cmd.Args, " ")
	if spec.cmd.Args[0] != "ssh" || !strings.Contains(args, "git@git.example.com") ||
		!strings.Contains(args, "git-upload-pack 'team/repo.git'") || !strings.Contains(args, "-i ") {
		t.Fatalf("ssh 桥接命令不对：%s", args)
	}
	// 私钥文件存在且权限受限；cleanup 后必须删除
	keyArgIdx := -1
	for i, a := range spec.cmd.Args {
		if a == "-i" && i+1 < len(spec.cmd.Args) {
			keyArgIdx = i + 1
		}
	}
	if keyArgIdx < 0 {
		t.Fatal("未找到 -i 参数")
	}
	keyPath := spec.cmd.Args[keyArgIdx]
	if _, err := os.Stat(keyPath); err != nil {
		t.Fatalf("临时私钥文件应存在：%v", err)
	}
	if strings.Contains(args, "AAAA") {
		t.Fatal("私钥内容不应出现在命令行参数")
	}
	spec.cleanup()
	if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
		t.Fatalf("cleanup 后临时私钥应删除，stat err=%v", err)
	}

	// ssh:// 带端口与路径保留前导斜杠
	spec2, err := buildGitBridge("ssh://git@git.example.com:2222/team/repo.git", nil, "git-receive-pack", "git-receive-pack")
	if err != nil {
		t.Fatal(err)
	}
	args2 := strings.Join(spec2.cmd.Args, " ")
	if !strings.Contains(args2, "-p 2222") || !strings.Contains(args2, "git-receive-pack '/team/repo.git'") {
		t.Fatalf("ssh:// 桥接命令不对：%s", args2)
	}
	spec2.cleanup()
}
