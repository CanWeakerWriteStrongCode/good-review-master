package config

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// platformSection 云 Harness 平台 API 配置（config.yaml 的 platform 段）。
//
// 默认 enabled=false：不挂载 /v1 路由，现有 good-review 行为完全不变。
type platformSection struct {
	Enabled           bool   `yaml:"enabled"`
	BasePath          string `yaml:"base_path"`
	DefaultTenant     string `yaml:"default_tenant"`
	DefaultApp        string `yaml:"default_app"`
	PublicBaseURL     string `yaml:"public_base_url"`
	Runtime           string `yaml:"runtime"` // local（默认）| opensandbox
	OpenSandboxDomain string `yaml:"opensandbox_domain"`
	OpenSandboxAPIKey string `yaml:"opensandbox_api_key"` // 可空，空则读环境变量 OPEN_SANDBOX_API_KEY
	SandboxImage      string `yaml:"sandbox_image"`       // 未指定模板时的默认沙箱镜像
	SandboxTTLSeconds int    `yaml:"sandbox_ttl_seconds"` // 沙箱默认 TTL（秒）
	// PreviousSecretKeys 历史凭据加密口令（轮换 credential_encryption_key 后保留旧口令用于解密旧密文，轮换完成后清空）。
	PreviousSecretKeys    []string `yaml:"previous_secret_keys"`
	ChannelTaskEnabled    bool     `yaml:"channel_task_enabled"`
	ChannelTaskTemplateID string   `yaml:"channel_task_template_id"`
	ChannelTaskImage      string   `yaml:"channel_task_image"`
}

const (
	defaultPlatformBasePath         = "/v1"
	defaultPlatformTenant           = "default"
	defaultPlatformApp              = "good-review"
	defaultPlatformSandboxImage     = "alpine:latest"
	defaultPlatformTTLSeconds       = 1800
	defaultPlatformChannelTaskImage = "good-review/harness-sandbox:latest"
)

// platformReservedPrefixes 平台 API base_path 不能占用的顶层前缀。
var platformReservedPrefixes = []string{"/api", "/internal", "/gitproxy", "/healthz", "/readyz"}

func (s *platformSection) Name() string { return "platform" }

func (s *platformSection) Unmarshal(document *yaml.Node) error {
	return decodeSection(document, s.Name(), s)
}

func (s *platformSection) SetDefaults() {
	s.BasePath = strings.TrimSpace(s.BasePath)
	if s.BasePath == "" {
		s.BasePath = defaultPlatformBasePath
	}
	s.BasePath = strings.TrimRight(s.BasePath, "/")
	s.DefaultTenant = strings.TrimSpace(s.DefaultTenant)
	if s.DefaultTenant == "" {
		s.DefaultTenant = defaultPlatformTenant
	}
	s.DefaultApp = strings.TrimSpace(s.DefaultApp)
	if s.DefaultApp == "" {
		s.DefaultApp = defaultPlatformApp
	}
	s.PublicBaseURL = strings.TrimRight(strings.TrimSpace(s.PublicBaseURL), "/")
	s.Runtime = strings.ToLower(strings.TrimSpace(s.Runtime))
	if s.Runtime == "" {
		s.Runtime = "local"
	}
	s.OpenSandboxDomain = strings.TrimSpace(s.OpenSandboxDomain)
	if s.OpenSandboxDomain == "" {
		s.OpenSandboxDomain = "localhost:8080"
	}
	s.OpenSandboxAPIKey = strings.TrimSpace(s.OpenSandboxAPIKey)
	s.SandboxImage = strings.TrimSpace(s.SandboxImage)
	if s.SandboxImage == "" {
		s.SandboxImage = defaultPlatformSandboxImage
	}
	if s.SandboxTTLSeconds <= 0 {
		s.SandboxTTLSeconds = defaultPlatformTTLSeconds
	}
	s.ChannelTaskTemplateID = strings.TrimSpace(s.ChannelTaskTemplateID)
	s.ChannelTaskImage = strings.TrimSpace(s.ChannelTaskImage)
	if s.ChannelTaskImage == "" {
		s.ChannelTaskImage = defaultPlatformChannelTaskImage
	}
}

func (s *platformSection) Validate() error {
	if !strings.HasPrefix(s.BasePath, "/") || s.BasePath == "/" || strings.Contains(s.BasePath, "//") {
		return fmt.Errorf("platform.base_path 必须是以 / 开头的非根路径（当前 %q），例如 /v1", s.BasePath)
	}
	for _, prefix := range platformReservedPrefixes {
		if s.BasePath == prefix || strings.HasPrefix(s.BasePath, prefix+"/") {
			return fmt.Errorf("platform.base_path 不能与现有前缀 %s 冲突（当前 %q）", prefix, s.BasePath)
		}
	}
	if !validPlatformIdentifier(s.DefaultTenant) {
		return fmt.Errorf("platform.default_tenant 只能包含字母、数字、下划线和连字符，长度 1-64（当前 %q）", s.DefaultTenant)
	}
	if !validPlatformIdentifier(s.DefaultApp) {
		return fmt.Errorf("platform.default_app 只能包含字母、数字、下划线和连字符，长度 1-64（当前 %q）", s.DefaultApp)
	}
	if !validPlatformIdentifier(s.Runtime) {
		return fmt.Errorf("platform.runtime 只能包含字母、数字、下划线和连字符，长度 1-64（当前 %q）", s.Runtime)
	}
	if strings.ContainsAny(s.OpenSandboxDomain, " \t\r\n") || s.OpenSandboxDomain == "" {
		return fmt.Errorf("platform.opensandbox_domain 应为 host 或 host:port（当前 %q）", s.OpenSandboxDomain)
	}
	if s.PublicBaseURL != "" {
		if err := validateEndpoint("platform.public_base_url", s.PublicBaseURL); err != nil {
			return err
		}
	}
	if s.ChannelTaskEnabled {
		if !s.Enabled {
			return fmt.Errorf("platform.channel_task_enabled=true 需要同时开启 platform.enabled=true")
		}
		// runtime 是否为已注册的沙箱后端、是否具备 MultiSession+PullMode 能力由 app 层启动校验
		// （validatePlatformRuntime），避免 config 包反向依赖 platform/backend。
		if strings.TrimSpace(s.PublicBaseURL) == "" {
			return fmt.Errorf("platform.channel_task_enabled=true 需要配置 platform.public_base_url（沙箱回连控制面地址）")
		}
	}
	return nil
}

func validPlatformIdentifier(v string) bool {
	if len(v) == 0 || len(v) > 64 {
		return false
	}
	for i, r := range v {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-'
		if !ok || (i == 0 && (r == '_' || r == '-')) {
			return false
		}
	}
	return true
}

func (s *platformSection) convert() PlatformConf {
	return PlatformConf{
		Enabled:               s.Enabled,
		BasePath:              s.BasePath,
		DefaultTenant:         s.DefaultTenant,
		DefaultApp:            s.DefaultApp,
		PublicBaseURL:         s.PublicBaseURL,
		Runtime:               s.Runtime,
		OpenSandboxDomain:     s.OpenSandboxDomain,
		OpenSandboxAPIKey:     s.OpenSandboxAPIKey,
		SandboxImage:          s.SandboxImage,
		SandboxTTLSeconds:     s.SandboxTTLSeconds,
		PreviousSecretKeys:    cleanPlatformStringList(s.PreviousSecretKeys),
		ChannelTaskEnabled:    s.ChannelTaskEnabled,
		ChannelTaskTemplateID: s.ChannelTaskTemplateID,
		ChannelTaskImage:      s.ChannelTaskImage,
	}
}

func cleanPlatformStringList(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
