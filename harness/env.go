package harness

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// DefaultPluginPort 是插件 HTTP 回环入口的默认端口。
const DefaultPluginPort = 19300

// EnvOptions 注入给 harness 子进程的环境变量来源。
type EnvOptions struct {
	APIKey       string // 项目 secret.yaml 的 llm_api_key
	WebPort      int    // Go Web 面板端口（插件回调 /internal/* 用）
	HarnessToken string // 插件回调 Go 的 Bearer token
	PluginURL    string // 插件回环监听地址（取端口给 HARNESS_HUB_PLUGIN_PORT）
	SessionDir   string // 根会话/子会话工作目录
	MCPURL       string // 平台内嵌 MCP 地址（http://<addr>/mcp）
	MCPToken     string // 内嵌 MCP Bearer token
	AgentPreset  string // 根会话/子代理使用的 agent preset 名
	OutboxFile   string // 插件离线队列持久化文件（项目关闭期间暂存待补发结果）
	PluginBuild  string // 插件源码内容指纹（在线实例 /channel/health 返回该值，供启动时判断是否需要更新）
	SandboxMode  string // DSH 会话沙箱模式（DSH_PERMISSION_MODE：read-only/workspace-write/danger-full-access）
}

// envKeys 既是注入清单，也决定追加顺序（便于测试与日志排查）。
// 平台层统一使用 HARNESS_HUB_ 前缀。
var envKeys = []string{
	"HARNESS_HUB_LLM_API_KEY",
	"HARNESS_HUB_URL",
	"HARNESS_HUB_INTERNAL_TOKEN",
	"HARNESS_HUB_PLUGIN_PORT",
	"HARNESS_HUB_SESSION_CWD",
	"HARNESS_HUB_MCP_URL",
	"HARNESS_HUB_MCP_TOKEN",
	"HARNESS_HUB_AGENT_PRESET",
	"HARNESS_HUB_OUTBOX_FILE",
	"HARNESS_HUB_PLUGIN_BUILD",
	"XCX1_API_KEY",
	"DEEPSEEK_API_KEY",
	"DSH_PERMISSION_MODE",
}

// PluginPortFromURL 从 http://host:port 里取端口，解析失败回退默认 19300。
func PluginPortFromURL(pluginURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(pluginURL))
	if err == nil && parsed.Port() != "" {
		return parsed.Port()
	}
	return strconv.Itoa(DefaultPluginPort)
}

// BuildEnv 在继承的进程环境上覆盖 harness 需要的变量（平台层统一 HARNESS_HUB_ 前缀）：
//   - API key：HARNESS_HUB_LLM_API_KEY（注入的 good-review 路由），同时同步
//     XCX1_API_KEY / DEEPSEEK_API_KEY，保证用户 profile 里已有路由也能用；
//   - 插件回调 Go：HARNESS_HUB_URL / HARNESS_HUB_INTERNAL_TOKEN / HARNESS_HUB_PLUGIN_PORT；
//   - 会话目录：HARNESS_HUB_SESSION_CWD；
//   - 内嵌 MCP：HARNESS_HUB_MCP_URL / HARNESS_HUB_MCP_TOKEN；
//   - 会话沙箱：DSH_PERMISSION_MODE（Windows 默认 danger-full-access，
//     Linux 等非 Windows 默认 workspace-write）。
func BuildEnv(base []string, opts EnvOptions) []string {
	apiKey := strings.TrimSpace(opts.APIKey)
	urlStr := fmt.Sprintf("http://127.0.0.1:%d", opts.WebPort)
	harnessToken := strings.TrimSpace(opts.HarnessToken)
	pluginPort := PluginPortFromURL(opts.PluginURL)
	sessionDir := strings.TrimSpace(opts.SessionDir)
	mcpURL := strings.TrimSpace(opts.MCPURL)
	mcpToken := strings.TrimSpace(opts.MCPToken)
	agentPreset := strings.TrimSpace(opts.AgentPreset)
	outboxFile := strings.TrimSpace(opts.OutboxFile)
	pluginBuild := strings.TrimSpace(opts.PluginBuild)
	patch := map[string]string{
		"HARNESS_HUB_LLM_API_KEY":    apiKey,
		"HARNESS_HUB_URL":            urlStr,
		"HARNESS_HUB_INTERNAL_TOKEN": harnessToken,
		"HARNESS_HUB_PLUGIN_PORT":    pluginPort,
		"HARNESS_HUB_SESSION_CWD":    sessionDir,
		"HARNESS_HUB_MCP_URL":        mcpURL,
		"HARNESS_HUB_MCP_TOKEN":      mcpToken,
		"HARNESS_HUB_AGENT_PRESET":   agentPreset,
		"HARNESS_HUB_OUTBOX_FILE":    outboxFile,
		"HARNESS_HUB_PLUGIN_BUILD":   pluginBuild,
		"XCX1_API_KEY":               apiKey,
		"DEEPSEEK_API_KEY":           apiKey,
		"DSH_PERMISSION_MODE":        strings.TrimSpace(opts.SandboxMode),
	}

	out := make([]string, 0, len(base)+len(envKeys))
	for _, kv := range base {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			out = append(out, kv)
			continue
		}
		if _, overridden := patch[key]; overridden {
			continue
		}
		out = append(out, kv)
	}
	for _, key := range envKeys {
		out = append(out, key+"="+patch[key])
	}
	return out
}
