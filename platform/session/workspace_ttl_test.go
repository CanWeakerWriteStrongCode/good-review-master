package session

import (
	"context"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"good-review-master/internal/testutil"
	platformsandbox "good-review-master/platform/sandbox"
	"good-review-master/state"
)

func TestSandboxWorkspaceDirName稳定安全(t *testing.T) {
	a1 := SandboxWorkspaceDirName("qq:ws:bot_01:88888")
	a2 := SandboxWorkspaceDirName("qq:ws:bot_01:88888")
	b := SandboxWorkspaceDirName("qq:ws:bot_01:99999")
	if a1 != a2 {
		t.Fatalf("同一 key 映射应稳定: %q vs %q", a1, a2)
	}
	if a1 == b {
		t.Fatalf("不同群应映射不同目录名")
	}
	evil := SandboxWorkspaceDirName("../../etc/passwd")
	if strings.Contains(evil, "/") || strings.Contains(evil, "..") {
		t.Fatalf("目录名包含非法穿越字符: %q", evil)
	}
	if len(a1) <= 10 {
		t.Fatalf("目录名过短: %q", a1)
	}
}

func Test平台会话WorkspaceKey跨会话复用同一宿主目录(t *testing.T) {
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
		SandboxHostDataRoot: "/home/xcxia/harness-sandboxes",
	})

	s1, _, err := svc.CreateSession(ctx, "default", "good-review", "wsk-s1", CreateSessionOptions{WorkspaceKey: "qq:bot1:888"})
	if err != nil {
		t.Fatalf("CreateSession1: %v", err)
	}
	// 模拟第一个沙箱过期停止后，同群再建新的平台会话。
	_, _ = svc.StopSession(ctx, "default", s1.ID)
	s2, _, err := svc.CreateSession(ctx, "default", "good-review", "wsk-s2", CreateSessionOptions{WorkspaceKey: "qq:bot1:888"})
	if err != nil {
		t.Fatalf("CreateSession2: %v", err)
	}
	// 普通无 WorkspaceKey 会话仍按 session_id 独立隔离。
	s3, _, err := svc.CreateSession(ctx, "default", "good-review", "wsk-s3", CreateSessionOptions{})
	if err != nil {
		t.Fatalf("CreateSession3: %v", err)
	}

	provider.mu.Lock()
	specs := append([]platformsandbox.SandboxSpec(nil), provider.starts...)
	provider.mu.Unlock()
	findByHostSuffix := func(suffix string) platformsandbox.SandboxSpec {
		for _, sp := range specs {
			if path.Base(sp.WorkspaceHostPath) == suffix {
				return sp
			}
		}
		return platformsandbox.SandboxSpec{}
	}
	seg := SandboxWorkspaceDirName("qq:bot1:888")
	p1 := findByHostSuffix(seg)
	p2 := findByHostSuffix(seg)
	if p1.WorkspaceHostPath == "" || p2.WorkspaceHostPath != p1.WorkspaceHostPath {
		t.Fatalf("同窗口不同平台会话应共享宿主目录: %+v vs %+v", p1, p2)
	}
	if p1.WorkspaceDir != "/workspace" {
		t.Fatalf("容器工作目录应为 /workspace: %q", p1.WorkspaceDir)
	}
	// 检查 DSH 会话历史独立卷（不覆盖 profiles 目录）。
	foundDSHVol := false
	for _, v := range p2.ExtraVolumes {
		if v.ContainerPath == "/opt/dsh-home/sessions" {
			foundDSHVol = true
			if v.HostPath != path.Join("/home/xcxia/harness-sandboxes", ".dsh-sessions", seg) {
				t.Fatalf("DSH 会话历史宿主目录不对: %q", v.HostPath)
			}
		}
		if v.ContainerPath == "/opt/dsh-home" {
			t.Fatalf("绝不允许整个覆盖 /opt/dsh-home（会遮蔽 profile）")
		}
	}
	if !foundDSHVol {
		t.Fatalf("应挂载 /opt/dsh-home/sessions 持久卷: %+v", p2.ExtraVolumes)
	}
	p3 := findByHostSuffix(s3.ID)
	if p3.WorkspaceHostPath != path.Join("/home/xcxia/harness-sandboxes", s3.ID) {
		t.Fatalf("无 WorkspaceKey 普通会话应按 session_id 隔离: %q", p3.WorkspaceHostPath)
	}
	// 数据库持久化了 workspace_key。
	gotS2, _, _ := st.GetPlatformSession(ctx, s2.ID)
	if gotS2.WorkspaceKey != seg {
		t.Fatalf("DB workspace_key = %q，期望 %q", gotS2.WorkspaceKey, seg)
	}
}

type renewableFakeProvider struct {
	platformsandbox.SandboxProvider
	mu         sync.Mutex
	spec       platformsandbox.SandboxSpec
	renewCount int
	renewTTL   time.Duration
}

func (p *renewableFakeProvider) Name() string { return "opensandbox" }
func (p *renewableFakeProvider) Start(_ context.Context, spec platformsandbox.SandboxSpec) (*platformsandbox.SandboxHandle, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.spec = spec
	return &platformsandbox.SandboxHandle{ID: "sbx-renew-1", StartedAt: time.Now()}, nil
}
func (p *renewableFakeProvider) Status(_ context.Context, id string) (platformsandbox.SandboxStatus, error) {
	return platformsandbox.SandboxStatus{ID: id, State: "running"}, nil
}
func (p *renewableFakeProvider) Renew(_ context.Context, _ string, ttl time.Duration) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.renewCount++
	p.renewTTL = ttl
	return nil
}

func Test沙箱活动续期节流与expiresAt更新(t *testing.T) {
	ctx := context.Background()
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	provider := &renewableFakeProvider{}
	svc := NewService(Options{
		Store:         st,
		Provider:      provider,
		Bridge:        PullQueueBridge{},
		DefaultImage:  "harness-hub/harness-sandbox:latest",
		DefaultTTL:    10 * time.Minute,
		DefaultTenant: "default",
		DefaultApp:    "default",
	})
	sess, _, err := svc.CreateSession(ctx, "default", "default", "renew-test-s", CreateSessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	inst, ok, err := st.GetActivePlatformSandboxForSession(ctx, sess.ID)
	if err != nil || !ok {
		t.Fatalf("沙箱台账不存在: %v %v", ok, err)
	}
	if inst.ExpiresAt <= time.Now().Unix()+500 {
		t.Fatalf("新建沙箱台账应有 expires_at: %+v", inst)
	}

	// 刚建沙箱剩余 TTL 充足（> ttl/2），触发续期应被节流跳过。
	svc.touchSandboxActivity(sess.ID)
	time.Sleep(200 * time.Millisecond)
	provider.mu.Lock()
	if provider.renewCount != 0 {
		t.Fatalf("剩余 TTL 充足时不应调用 OpenSandbox Renew，实际次数 %d", provider.renewCount)
	}
	provider.mu.Unlock()

	// 把 expires_at 改到剩余不足一半（模拟运行了一段时间），应触发一次续期并把 expires_at 推后。
	_ = st.UpdatePlatformSandboxExpiresAt(ctx, inst.ID, time.Now().Add(2*time.Minute).Unix())
	svc.touchSandboxActivity(sess.ID)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		provider.mu.Lock()
		n := provider.renewCount
		provider.mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	provider.mu.Lock()
	if provider.renewCount != 1 {
		t.Fatalf("剩余不足一半时应恰好续期 1 次，实际 %d", provider.renewCount)
	}
	provider.mu.Unlock()
	updated, _, _ := st.GetActivePlatformSandboxForSession(ctx, sess.ID)
	if updated.ExpiresAt < time.Now().Add(9*time.Minute).Unix() {
		t.Fatalf("续期后台账 expires_at 未推后: %d", updated.ExpiresAt)
	}
}
