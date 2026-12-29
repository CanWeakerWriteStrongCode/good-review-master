package server

import (
	"time"

	"good-review-master/config"
	platformbackend "good-review-master/platform/backend"
)

// newPlatformBackend 把平台配置映射成 Harness Backend 构造参数。
// 这里不做 runtime 分支：具体后端由 platform/backend 的注册表按 Name 构造。
func newPlatformBackend(cfg *config.Config, root string, localHarness func() platformbackend.LocalHarnessEnsurer) (platformbackend.Backend, error) {
	publicURL := cfg.Platform.PublicBaseURL
	llmBaseSource := cfg.LLMConfig.APIBase
	if override := cfg.Platform.SandboxLLMBaseURL; override != "" {
		llmBaseSource = override
	}
	return platformbackend.New(platformbackend.Options{
		Name:               cfg.Platform.Runtime,
		WorkspaceRoot:      root,
		PluginURL:          cfg.Platform.PluginURL,
		HarnessToken:       cfg.HarnessToken,
		LocalHarness:       localHarness,
		PublicBaseURL:      publicURL,
		OpenSandboxDomain:  cfg.Platform.OpenSandboxDomain,
		OpenSandboxAPIKey:  cfg.Platform.OpenSandboxAPIKey,
		SandboxImage:       cfg.Platform.SandboxImage,
		SandboxTTL:         time.Duration(cfg.Platform.SandboxTTLSeconds) * time.Second,
		AgentPreset:        cfg.Platform.AgentPreset,
		LLMBaseURL:         sandboxLLMBaseURL(llmBaseSource, publicURL),
		LLMModel:           cfg.LLMConfig.ModelName,
		LLMAPIKey:          cfg.LLMConfig.APIKey,
		LLMContextWindow:   cfg.LLMConfig.ContextWindow,
		LLMReasoningEffort: cfg.LLMConfig.ReasoningEffort,
		LLMAuthHeader:      cfg.Platform.LLMAuthHeader,
	})
}

// SetLocalHarnessEnsurer 注入本地 harness 在线保障器（app 层在创建 harness.Manager 后调用）。
// LocalBackend.Start 在分配会话目录前会调用它，确保本地 DSH 真正在线。
func (s *Server) SetLocalHarnessEnsurer(ensurer platformbackend.LocalHarnessEnsurer) {
	s.localHarnessMu.Lock()
	defer s.localHarnessMu.Unlock()
	s.localHarnessEnsurer = ensurer
}

// getLocalHarnessEnsurer 读取当前本地 harness 在线保障器（可能为 nil：测试或未启用本地 DSH）。
func (s *Server) getLocalHarnessEnsurer() platformbackend.LocalHarnessEnsurer {
	s.localHarnessMu.RLock()
	defer s.localHarnessMu.RUnlock()
	return s.localHarnessEnsurer
}
