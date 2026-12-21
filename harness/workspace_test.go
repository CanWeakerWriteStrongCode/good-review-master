package harness

import (
	"path/filepath"
	"testing"
)

func TestResolveWorkspaceRoot(t *testing.T) {
	workDir := t.TempDir()
	if got, want := ResolveWorkspaceRoot(workDir, ""), filepath.Join(workDir, "data", "superagent-sessions"); got != want {
		t.Fatalf("默认 workspace_root 解析 = %q，want %q", got, want)
	}
	if got, want := ResolveWorkspaceRoot(workDir, "custom/ws"), filepath.Join(workDir, "custom", "ws"); got != want {
		t.Fatalf("相对 workspace_root 解析 = %q，want %q", got, want)
	}
	abs := filepath.Join(workDir, "abs-ws")
	if got := ResolveWorkspaceRoot(workDir, abs); got != abs {
		t.Fatalf("绝对 workspace_root 解析 = %q，want %q", got, abs)
	}
}
