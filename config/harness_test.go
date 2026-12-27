package config

import (
	"runtime"
	"strings"
	"testing"
)

func TestHarness默认值(t *testing.T) {
	cfg, err := loadWith(t, baseConfig+`
harness:
  enabled: true
`, "")
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	h := cfg.Harness
	if !h.Enabled || !h.AutoStart {
		t.Fatalf("enabled 与默认 auto_start 应为 true：%+v", h)
	}
	if h.Profile != "web" {
		t.Fatalf("默认 profile 应为 web，实际 %q", h.Profile)
	}
	if h.AgentPreset != "minimal" {
		t.Fatalf("默认 agent_preset 应为 minimal，实际 %q", h.AgentPreset)
	}
	if h.MCPListenAddr != "127.0.0.1:19100" {
		t.Fatalf("默认 mcp_listen_addr 不对：%q", h.MCPListenAddr)
	}
	if h.PluginURL != "http://127.0.0.1:19300" {
		t.Fatalf("默认 plugin_url 不对：%q", h.PluginURL)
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

func TestHarness显式配置(t *testing.T) {
	cfg, err := loadWith(t, baseConfig+`
harness:
  enabled: true
  auto_start: false
  profile: "dev"
  agent_preset: "standard"
  mcp_listen_addr: "127.0.0.1:19200"
  plugin_url: "http://127.0.0.1:19400/"
  sandbox_mode: "workspace-write"
  workspace_root: "D:/workspaces/superagent"
`, "")
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	h := cfg.Harness
	if !h.Enabled || h.AutoStart {
		t.Fatalf("显式 auto_start=false 应生效：%+v", h)
	}
	if h.Profile != "dev" || h.AgentPreset != "standard" || h.MCPListenAddr != "127.0.0.1:19200" || h.PluginURL != "http://127.0.0.1:19400" || h.SandboxMode != "workspace-write" || h.WorkspaceRoot != "D:/workspaces/superagent" {
		t.Fatalf("显式 harness 配置未生效：%+v", h)
	}
}

func TestHarnessProfile校验(t *testing.T) {
	_, err := loadWith(t, baseConfig+`
harness:
  enabled: true
  profile: "../evil"
`, "")
	if err == nil || !strings.Contains(err.Error(), "harness.profile") {
		t.Fatalf("带路径分隔符的 profile 应被拒绝，实际 err=%v", err)
	}
}

func TestHarnessSandboxMode按平台配置(t *testing.T) {
	cfg, err := loadWith(t, baseConfig+`
harness:
  enabled: true
  sandbox_mode:
    windows: "read-only"
    linux: "workspace-write"
`, "")
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	want := "workspace-write"
	if runtime.GOOS == "windows" {
		want = "read-only"
	}
	if cfg.Harness.SandboxMode != want {
		t.Fatalf("当前平台（%s）生效 sandbox_mode 应为 %s，实际 %q", runtime.GOOS, want, cfg.Harness.SandboxMode)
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

func TestHarnessSandboxMode校验(t *testing.T) {
	cases := map[string]string{
		"旧单值非法": `
harness:
  enabled: true
  sandbox_mode: "unsafe"
`,
		"windows 非法": `
harness:
  enabled: true
  sandbox_mode:
    windows: "unsafe"
    linux: "workspace-write"
`,
		"linux 非法": `
harness:
  enabled: true
  sandbox_mode:
    windows: "danger-full-access"
    linux: "unsafe"
`,
	}
	for name, section := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := loadWith(t, baseConfig+section, "")
			if err == nil || !strings.Contains(err.Error(), "harness.sandbox_mode") {
				t.Fatalf("非法 sandbox_mode 应被拒绝，实际 err=%v", err)
			}
		})
	}
}

func TestHarnessPlatform下默认值(t *testing.T) {
	cfg, err := loadWith(t, baseConfig+`
platform:
  enabled: true
  harness:
    enabled: true
`, "")
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	h := cfg.Harness
	if !h.Enabled || !h.AutoStart {
		t.Fatalf("platform.harness.enabled 与默认 local.auto_start 应为 true：%+v", h)
	}
	if h.Profile != "web" || h.AgentPreset != "minimal" || h.MCPListenAddr != "127.0.0.1:19100" || h.PluginURL != "http://127.0.0.1:19300" || h.WorkspaceRoot != "data/superagent-sessions" {
		t.Fatalf("platform.harness 默认值不对：%+v", h)
	}
	wantSandbox := "workspace-write"
	if runtime.GOOS == "windows" {
		wantSandbox = "danger-full-access"
	}
	if h.SandboxMode != wantSandbox {
		t.Fatalf("当前平台（%s）默认 sandbox_mode 应为 %s，实际 %q", runtime.GOOS, wantSandbox, h.SandboxMode)
	}
}

func TestHarnessPlatform下显式配置(t *testing.T) {
	cfg, err := loadWith(t, baseConfig+`
platform:
  enabled: true
  harness:
    enabled: true
    agent_preset: "standard"
    mcp_listen_addr: "127.0.0.1:19200"
    workspace_root: "D:/workspaces/superagent"
    local:
      auto_start: false
      profile: "dev"
      plugin_url: "http://127.0.0.1:19400/"
      sandbox_mode:
        windows: "read-only"
        linux: "workspace-write"
`, "")
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	h := cfg.Harness
	if !h.Enabled || h.AutoStart {
		t.Fatalf("显式 local.auto_start=false 应生效：%+v", h)
	}
	if h.Profile != "dev" || h.AgentPreset != "standard" || h.MCPListenAddr != "127.0.0.1:19200" || h.PluginURL != "http://127.0.0.1:19400" || h.WorkspaceRoot != "D:/workspaces/superagent" {
		t.Fatalf("platform.harness 显式配置未生效：%+v", h)
	}
	wantSandbox := "workspace-write"
	if runtime.GOOS == "windows" {
		wantSandbox = "read-only"
	}
	if h.SandboxMode != wantSandbox {
		t.Fatalf("当前平台（%s）生效 sandbox_mode 应为 %s，实际 %q", runtime.GOOS, wantSandbox, h.SandboxMode)
	}
}

func TestHarnessPlatform优先于顶层(t *testing.T) {
	cfg, err := loadWith(t, baseConfig+`
harness:
  enabled: true
  agent_preset: "legacy"
platform:
  enabled: true
  harness:
    enabled: true
    agent_preset: "standard"
`, "")
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	if cfg.Harness.AgentPreset != "standard" {
		t.Fatalf("同时存在时应优先 platform.harness，实际 %q", cfg.Harness.AgentPreset)
	}
}

func TestHarnessPlatform下校验错误路径(t *testing.T) {
	_, err := loadWith(t, baseConfig+`
platform:
  enabled: true
  harness:
    enabled: true
    local:
      profile: "../evil"
`, "")
	if err == nil || !strings.Contains(err.Error(), "platform.harness.local.profile") {
		t.Fatalf("非法 profile 应报 platform.harness.local.profile，实际 err=%v", err)
	}
	_, err = loadWith(t, baseConfig+`
platform:
  enabled: true
  harness:
    enabled: true
    local:
      sandbox_mode:
        windows: "unsafe"
        linux: "workspace-write"
`, "")
	if err == nil || !strings.Contains(err.Error(), "platform.harness.local.sandbox_mode") {
		t.Fatalf("非法 sandbox_mode 应报 platform.harness.local.sandbox_mode，实际 err=%v", err)
	}
}
