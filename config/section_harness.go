package config

import (
	"fmt"
	"runtime"
	"strings"

	"gopkg.in/yaml.v3"
)

// harnessSandboxModeSection 是应用层本机 DSH 会话沙箱模式配置（app_harness.sandbox_mode）。
// DSH 的 workspace-write 沙箱在 Windows 上要给工作区目录写 ACL（SACL 完整性标签），
// 需要 SeSecurityPrivilege——未提权的主程序拉起 DSH 时必然 ACCESS_DENIED，pwsh 工具全部不可用，
// 因此 Windows 默认 danger-full-access；Linux 默认 workspace-write。
type harnessSandboxModeSection struct {
	Windows string `yaml:"windows"`
	Linux   string `yaml:"linux"`
}

// UnmarshalYAML 既接受映射写法（windows/linux），也兼容单值写法（同时作用于两个平台）。
func (m *harnessSandboxModeSection) UnmarshalYAML(node *yaml.Node) error {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.ScalarNode {
		var value string
		if err := node.Decode(&value); err != nil {
			return err
		}
		value = strings.TrimSpace(value)
		m.Windows = value
		m.Linux = value
		return nil
	}
	type plain harnessSandboxModeSection
	var parsed plain
	if err := node.Decode(&parsed); err != nil {
		return err
	}
	*m = harnessSandboxModeSection(parsed)
	return nil
}

// forGOOS 返回指定平台生效的沙箱模式；非 Windows（Linux/macOS 等）统一取 linux 配置。
func (m harnessSandboxModeSection) forGOOS(goos string) string {
	if goos == "windows" {
		return m.Windows
	}
	return m.Linux
}

const (
	defaultAppHarnessTenant           = "default"
	defaultAppHarnessApp              = "default"
	defaultAppHarnessChannelImage     = "harness-hub/harness-sandbox:latest"
	defaultAppHarnessTTLSeconds       = 1800
	defaultAppHarnessProfile          = "web"
	defaultAppHarnessAgentPreset      = "minimal"
	defaultAppHarnessMCPListenAddr    = "127.0.0.1:19100"
	defaultAppHarnessPluginURL        = "http://127.0.0.1:19300"
	defaultAppHarnessSandboxModeWin   = "danger-full-access"
	defaultAppHarnessSandboxModeLinux = "workspace-write"
	defaultAppHarnessWorkspaceRoot    = "data/superagent-sessions"
)

// appHarnessSection 应用层（good-review）对接 Harness / Harness Hub 的配置段（config.yaml 的 app_harness）。
//
// 与平台层 platform 段解耦：应用层把通讯平台任务桥接到平台远程沙箱时的租户/App、沙箱 TTL、
// 以及本机插件入口/工作目录根都写在本段；两边共用的配置两边各写一份，不做跨段读取。
type appHarnessSection struct {
	Enabled               bool                      `yaml:"enabled"`
	DefaultTenant         string                    `yaml:"default_tenant"`
	DefaultApp            string                    `yaml:"default_app"`
	ChannelTaskEnabled    bool                      `yaml:"channel_task_enabled"`
	ChannelTaskTemplateID string                    `yaml:"channel_task_template_id"`
	ChannelTaskImage      string                    `yaml:"channel_task_image"`
	SandboxTTLSeconds     int                       `yaml:"sandbox_ttl_seconds"`
	AgentPreset           string                    `yaml:"agent_preset"`
	MCPListenAddr         string                    `yaml:"mcp_listen_addr"`
	WorkspaceRoot         string                    `yaml:"workspace_root"`
	PluginURL             string                    `yaml:"plugin_url"`
	AutoStart             *bool                     `yaml:"auto_start"`
	Profile               string                    `yaml:"profile"`
	SandboxMode           harnessSandboxModeSection `yaml:"sandbox_mode"`
}

func (s *appHarnessSection) Name() string { return "app_harness" }

func (s *appHarnessSection) Unmarshal(document *yaml.Node) error {
	return decodeSection(document, s.Name(), s)
}

func (s *appHarnessSection) SetDefaults() {
	s.DefaultTenant = strings.TrimSpace(s.DefaultTenant)
	if s.DefaultTenant == "" {
		s.DefaultTenant = defaultAppHarnessTenant
	}
	s.DefaultApp = strings.TrimSpace(s.DefaultApp)
	if s.DefaultApp == "" {
		s.DefaultApp = defaultAppHarnessApp
	}
	s.ChannelTaskTemplateID = strings.TrimSpace(s.ChannelTaskTemplateID)
	s.ChannelTaskImage = strings.TrimSpace(s.ChannelTaskImage)
	if s.ChannelTaskImage == "" {
		s.ChannelTaskImage = defaultAppHarnessChannelImage
	}
	if s.SandboxTTLSeconds <= 0 {
		s.SandboxTTLSeconds = defaultAppHarnessTTLSeconds
	}
	s.AgentPreset = strings.TrimSpace(s.AgentPreset)
	if s.AgentPreset == "" {
		s.AgentPreset = defaultAppHarnessAgentPreset
	}
	s.MCPListenAddr = strings.TrimSpace(s.MCPListenAddr)
	if s.MCPListenAddr == "" {
		s.MCPListenAddr = defaultAppHarnessMCPListenAddr
	}
	s.WorkspaceRoot = strings.TrimSpace(s.WorkspaceRoot)
	if s.WorkspaceRoot == "" {
		s.WorkspaceRoot = defaultAppHarnessWorkspaceRoot
	}
	s.PluginURL = strings.TrimRight(strings.TrimSpace(s.PluginURL), "/")
	if s.PluginURL == "" {
		s.PluginURL = defaultAppHarnessPluginURL
	}
	if s.AutoStart == nil {
		v := true
		s.AutoStart = &v
	}
	s.Profile = strings.TrimSpace(s.Profile)
	if s.Profile == "" {
		s.Profile = defaultAppHarnessProfile
	}
	s.SandboxMode.Windows = strings.TrimSpace(s.SandboxMode.Windows)
	if s.SandboxMode.Windows == "" {
		s.SandboxMode.Windows = defaultAppHarnessSandboxModeWin
	}
	s.SandboxMode.Linux = strings.TrimSpace(s.SandboxMode.Linux)
	if s.SandboxMode.Linux == "" {
		s.SandboxMode.Linux = defaultAppHarnessSandboxModeLinux
	}
}

func (s *appHarnessSection) Validate() error {
	if !validPlatformIdentifier(s.DefaultTenant) {
		return fmt.Errorf("app_harness.default_tenant 只能包含字母、数字、下划线和连字符，长度 1-64（当前 %q）", s.DefaultTenant)
	}
	if !validPlatformIdentifier(s.DefaultApp) {
		return fmt.Errorf("app_harness.default_app 只能包含字母、数字、下划线和连字符，长度 1-64（当前 %q）", s.DefaultApp)
	}
	if s.MCPListenAddr != "" && !strings.Contains(s.MCPListenAddr, ":") {
		return fmt.Errorf("app_harness.mcp_listen_addr 必须是 host:port（当前 %q）", s.MCPListenAddr)
	}
	if strings.ContainsAny(s.Profile, `/\`) {
		return fmt.Errorf("app_harness.profile 不能包含路径分隔符（当前 %q）", s.Profile)
	}
	if !harnessSandboxModes[s.SandboxMode.Windows] {
		return fmt.Errorf("app_harness.sandbox_mode.windows 只能是 read-only/workspace-write/danger-full-access（当前 %q）", s.SandboxMode.Windows)
	}
	if !harnessSandboxModes[s.SandboxMode.Linux] {
		return fmt.Errorf("app_harness.sandbox_mode.linux 只能是 read-only/workspace-write/danger-full-access（当前 %q）", s.SandboxMode.Linux)
	}
	if strings.ContainsAny(s.WorkspaceRoot, "\x00\r\n") {
		return fmt.Errorf("app_harness.workspace_root 不能包含控制字符")
	}
	if strings.ContainsAny(s.PluginURL, " \t\r\n") || s.PluginURL == "" {
		return fmt.Errorf("app_harness.plugin_url 不能为空或包含空白字符")
	}
	return nil
}

// harnessSandboxModes 是 DSH 支持的会话沙箱模式（DSH_PERMISSION_MODE）。
var harnessSandboxModes = map[string]bool{
	"read-only":          true,
	"workspace-write":    true,
	"danger-full-access": true,
}

func (s *appHarnessSection) convert() AppHarnessConf {
	autoStart := true
	if s.AutoStart != nil {
		autoStart = *s.AutoStart
	}
	return AppHarnessConf{
		Enabled:               s.Enabled,
		DefaultTenant:         s.DefaultTenant,
		DefaultApp:            s.DefaultApp,
		ChannelTaskEnabled:    s.ChannelTaskEnabled,
		ChannelTaskTemplateID: s.ChannelTaskTemplateID,
		ChannelTaskImage:      s.ChannelTaskImage,
		SandboxTTLSeconds:     s.SandboxTTLSeconds,
		AgentPreset:           s.AgentPreset,
		MCPListenAddr:         s.MCPListenAddr,
		WorkspaceRoot:         s.WorkspaceRoot,
		PluginURL:             s.PluginURL,
		AutoStart:             autoStart,
		Profile:               s.Profile,
		SandboxMode:           s.SandboxMode.forGOOS(runtime.GOOS),
	}
}
