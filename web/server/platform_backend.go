package server

import (
	"time"

	"good-review-master/config"
	platformbackend "good-review-master/platform/backend"
)

// newPlatformBackend 把平台配置映射成 Harness Backend 构造参数。
// 这里不做 runtime 分支：具体后端由 platform/backend 的注册表按 Name 构造。
func newPlatformBackend(cfg *config.Config, root string) (platformbackend.Backend, error) {
	publicURL := cfg.Platform.PublicBaseURL
	return platformbackend.New(platformbackend.Options{
		Name:               cfg.Platform.Runtime,
		WorkspaceRoot:      root,
		PluginURL:          cfg.Harness.PluginURL,
		HarnessToken:       cfg.HarnessToken,
		PublicBaseURL:      publicURL,
		OpenSandboxDomain:  cfg.Platform.OpenSandboxDomain,
		OpenSandboxAPIKey:  cfg.Platform.OpenSandboxAPIKey,
		SandboxImage:       cfg.Platform.SandboxImage,
		SandboxTTL:         time.Duration(cfg.Platform.SandboxTTLSeconds) * time.Second,
		LLMBaseURL:         sandboxLLMBaseURL(cfg.LLMConfig.APIBase, publicURL),
		LLMModel:           cfg.LLMConfig.ModelName,
		LLMAPIKey:          cfg.LLMConfig.APIKey,
		LLMContextWindow:   cfg.LLMConfig.ContextWindow,
		LLMReasoningEffort: cfg.LLMConfig.ReasoningEffort,
	})
}
