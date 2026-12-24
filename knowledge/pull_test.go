package knowledge

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"good-review-master/config"
	"good-review-master/internal/testutil"
	"good-review-master/mcpserver"
	"good-review-master/secretbox"
	"good-review-master/state"
)

func Test按需拉取云文档与仓库凭据下发(t *testing.T) {
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fx := seedScopeFixture(t, st)
	key := secretbox.DeriveKey("pull-test-key")

	objects := map[string]string{
		"team-docs/guide/intro.md": "# 按需拉取\n\n本地文件读取。",
		"team-docs/guide/spec.bin": "\x00\x01\x02binary",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/docs-bucket/")
		v, ok := objects[key]
		if !ok {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<Error><Code>NoSuchKey</Code><Message>not found</Message></Error>`))
			return
		}
		_, _ = w.Write([]byte(v))
	}))
	defer srv.Close()

	encStorage, err := state.EncryptProjectKnowledgeSecrets(state.ProjectKnowledgeConfig{
		Type: state.KnowledgeTypeObjectStorage,
		Storage: &state.ProjectObjectStorage{
			Provider: state.StorageProviderMinIO, Endpoint: srv.URL, Bucket: "docs-bucket", Prefix: "team-docs",
			AccessKeyID: "ak", SecretAccessKey: "sk-plain", PathStyle: "path",
		},
	}, key)
	if err != nil {
		t.Fatal(err)
	}
	p1, _, _ := st.GetProject("p1")
	raw, _ := json.Marshal(encStorage)
	p1.Knowledge = string(raw)
	if _, err := st.SaveProject(p1); err != nil {
		t.Fatal(err)
	}

	svc := New(st, func() *config.Config { return &config.Config{CredentialKey: "pull-test-key"} })
	scope := mcpserver.KnowledgeScope{Scope: fx.task1Scope}

	// 二进制文档也可直接拉取字节（不像 read_project_doc 拒绝二进制），SHA256 正确。
	data, sha, err := svc.DownloadDocForScope(context.Background(), scope, "guide/spec.bin")
	if err != nil || string(data) != "\x00\x01\x02binary" {
		t.Fatalf("DownloadDocForScope spec.bin = %q, %v", data, err)
	}
	if len(sha) != 64 || !hexValid(sha) {
		t.Fatalf("sha256 格式不对：%s", sha)
	}
	mdData, _, err := svc.DownloadDocForScope(context.Background(), mcpserver.KnowledgeScope{Scope: fx.root1Scope}, "guide/intro.md")
	if err != nil || string(mdData) != objects["team-docs/guide/intro.md"] {
		t.Fatalf("DownloadDocForScope intro = %q, %v", mdData, err)
	}

	// 路径穿越、Windows ADS 冒号、.git、保留名一律拒绝。
	for _, bad := range []string{"../x", "guide/../../x", "guide/a.txt:ads", ".git/config", "guide/CON.md", "guide/end./a.txt"} {
		if _, _, err := svc.DownloadDocForScope(context.Background(), scope, bad); !errors.Is(err, ErrPullDocInvalid) {
			t.Fatalf("非法路径 %q 应拒绝，实际 %v", bad, err)
		}
	}
	// 不存在对象返回错误。
	if _, _, err := svc.DownloadDocForScope(context.Background(), scope, "guide/missing.md"); err == nil {
		t.Fatal("不存在对象应报错")
	}
	// 跨项目 scope（p2 未配 object_storage）拒绝。
	if _, _, err := svc.DownloadDocForScope(context.Background(), mcpserver.KnowledgeScope{Scope: fx.root2Scope}, "guide/intro.md"); err == nil {
		t.Fatal("未配置对象存储的项目 scope 不应拉到文档")
	}

	// 代码仓库凭据解密下发（含子代理任务 scope）。
	if _, err := svc.RepoGitSourceForScope(mcpserver.KnowledgeScope{Scope: fx.task1Scope}); err == nil {
		t.Fatal("未配置 repo_url 时仓库源应报错")
	}
	repoEnc, err := state.EncryptProjectKnowledgeSecrets(state.ProjectKnowledgeConfig{
		RepoURL: "https://git.example.com/org/repo.git", RepoRef: "main", RepoPath: "src",
		RepoCredential: &state.ProjectRepoCredential{Type: "token", Username: "bot", Token: "ghp-secret"},
	}, key)
	if err != nil {
		t.Fatal(err)
	}
	repoRaw, _ := json.Marshal(repoEnc)
	p1.Knowledge = string(repoRaw)
	if _, err := st.SaveProject(p1); err != nil {
		t.Fatal(err)
	}
	src, err := svc.RepoGitSourceForScope(mcpserver.KnowledgeScope{Scope: fx.task1Scope})
	if err != nil {
		t.Fatal(err)
	}
	if src.RepoURL != "https://git.example.com/org/repo.git" || src.RepoRef != "main" || src.RepoPath != "src" ||
		src.CredType != "token" || src.Username != "bot" || src.Token != "ghp-secret" {
		t.Fatalf("RepoGitSource 解密下发不符：%+v", src)
	}
}

func hexValid(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil
}

