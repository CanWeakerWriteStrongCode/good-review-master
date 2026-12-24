package state

import (
	"strings"
	"testing"
)

func TestValidateRepoURL(t *testing.T) {
	valid := []string{
		"",
		"https://github.com/org/repo.git",
		"http://git.example.com/team/repo",
		"ssh://git@git.example.com/team/repo.git",
		"file:///srv/git/repo.git",
		"git@git.example.com:team/repo.git",
		"D:/repos/demo",
		`D:\repos\demo`,
		"/srv/git/demo",
	}
	for _, raw := range valid {
		if err := ValidateRepoURL(raw); err != nil {
			t.Errorf("ValidateRepoURL(%q) 应通过，实际 err=%v", raw, err)
		}
	}

	invalid := []string{
		"ftp://example.com/repo.git",
		"ext::sh -c whoami",
		"--upload-pack=evil",
		"repo/relative",
		"https://user:secret@github.com/org/repo.git",
		"https://token@github.com/org/repo.git",
		"file://user:secret@example.com/srv/repo.git",
		"https://github.com/org/repo .git",
		"https://github.com/org/repo\nrm -rf /",
		"https://github.com/org/repo;rm",
		"https://github.com/org/repo|cat",
		"https://github.com/org/repo$(id)",
		"https://github.com",
		"https://github.com/",
		"git@host:",
		strings.Repeat("a", MaxRepoURLLength+1),
	}
	for _, raw := range invalid {
		if err := ValidateRepoURL(raw); err == nil {
			t.Errorf("ValidateRepoURL(%q) 应被拒绝", raw)
		}
	}
	// git:// 明确提示改用 https/ssh
	if err := ValidateRepoURL("git://git.example.com/repo.git"); err == nil || !strings.Contains(err.Error(), "https://") {
		t.Fatalf("git:// 应被拒绝并提示改用 https，实际 err=%v", err)
	}
}

func TestValidateRepoRef与RepoPath(t *testing.T) {
	if err := ValidateRepoRef(""); err != nil {
		t.Fatalf("空 repo_ref 应通过：%v", err)
	}
	if err := ValidateRepoRef("feature/auth-v2"); err != nil {
		t.Fatalf("普通分支名应通过：%v", err)
	}
	for _, bad := range []string{"-c", "a b", "a..b", "a@{0}", "a~1", "a:b", "a?b", "a*b", "a[b", "a\\b"} {
		if err := ValidateRepoRef(bad); err == nil {
			t.Errorf("ValidateRepoRef(%q) 应被拒绝", bad)
		}
	}

	if err := ValidateRepoPath("docs/api"); err != nil {
		t.Fatalf("相对子目录应通过：%v", err)
	}
	if err := ValidateRepoPath(`docs\api`); err != nil {
		t.Fatalf("反斜杠相对子目录应通过：%v", err)
	}
	for _, bad := range []string{"/abs/path", "../escape", "docs/../x", "a//b", "C:/repo/docs", "docs/a:b"} {
		if err := ValidateRepoPath(bad); err == nil {
			t.Errorf("ValidateRepoPath(%q) 应被拒绝", bad)
		}
	}
}

func TestValidateRepoCredential(t *testing.T) {
	const fakeKey = "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaA==\n-----END OPENSSH PRIVATE KEY-----"

	if err := ValidateRepoCredential("", nil); err != nil {
		t.Fatalf("nil 凭据应通过：%v", err)
	}
	valid := []struct {
		url  string
		cred *ProjectRepoCredential
	}{
		{"https://github.com/org/repo.git", &ProjectRepoCredential{Type: "token", Token: "ghp_abc123"}},
		{"http://git.example.com/team/repo", &ProjectRepoCredential{Type: "token", Username: "oauth2", Token: "tok"}},
		{"git@github.com:org/repo.git", &ProjectRepoCredential{Type: "ssh_key", PrivateKey: fakeKey}},
		{"ssh://git@git.example.com/org/repo.git", &ProjectRepoCredential{Type: "ssh_key", PrivateKey: fakeKey}},
	}
	for _, tc := range valid {
		if err := ValidateRepoCredential(tc.url, tc.cred); err != nil {
			t.Errorf("ValidateRepoCredential(%q, %+v) 应通过，实际 err=%v", tc.url, tc.cred, err)
		}
	}

	invalid := []struct {
		name string
		url  string
		cred *ProjectRepoCredential
	}{
		{"缺 type 但有 token", "https://github.com/org/repo.git", &ProjectRepoCredential{Token: "tok"}},
		{"缺仓库地址", "", &ProjectRepoCredential{Type: "token", Token: "tok"}},
		{"token 模式配 ssh 地址", "git@github.com:org/repo.git", &ProjectRepoCredential{Type: "token", Token: "tok"}},
		{"token 为空", "https://github.com/org/repo.git", &ProjectRepoCredential{Type: "token"}},
		{"token 含空白", "https://github.com/org/repo.git", &ProjectRepoCredential{Type: "token", Token: "a b"}},
		{"token 模式带私钥", "https://github.com/org/repo.git", &ProjectRepoCredential{Type: "token", Token: "tok", PrivateKey: fakeKey}},
		{"ssh 模式配 https 地址", "https://github.com/org/repo.git", &ProjectRepoCredential{Type: "ssh_key", PrivateKey: fakeKey}},
		{"ssh 模式配本地路径", "D:/repos/demo", &ProjectRepoCredential{Type: "ssh_key", PrivateKey: fakeKey}},
		{"ssh 私钥为空", "git@github.com:org/repo.git", &ProjectRepoCredential{Type: "ssh_key"}},
		{"ssh 私钥格式不对", "git@github.com:org/repo.git", &ProjectRepoCredential{Type: "ssh_key", PrivateKey: "not-a-key"}},
		{"ssh 私钥带口令", "git@github.com:org/repo.git", &ProjectRepoCredential{Type: "ssh_key", PrivateKey: "-----BEGIN ENCRYPTED PRIVATE KEY-----\nabc\n-----END ENCRYPTED PRIVATE KEY-----"}},
		{"ssh 模式带 token", "git@github.com:org/repo.git", &ProjectRepoCredential{Type: "ssh_key", PrivateKey: fakeKey, Token: "tok"}},
		{"ssh 模式带用户名", "git@github.com:org/repo.git", &ProjectRepoCredential{Type: "ssh_key", PrivateKey: fakeKey, Username: "git"}},
		{"未知类型", "https://github.com/org/repo.git", &ProjectRepoCredential{Type: "basic", Token: "tok"}},
	}
	for _, tc := range invalid {
		if err := ValidateRepoCredential(tc.url, tc.cred); err == nil {
			t.Errorf("%s：应被拒绝", tc.name)
		}
	}
}
