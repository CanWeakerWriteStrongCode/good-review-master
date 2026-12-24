package session

import (
	"context"
	"sync"
	"testing"
	"time"

	"good-review-master/internal/testutil"
	platformsandbox "good-review-master/platform/sandbox"
	platformsecret "good-review-master/platform/secret"
	templatesvc "good-review-master/platform/template"
	"good-review-master/state"
)

type mockRemoteProvider struct {
	platformsandbox.SandboxProvider // 嵌入兜底未实现方法
	mu                              sync.Mutex
	starts                          []platformsandbox.SandboxSpec
	stops                           []string
	live                            map[string]bool
}

func newMockRemoteProvider() *mockRemoteProvider { return &mockRemoteProvider{live: map[string]bool{}} }

func (m *mockRemoteProvider) Name() string { return "mock-remote" }
func (m *mockRemoteProvider) Start(_ context.Context, spec platformsandbox.SandboxSpec) (*platformsandbox.SandboxHandle, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.starts = append(m.starts, spec)
	id := "remote-sbx-" + spec.SessionKey
	m.live[id] = true
	return &platformsandbox.SandboxHandle{ID: id, StartedAt: time.Now()}, nil
}
func (m *mockRemoteProvider) Stop(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stops = append(m.stops, id)
	m.live[id] = false
	return nil
}
func (m *mockRemoteProvider) Status(_ context.Context, id string) (platformsandbox.SandboxStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.live[id] {
		return platformsandbox.SandboxStatus{ID: id, State: "running"}, nil
	}
	return platformsandbox.SandboxStatus{ID: id, State: "stopped"}, nil
}

func Test拉取桥接模板渲染短期令牌与孤儿回收(t *testing.T) {
	ctx := context.Background()
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	broker, _ := platformsecret.New("remote-test-key")
	tmplSvc := templatesvc.NewService(st)
	tv, err := tmplSvc.CreateVersion(ctx, "default", templatesvc.Input{
		Name: "remote-go", Image: "registry/harness:dev", TTLSeconds: 900,
		Resources: map[string]string{"cpu": "2", "memory": "4Gi"}, Env: map[string]string{"BASE": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}

	prov := newMockRemoteProvider()
	svc := NewService(Options{
		Store: st, Provider: prov, Bridge: PullQueueBridge{}, Templates: tmplSvc,
		DefaultImage: "alpine:latest", DefaultTTL: 600 * time.Second, Broker: broker,
		EnvForSession: func(id string) map[string]string {
			return map[string]string{"SESSION_TOKEN": "tok-for-" + id, "POLL": "1"}
		},
	})

	sess, _, err := svc.CreateSession(ctx, "default", "good-review", "remote-s1", CreateSessionOptions{TemplateID: tv.ID})
	if err != nil || sess.TemplateID != tv.ID {
		t.Fatalf("CreateSession: %+v err=%v", sess, err)
	}
	if len(prov.starts) != 1 {
		t.Fatalf("Provider.Start 调用次数 = %d", len(prov.starts))
	}
	startedSpec := prov.starts[0]
	if startedSpec.Image != "registry/harness:dev" || startedSpec.Resources.CPU != "2" || startedSpec.TTL != 900*time.Second || startedSpec.Env["BASE"] != "1" {
		t.Fatalf("模板未正确渲染到 SandboxSpec: %+v", startedSpec)
	}
	if startedSpec.Env["SESSION_TOKEN"] != "tok-for-"+sess.ID {
		t.Fatalf("会话环境变量未注入: %+v", startedSpec.Env)
	}

	// 短期内部令牌绑定 session 与有效期。
	tok := svc.IssueInternalToken(sess.ID, time.Minute)
	if !svc.VerifyInternalToken(tok, sess.ID) {
		t.Fatal("本 session 的短期令牌应验证通过")
	}
	if svc.VerifyInternalToken(tok, "sess_other") {
		t.Fatal("短期令牌不能跨 session 使用")
	}
	expired := svc.IssueInternalToken(sess.ID, -time.Minute)
	if svc.VerifyInternalToken(expired, sess.ID) {
		t.Fatal("过期令牌应拒绝")
	}

	// 拉取模式：创建两个 Run 后仍保持 queued，领取时原子置 running。
	r1, _, _ := svc.CreateRun(ctx, "default", sess.ID, map[string]any{"message": "first"}, "")
	r2, _, _ := svc.CreateRun(ctx, "default", sess.ID, map[string]any{"message": "second"}, "")
	time.Sleep(100 * time.Millisecond)
	gotR1, _ := svc.GetRun(ctx, "default", r1.ID)
	if gotR1.Status != state.PlatformRunQueued {
		t.Fatalf("拉取模式下 pump 不应自动把 Run 置 running，实际 %s", gotR1.Status)
	}

	// 并发领取 2 个排队 Run：总共只能有 2 次领取成功，且同一 Run 不会被重复领取。
	claimedIDs := map[string]int{}
	var cm sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if c, ok, err := svc.ClaimNextRun(ctx, sess.ID); err == nil && ok {
				cm.Lock()
				claimedIDs[c.RunID]++
				cm.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(claimedIDs) != 2 || claimedIDs[r1.ID] != 1 || claimedIDs[r2.ID] != 1 {
		t.Fatalf("并发领取结果应 r1/r2 各恰好被领取 1 次: %+v", claimedIDs)
	}

	// 两个 Run 都已领取且未结束，再领取应为 false。
	if _, ok, err := svc.ClaimNextRun(ctx, sess.ID); err != nil || ok {
		t.Fatalf("运行中无新排队任务时不应再领取: ok=%v err=%v", ok, err)
	}
	_ = svc.HandleBridgeEvent(ctx, BridgeEvent{SessionID: sess.ID, RunID: r1.ID, Type: "run.completed", Text: "ok1"})
	_ = r2

	// 停止会话回收沙箱。
	if _, err := svc.StopSession(ctx, "default", sess.ID); err != nil {
		t.Fatal(err)
	}
	inst, ok, err := st.GetActivePlatformSandboxForSession(ctx, sess.ID)
	if err != nil || ok {
		t.Fatalf("停止会话后不应有 active 沙箱记录: %+v ok=%v", inst, ok)
	}

	// 孤儿回收：人为插入一条 DB running、但 provider 不存在的实例记录。
	_ = st.CreatePlatformSandboxInstance(ctx, state.PlatformSandboxInstance{
		ID: "ghost-sbx", SessionID: sess.ID, Provider: "mock-remote", ProviderRef: "ghost-sbx", Status: "running",
	})
	svc.RecoverOrphanSandboxes(ctx)
	// RecoverOrphanSandboxes 将 DB 标记 stopped；确认不再 active。
	if _, ok, _ := st.GetActivePlatformSandboxForSession(ctx, sess.ID); ok {
		t.Fatal("不存在的孤儿沙箱应在台账标记为停止")
	}
}
