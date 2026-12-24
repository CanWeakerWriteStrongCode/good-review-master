package knowledge

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"good-review-master/internal/testutil"
	"good-review-master/platform/secret"
	"good-review-master/state"
)

func Test知识源加密落库脱敏更新与Git解析(t *testing.T) {
	ctx := context.Background()
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	broker, err := secret.New("ks-test-pass")
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, broker)

	// git:// 协议直接拒绝。
	if _, err := mgr.Create(ctx, "default", "app1", TypeGit, "bad", map[string]any{"repo_url": "git://host/repo"}); err == nil {
		t.Fatal("git:// 应被拒绝")
	}

	// 创建 git 知识源（内嵌 token 凭据）。
	const secretToken = "ghp_super_secret_token_123"
	view, err := mgr.Create(ctx, "default", "app1", TypeGit, "main-repo", map[string]any{
		"repo_url":                "https://example.com/org/repo.git",
		"repo_ref":                "main",
		"repo_protected_branches": []any{"main", "refs/heads/release"},
		"repo_credential": map[string]any{
			"type": "token", "username": "oauth2", "token": secretToken,
		},
	})
	if err != nil {
		t.Fatalf("Create git source: %v", err)
	}
	// 视图脱敏，分支规范化（去 refs/heads/）。
	rawJSONBytes, _ := json.Marshal(view.Config)
	rawJSON := string(rawJSONBytes)
	if strings.Contains(rawJSON, secretToken) {
		t.Fatalf("视图泄露了 token: %s", rawJSON)
	}
	credOut := view.Config["repo_credential"].(map[string]any)
	if credOut["token"] != "***" {
		t.Fatalf("token 应显示 ***: %+v", credOut)
	}

	// 数据库里的密文不带明文 token，且带 enc:v1: 前缀。
	rawRow, ok, err := st.GetPlatformKnowledgeSource(ctx, view.ID)
	if err != nil || !ok || !strings.HasPrefix(rawRow.ConfigEncrypted, "enc:v1:") || strings.Contains(rawRow.ConfigEncrypted, secretToken) {
		t.Fatalf("落库未正确加密: enc=%q err=%v", rawRow.ConfigEncrypted, err)
	}

	// 会话与平台 Git scope 解析。
	sess, _, err := st.CreatePlatformSession(ctx, state.PlatformSession{
		ID: "sess_ks1", TenantID: "default", AppID: "app1", SessionKey: "k1", Status: state.PlatformSessionReady,
	})
	if err != nil {
		t.Fatal(err)
	}
	target, err := mgr.ResolveGitScope(ctx, "psess~"+sess.ID)
	if err != nil {
		t.Fatalf("ResolveGitScope: %v", err)
	}
	if target.RepoCredential == nil || target.RepoCredential.Token != secretToken || len(target.ProtectedBranches) != 2 || target.ProtectedBranches[1] != "release" {
		t.Fatalf("解析出的仓库配置不正确: %+v", target)
	}

	// 更新时 token 传 "***" 不覆盖旧值。
	if _, err := mgr.Update(ctx, "default", view.ID, map[string]any{
		"repo_url":        "https://example.com/org/repo2.git",
		"repo_credential": map[string]any{"token": "***"},
	}, "active"); err != nil {
		t.Fatal(err)
	}
	target2, err := mgr.ResolveGitScope(ctx, "psess~"+sess.ID)
	if err != nil || target2.RepoCredential.Token != secretToken || target2.RepoURL != "https://example.com/org/repo2.git" {
		t.Fatalf("传 *** 不应覆盖原 token: %+v err=%v", target2, err)
	}

	// 跨租户知识源挂载到会话必须被拒绝（即使有 sourceID）。
	otherView, err := mgr.Create(ctx, "other-tenant", "app1", TypeGit, "other", map[string]any{"repo_url": "https://example.com/other.git"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.ResolveGitScope(ctx, "psess~"+sess.ID+"~"+otherView.ID); err != ErrAccessDenied {
		t.Fatalf("跨租户引用 sourceID 应 ErrAccessDenied，实际 %v", err)
	}
}
