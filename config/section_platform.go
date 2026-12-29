package config

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// platformSection 云 Harness 平台层（Harness Hub）自身配置（config.yaml 的 platform 段）。
//
// 只放平台能力配置（API 路由、计算后端、沙箱 Provider、平台默认配额/镜像/TTL、local 后端工作区）。
// 应用层（QQ 渠道任务桥接、项目知识 MCP、agent preset 等）的配置在 app_harness 段。
// Harness Hub 随主程序启动始终运行（/v1 与管理端接口常开）；是否用平台跑渠道任务由 app_harness.mode=platform_sandbox 决定。
type platformSection struct {
	BasePath          string `yaml:"base_path"`
	DefaultTenant     string `yaml:"default_tenant"`
	DefaultApp        string `yaml:"default_app"`
	PublicBaseURL     string `yaml:"public_base_url"`
	Runtime           string `yaml:"runtime"` // local（默认）| opensandbox
	OpenSandboxDomain string `yaml:"opensandbox_domain"`
	OpenSandboxAPIKey string `yaml:"opensandbox_api_key"` // 可空，空则读环境变量 OPEN_SANDBOX_API_KEY
	SandboxImage      string `yaml:"sandbox_image"`       // 未指定模板时的默认沙箱镜像
	SandboxTTLSeconds int    `yaml:"sandbox_ttl_seconds"` // 沙箱默认 TTL（秒）
	AgentPreset       string `yaml:"agent_preset"`        // 平台默认 agent preset（默认 minimal）
	// PreviousSecretKeys 历史凭据加密口令（轮换 credential_encryption_key 后保留旧口令用于解密旧密文，轮换完成后清空）。
	PreviousSecretKeys  []string `yaml:"previous_secret_keys"`
	WorkspaceRoot       string   `yaml:"workspace_root"`         // 平台 local 后端会话目录根
	PluginURL           string   `yaml:"plugin_url"`             // 平台 local 后端访问本地插件的回环入口
	SandboxHostDataRoot string   `yaml:"sandbox_host_data_root"` // OpenSandbox 沙箱 /workspace 外挂宿主根目录（Docker 宿主机 Linux 路径，空则不挂）
	LLMAuthHeader       string   `yaml:"llm_auth_header"`        // 模型 Key 在出站代理注入的请求头名（默认 Authorization）
	SandboxLLMBaseURL   string   `yaml:"sandbox_llm_base_url"`   // 可选：沙箱侧模型网关基地址覆盖（标准端口 FQDN 入口）
}

const (
	defaultPlatformBasePath      = "/v1"
	defaultPlatformTenant        = "default"
	defaultPlatformApp           = "default"
	defaultPlatformSandboxImage  = "alpine:latest"
	defaultPlatformTTLSeconds    = 1800
	defaultPlatformAgentPreset   = "minimal"
	defaultPlatformWorkspaceRoot = "data/superagent-sessions"
	defaultPlatformPluginURL     = "http://127.0.0.1:19300"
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
	s.AgentPreset = strings.TrimSpace(s.AgentPreset)
	if s.AgentPreset == "" {
		s.AgentPreset = defaultPlatformAgentPreset
	}
	s.WorkspaceRoot = strings.TrimSpace(s.WorkspaceRoot)
	if s.WorkspaceRoot == "" {
		s.WorkspaceRoot = defaultPlatformWorkspaceRoot
	}
	s.PluginURL = strings.TrimRight(strings.TrimSpace(s.PluginURL), "/")
	if s.PluginURL == "" {
		s.PluginURL = defaultPlatformPluginURL
	}
	s.SandboxHostDataRoot = strings.TrimSpace(s.SandboxHostDataRoot)
	if s.SandboxHostDataRoot != "/" {
		s.SandboxHostDataRoot = strings.TrimRight(s.SandboxHostDataRoot, "/")
	}
	s.LLMAuthHeader = strings.TrimSpace(s.LLMAuthHeader)
	if s.LLMAuthHeader == "" {
		s.LLMAuthHeader = "Authorization"
	}
	s.SandboxLLMBaseURL = strings.TrimRight(strings.TrimSpace(s.SandboxLLMBaseURL), "/")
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
	if strings.ContainsAny(s.WorkspaceRoot, "\x00\r\n") {
		return fmt.Errorf("platform.workspace_root 不能包含控制字符")
	}
	if strings.ContainsAny(s.PluginURL, " \t\r\n") || s.PluginURL == "" {
		return fmt.Errorf("platform.plugin_url 不能为空或包含空白字符")
	}
	if p := s.SandboxHostDataRoot; p != "" {
		if !strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || strings.ContainsAny(p, " \t\r\n:\x00") || p == "/" {
			return fmt.Errorf("platform.sandbox_host_data_root 必须是 Docker 宿主机上的 Linux 绝对目录（以 / 开头、非根目录，如 /home/xcxia/harness-sandboxes；当前 %q）", p)
		}
		for _, seg := range strings.Split(p, "/") {
			if seg == ".." {
				return fmt.Errorf("platform.sandbox_host_data_root 不能包含 .. 路径段（当前 %q）", p)
			}
		}
	}
	if h := s.LLMAuthHeader; strings.ContainsAny(h, " \t\r\n:") {
		return fmt.Errorf("platform.llm_auth_header 不能包含空白或冒号（当前 %q）", h)
	}
	if s.SandboxLLMBaseURL != "" {
		if err := validateEndpoint("platform.sandbox_llm_base_url", s.SandboxLLMBaseURL); err != nil {
			return err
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
		BasePath:            s.BasePath,
		DefaultTenant:       s.DefaultTenant,
		DefaultApp:          s.DefaultApp,
		PublicBaseURL:       s.PublicBaseURL,
		Runtime:             s.Runtime,
		OpenSandboxDomain:   s.OpenSandboxDomain,
		OpenSandboxAPIKey:   s.OpenSandboxAPIKey,
		SandboxImage:        s.SandboxImage,
		SandboxTTLSeconds:   s.SandboxTTLSeconds,
		AgentPreset:         s.AgentPreset,
		PreviousSecretKeys:  cleanPlatformStringList(s.PreviousSecretKeys),
		WorkspaceRoot:       s.WorkspaceRoot,
		PluginURL:           s.PluginURL,
		SandboxHostDataRoot: s.SandboxHostDataRoot,
		LLMAuthHeader:       s.LLMAuthHeader,
		SandboxLLMBaseURL:   s.SandboxLLMBaseURL,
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
