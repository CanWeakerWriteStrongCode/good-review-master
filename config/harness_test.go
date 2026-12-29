package config

import (
	"runtime"
	"strings"
	"testing"
)

func TestAppHarness默认值(t *testing.T) {
	cfg, err := loadWith(t, baseConfig, "")
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	h := cfg.AppHarness
	if h.Mode != AppHarnessModeLocalDSH {
		t.Fatalf("默认 mode 应为 local_dsh，实际 %q", h.Mode)
	}
	if !h.AutoStart {
		t.Fatalf("默认 auto_start 应为 true：%+v", h)
	}
	if h.ChannelTaskTemplateID != "" {
		t.Fatalf("默认模板应为空：%+v", h)
	}
	if h.ChannelTaskImage != "harness-hub/harness-sandbox:latest" || h.SandboxTTLSeconds != 1800 {
		t.Fatalf("默认沙箱镜像/TTL 不对：%+v", h)
	}
	if h.Profile != "web" || h.AgentPreset != "minimal" || h.MCPListenAddr != "127.0.0.1:19100" || h.PluginURL != "http://127.0.0.1:19300" {
		t.Fatalf("app_harness 默认地址/preset 不对：%+v", h)
	}
	wantSandbox := "workspace-write"
	if runtime.GOOS == "windows" {
		wantSandbox = "danger-full-access"
	}
	if h.SandboxMode != wantSandbox {
		t.Fatalf("当前平台（%s）默认 sandbox_mode 应为 %s，实际 %q", runtime.GOOS, wantSandbox, h.SandboxMode)
	}
	if h.WorkspaceRoot != "data/superagent-sessions" {
		t.Fatalf("默认 workspace_root 应为 data/superagent-sessions，实际 %q", h.WorkspaceRoot)
	}
}

func TestAppHarness显式配置(t *testing.T) {
	cfg, err := loadWith(t, baseConfig+`
app_harness:
  mode: "platform_sandbox"
  channel_task_template_id: "tpl_1"
  channel_task_image: "myimg:v1"
  sandbox_ttl_seconds: 600
  auto_start: false
  profile: "dev"
  agent_preset: "standard"
  mcp_listen_addr: "127.0.0.1:19200"
  plugin_url: "http://127.0.0.1:19400/"
  sandbox_mode: "workspace-write"
  workspace_root: "D:/workspaces/superagent"
platform:
  runtime: "opensandbox"
  public_base_url: "http://172.17.0.1:17090"
`, "")
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	h := cfg.AppHarness
	if h.Mode != AppHarnessModePlatformSandbox || h.AutoStart || h.ChannelTaskTemplateID != "tpl_1" {
		t.Fatalf("显式 mode/auto_start 未生效：%+v", h)
	}
	if h.ChannelTaskImage != "myimg:v1" || h.SandboxTTLSeconds != 600 {
		t.Fatalf("显式镜像/TTL 未生效：%+v", h)
	}
	if h.Profile != "dev" || h.AgentPreset != "standard" || h.MCPListenAddr != "127.0.0.1:19200" || h.PluginURL != "http://127.0.0.1:19400" || h.SandboxMode != "workspace-write" || h.WorkspaceRoot != "D:/workspaces/superagent" {
		t.Fatalf("显式 harness 配置未生效：%+v", h)
	}
}

// TestAppHarness与Platform配置解耦 验证平台段与应用层段互不读取对方字段，共享项两边各写各的。
func TestAppHarness与Platform配置解耦(t *testing.T) {
	cfg, err := loadWith(t, baseConfig+`
platform:
  default_tenant: "plat_tenant"
  public_base_url: "http://172.17.0.1:17090"
  default_app: "plat_app"
  sandbox_ttl_seconds: 3600
  workspace_root: "/plat/root"
  plugin_url: "http://127.0.0.1:29999"
  sandbox_image: "platimg:latest"
app_harness:
  mode: "platform_sandbox"
  sandbox_ttl_seconds: 900
  workspace_root: "/app/root"
  plugin_url: "http://127.0.0.1:19999"
  channel_task_image: "appimg:latest"
`, "")
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	if cfg.Platform.DefaultTenant != "plat_tenant" || cfg.Platform.DefaultApp != "plat_app" {
		t.Fatalf("平台 default_tenant/default_app 不应被 app_harness 影响：%+v", cfg.Platform)
	}
	if cfg.Platform.SandboxTTLSeconds != 3600 || cfg.AppHarness.SandboxTTLSeconds != 900 {
		t.Fatalf("sandbox_ttl_seconds 不应跨段互相覆盖：%+v / %+v", cfg.Platform, cfg.AppHarness)
	}
	if cfg.Platform.WorkspaceRoot != "/plat/root" || cfg.AppHarness.WorkspaceRoot != "/app/root" {
		t.Fatalf("workspace_root 不应跨段互相覆盖：%+v / %+v", cfg.Platform, cfg.AppHarness)
	}
	if cfg.Platform.PluginURL != "http://127.0.0.1:29999" || cfg.AppHarness.PluginURL != "http://127.0.0.1:19999" {
		t.Fatalf("plugin_url 不应跨段互相覆盖：%+v / %+v", cfg.Platform, cfg.AppHarness)
	}
}

func TestAppHarnessMode跨域校验(t *testing.T) {
	// platform_sandbox 模式要求 platform.public_base_url 非空
	if _, err := loadWith(t, baseConfig+`
app_harness:
  mode: "platform_sandbox"
platform:
  runtime: "opensandbox"
  public_base_url: ""
`, ""); err == nil || !strings.Contains(err.Error(), "platform.public_base_url") {
		t.Fatalf("platform_sandbox 且 public_base_url 为空应报错，实际 err=%v", err)
	}
	// local_dsh 模式不要求 public_base_url
	if _, err := loadWith(t, baseConfig+`
app_harness:
  mode: "local_dsh"
`, ""); err != nil {
		t.Fatalf("local_dsh 无 public_base_url 也应合法，实际 err=%v", err)
	}
}

func TestAppHarness校验错误(t *testing.T) {
	cases := map[string]struct {
		yaml string
		want string
	}{
		"非法 mode":         {"app_harness:\n  mode: \"remote\"\n", "app_harness.mode"},
		"profile 路径分隔符":   {"app_harness:\n  profile: \"../evil\"\n", "app_harness.profile"},
		"非法 sandbox_mode": {"app_harness:\n  sandbox_mode: \"unsafe\"\n", "app_harness.sandbox_mode"},
		"windows 非法":      {"app_harness:\n  sandbox_mode:\n    windows: \"unsafe\"\n    linux: \"workspace-write\"\n", "app_harness.sandbox_mode.windows"},
		"linux 非法":        {"app_harness:\n  sandbox_mode:\n    windows: \"danger-full-access\"\n    linux: \"unsafe\"\n", "app_harness.sandbox_mode.linux"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := loadWith(t, baseConfig+"\n"+tc.yaml, "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("期望错误包含 %q，实际 err=%v", tc.want, err)
			}
		})
	}
}

func TestHarnessSandboxMode平台解析(t *testing.T) {
	modes := harnessSandboxModeSection{Windows: "danger-full-access", Linux: "workspace-write"}
	if got := modes.forGOOS("windows"); got != "danger-full-access" {
		t.Fatalf("windows 应取 windows 配置，实际 %q", got)
	}
	if got := modes.forGOOS("linux"); got != "workspace-write" {
		t.Fatalf("linux 应取 linux 配置，实际 %q", got)
	}
	if got := modes.forGOOS("darwin"); got != "workspace-write" {
		t.Fatalf("非 Windows 平台应取 linux 配置，实际 %q", got)
	}
}
