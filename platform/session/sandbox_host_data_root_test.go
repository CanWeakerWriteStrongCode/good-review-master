package session

import (
	"context"
	"path"
	"testing"

	"good-review-master/internal/testutil"
	platformsandbox "good-review-master/platform/sandbox"
	"good-review-master/state"
)

func Test平台会话按配置在外部根目录下建会话子目录(t *testing.T) {
	ctx := context.Background()
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	provider := newMockRemoteProvider()
	svc := NewService(Options{
		Store:               st,
		Provider:            provider,
		Bridge:              PullQueueBridge{},
		DefaultImage:        "harness-hub/harness-sandbox:latest",
		DefaultTenant:       "default",
		DefaultApp:          "good-review",
		SandboxHostDataRoot: "/home/xcxia/harness-sandboxes/",
	})

	s1, _, err := svc.CreateSession(ctx, "default", "good-review", "host-root-test-1", CreateSessionOptions{})
	if err != nil {
		t.Fatalf("CreateSession1: %v", err)
	}
	s2, _, err := svc.CreateSession(ctx, "default", "good-review", "host-root-test-2", CreateSessionOptions{})
	if err != nil {
		t.Fatalf("CreateSession2: %v", err)
	}

	provider.mu.Lock()
	defer provider.mu.Unlock()
	if len(provider.starts) < 2 {
		t.Fatalf("启动次数不足: %d", len(provider.starts))
	}
	spec1 := findStartedSpec(provider.starts, s1.ID, s1.SessionKey)
	spec2 := findStartedSpec(provider.starts, s2.ID, s2.SessionKey)
	want1 := path.Join("/home/xcxia/harness-sandboxes", s1.ID)
	want2 := path.Join("/home/xcxia/harness-sandboxes", s2.ID)
	if spec1.WorkspaceHostPath != want1 || spec2.WorkspaceHostPath != want2 || spec1.WorkspaceHostPath == spec2.WorkspaceHostPath {
		t.Fatalf("会话子目录分配错误: %q vs %q，期望 %q 与 %q", spec1.WorkspaceHostPath, spec2.WorkspaceHostPath, want1, want2)
	}
	if spec1.WorkspaceDir != "/workspace" || s1.WorkspaceDir != "/workspace" {
		t.Fatalf("WorkspaceDir 应默认对齐 /workspace: spec=%q row=%q", spec1.WorkspaceDir, s1.WorkspaceDir)
	}
}

// findStartedSpec 通过 SessionKey 后缀定位对应会话的启动参数（SessionKey 包含调用方传入键）。
func findStartedSpec(starts []platformsandbox.SandboxSpec, sessionID, sessionKey string) platformsandbox.SandboxSpec {
	for _, sp := range starts {
		if sp.WorkspaceHostPath != "" && path.Base(sp.WorkspaceHostPath) == sessionID {
			return sp
		}
	}
	for _, sp := range starts {
		if sp.SessionKey == sessionKey {
			return sp
		}
	}
	return platformsandbox.SandboxSpec{}
}

// 避免未使用 import 告警（state 仅用于类型声明）。
var _ = state.PlatformSession{}
