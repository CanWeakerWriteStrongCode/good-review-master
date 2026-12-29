package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	platformsandbox "good-review-master/platform/sandbox"
	platformsession "good-review-master/platform/session"
)

type fakeSandboxProvider struct {
	withPort bool
}

func (f fakeSandboxProvider) Name() string { return "fake-sandbox" }
func (f fakeSandboxProvider) Start(context.Context, platformsandbox.SandboxSpec) (*platformsandbox.SandboxHandle, error) {
	return &platformsandbox.SandboxHandle{ID: "fake-1", StartedAt: time.Now()}, nil
}
func (f fakeSandboxProvider) Stop(context.Context, string) error { return nil }
func (f fakeSandboxProvider) Status(context.Context, string) (platformsandbox.SandboxStatus, error) {
	return platformsandbox.SandboxStatus{ID: "fake-1", State: "running"}, nil
}
func (f fakeSandboxProvider) Exec(context.Context, string, []string) (platformsandbox.ExecResult, error) {
	return platformsandbox.ExecResult{}, nil
}
func (f fakeSandboxProvider) Logs(context.Context, string, int) (string, error) { return "", nil }
func (f fakeSandboxProvider) CopyIn(context.Context, string, string, string) error {
	return nil
}
func (f fakeSandboxProvider) CopyOut(context.Context, string, string, string) error {
	return nil
}

type fakePortProvider struct{ fakeSandboxProvider }

func (f fakePortProvider) PortEndpoint(_ context.Context, id string, port int) (string, error) {
	return fmt.Sprintf("http://127.0.0.1:51872/proxy/%d", port), nil
}

func TestLocalBackend能力与默认行为(t *testing.T) {
	b, err := New(Options{
		Name:          "local",
		WorkspaceRoot: t.TempDir(),
		PluginURL:     "http://127.0.0.1:19300/",
		HarnessToken:  "ht",
	})
	if err != nil {
		t.Fatalf("构造本地 backend 失败：%v", err)
	}
	if b.Name() != "local" {
		t.Fatalf("Name = %q", b.Name())
	}
	caps := b.Capabilities()
	if !caps.Exec || caps.WebUI || caps.MultiSession || caps.PullMode {
		t.Fatalf("本地 backend 能力不符：%+v", caps)
	}
	if b.SerializePull() {
		t.Fatal("本地模式不应开启 SerializePull")
	}
	if _, ok := b.Bridge().(*platformsession.HTTPBridge); !ok {
		t.Fatalf("本地模式 Bridge 应为 HTTPBridge，实际 %T", b.Bridge())
	}
	if env := b.EnvForSession(EnvContext{SessionID: "sess_1"}); len(env) != 0 {
		t.Fatalf("本地模式 EnvForSession 应为空，实际 %v", env)
	}
	if _, err := b.WebEndpoint(context.Background(), "x", 3080); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("本地模式 WebEndpoint 应返回 ErrUnsupported，实际 %v", err)
	}
	if b.WebUI() != nil {
		t.Fatal("本地模式 WebUI 应为 nil")
	}
	h, err := b.Start(context.Background(), platformsandbox.SandboxSpec{SessionKey: "tenant/app/sess"})
	if err != nil || !strings.HasPrefix(h.ID, "local-") {
		t.Fatalf("本地 Start 应分配 local- 前缀实例：%+v err=%v", h, err)
	}
}

func TestSandboxBackend环境变量与能力(t *testing.T) {
	b, err := New(Options{
		Name:               "opensandbox",
		SandboxProvider:    fakePortProvider{},
		PublicBaseURL:      "http://172.21.48.1:17090",
		LLMBaseURL:         "http://172.21.48.1:9070/v1",
		LLMModel:           "qwen3.8-27b",
		LLMAPIKey:          "sk-test",
		LLMContextWindow:   48000,
		LLMReasoningEffort: "medium",
	})
	if err != nil {
		t.Fatalf("构造沙箱 backend 失败：%v", err)
	}
	if b.Name() != "fake-sandbox" {
		t.Fatalf("Name 应透传 Provider：%q", b.Name())
	}
	caps := b.Capabilities()
	if !caps.Exec || !caps.WebUI || !caps.MultiSession || !caps.PullMode {
		t.Fatalf("沙箱 backend 能力不符：%+v", caps)
	}
	if !b.SerializePull() {
		t.Fatal("沙箱模式应开启 SerializePull")
	}
	if pb, ok := b.Bridge().(interface{ PullMode() bool }); !ok || !pb.PullMode() {
		t.Fatalf("沙箱模式 Bridge 应为 PullQueueBridge，实际 %T", b.Bridge())
	}
	env := b.EnvForSession(EnvContext{
		SessionID: "sess_abc",
		IssueToken: func(sid string, ttl time.Duration) string {
			return "pst_" + sid + "_" + ttl.String()
		},
	})
	want := map[string]string{
		"HARNESS_HUB_POLL":                 "1",
		"HARNESS_HUB_SESSION_ID":           "sess_abc",
		"HARNESS_HUB_SESSION_TOKEN":        "pst_sess_abc_72h0m0s",
		"HARNESS_HUB_SESSION_CWD":          "/workspace",
		"HARNESS_HUB_LLM_MODEL":            "qwen3.8-27b",
		"HARNESS_HUB_LLM_API_BASE":         "http://172.21.48.1:9070/v1",
		"HARNESS_HUB_LLM_CONTEXT_WINDOW":   "48000",
		"HARNESS_HUB_LLM_REASONING_EFFORT": "medium",
		"HARNESS_HUB_LLM_API_KEY":          "placeholder-not-a-secret",
		"HARNESS_HUB_URL":                  "http://172.21.48.1:17090",
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("env[%s] = %q, want %q", k, env[k], v)
		}
	}
	if env["HARNESS_HUB_AGENT_PRESET"] != "minimal" {
		t.Errorf("未配置 AgentPreset 时应默认 minimal，实际 %q", env["HARNESS_HUB_AGENT_PRESET"])
	}
	ep, err := b.WebEndpoint(context.Background(), "fake-1", 3080)
	if err != nil || ep != "http://127.0.0.1:51872/proxy/3080" {
		t.Fatalf("WebEndpoint = %q err=%v", ep, err)
	}
	webUI := b.WebUI()
	if webUI == nil || webUI.Port() != 3080 {
		t.Fatalf("沙箱 DSH WebUI 访问器不符：%+v", webUI)
	}
}

func TestSandboxBackend无端口能力(t *testing.T) {
	b := FromSandboxProvider(fakeSandboxProvider{})
	if b == nil {
		t.Fatal("FromSandboxProvider 不应返回 nil")
	}
	if b.Capabilities().WebUI {
		t.Fatal("Provider 未实现 PortEndpointProvider 时 WebUI 应为 false")
	}
	if _, err := b.WebEndpoint(context.Background(), "fake-1", 3080); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("无端口能力应返回 ErrUnsupported，实际 %v", err)
	}
	if b.WebUI() != nil {
		t.Fatal("无端口能力的 Provider 不应返回 WebUI 访问器")
	}
}

func TestBackendRegistry(t *testing.T) {
	if !Known("local") || !Known("opensandbox") {
		t.Fatal("local/opensandbox 应已注册")
	}
	if Known("not-exist") {
		t.Fatal("未注册名称不应返回 true")
	}
	if _, err := New(Options{Name: "not-exist"}); err == nil || !strings.Contains(err.Error(), "unknown harness backend") {
		t.Fatalf("未知 backend 应报错，实际 %v", err)
	}
	if caps, ok := StaticCapabilities("opensandbox"); !ok || !caps.MultiSession || !caps.PullMode || !caps.WebUI || !caps.Exec {
		t.Fatalf("opensandbox 静态能力不符：%+v ok=%v", caps, ok)
	}
	if caps, ok := StaticCapabilities("local"); !ok || !caps.Exec || caps.MultiSession || caps.PullMode || caps.WebUI {
		t.Fatalf("local 静态能力不符：%+v ok=%v", caps, ok)
	}
	names := Names()
	if len(names) < 2 || names[0] != "local" || names[1] != "opensandbox" {
		t.Fatalf("Names 排序结果不符：%v", names)
	}
}

type fakeEnsurer struct {
	called int
	err    error
}

func (f *fakeEnsurer) Ensure(context.Context) error {
	f.called++
	return f.err
}

func TestLocalBackendStart确保本地Harness在线(t *testing.T) {
	ensurer := &fakeEnsurer{}
	b, err := New(Options{
		Name:          "local",
		WorkspaceRoot: t.TempDir(),
		LocalHarness:  func() LocalHarnessEnsurer { return ensurer },
	})
	if err != nil {
		t.Fatalf("构造失败：%v", err)
	}
	if _, err := b.Start(context.Background(), platformsandbox.SandboxSpec{SessionKey: "t/a/s"}); err != nil {
		t.Fatalf("Start 失败：%v", err)
	}
	if ensurer.called != 1 {
		t.Fatalf("Start 应调用 Ensure 一次，实际 %d", ensurer.called)
	}

	failing := &fakeEnsurer{err: errors.New("dsh not ready")}
	b2, _ := New(Options{Name: "local", WorkspaceRoot: t.TempDir(), LocalHarness: func() LocalHarnessEnsurer { return failing }})
	if _, err := b2.Start(context.Background(), platformsandbox.SandboxSpec{SessionKey: "t/a/s2"}); err == nil || !strings.Contains(err.Error(), "本地 harness 未就绪") {
		t.Fatalf("Ensure 失败应中止 Start，实际 %v", err)
	}
}
