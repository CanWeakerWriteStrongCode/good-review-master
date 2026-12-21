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
		"git://git.example.com/repo.git",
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
