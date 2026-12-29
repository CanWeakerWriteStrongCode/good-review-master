package harness

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// 运行时 overlay 里的 provider 路由键与模型环境变量。
// 路由键固定 good-review，和 profile 里用户自己的 xcx1 等路由隔开，避免覆盖用户配置。
const (
	RuntimeProviderID   = "good-review"
	RuntimeProviderName = "good-review"
	RuntimeAPIKeyEnv    = "HARNESS_HUB_LLM_API_KEY"
)

type runtimePatchDoc struct {
	Insert []runtimePatchRow `yaml:"insert,omitempty"`
	ID     string            `yaml:"id,omitempty"`
	Name   string            `yaml:"name,omitempty"`
	Config any               `yaml:"config,omitempty"`
}

type runtimePatchRow struct {
	ID     string `yaml:"id"`
	Name   string `yaml:"name"`
	Config any    `yaml:"config"`
}

type piAIProviderConfig struct {
	Provider    string      `yaml:"provider"`
	DisplayName string      `yaml:"displayName"`
	APIKeyEnv   string      `yaml:"apiKeyEnv"`
	API         string      `yaml:"api"`
	BaseURL     string      `yaml:"baseURL"`
	Models      []piAIModel `yaml:"models"`
}

type piAIModel struct {
	ID               string         `yaml:"id"`
	Input            []string       `yaml:"input"`
	ContextWindow    int            `yaml:"contextWindow,omitempty"`
	MaxTokens        int            `yaml:"maxTokens,omitempty"`
	ReasoningEfforts map[string]any `yaml:"reasoningEfforts"`
}

type agentDefaultModelConfig struct {
	Provider        string `yaml:"provider"`
	Model           string `yaml:"model"`
	ReasoningEffort string `yaml:"reasoningEffort,omitempty"`
}

type compactionModelPolicy struct {
	Provider       string `yaml:"provider"`
	Model          string `yaml:"model"`
	HeadroomTokens int    `yaml:"headroomTokens"`
	MaxTokens      int    `yaml:"maxTokens"`
}

type compactionBasicConfig struct {
	ModelPolicies []compactionModelPolicy `yaml:"modelPolicies,omitempty"`
}

// defaultCompactionHeadroomTokens 是 dsh-compaction-basic 的默认压力余量。
// 小窗口模型必须按窗口缩小，否则 W - maxTokens - headroom <= 0 会直接跳过自动压缩。
const defaultCompactionHeadroomTokens = 65536

// buildCompactionPolicy 为项目路由生成 dsh-compaction-basic 的单模型策略：
// 32K 窗口 / 8K 输出预留时，headroom = 4000，触发阈值
// min(32000*0.8, 32000-8000-4000) = 20000 tokens，保留最近 16% 原文（3840 tokens）。
// 摘要请求的 maxTokens 跟随 headroom，避免摘要本身命中默认 65536 的输出上限。
func buildCompactionPolicy(providerID, modelName string, contextWindow, outputTokens int) *compactionModelPolicy {
	if contextWindow <= 0 || outputTokens <= 0 {
		return nil
	}
	messageBudget := contextWindow - outputTokens
	if messageBudget <= 0 {
		return nil
	}
	headroom := contextWindow / 8
	if headroom > defaultCompactionHeadroomTokens {
		headroom = defaultCompactionHeadroomTokens
	}
	if headroom < 1024 {
		headroom = 1024
	}
	retainTokens := messageBudget * 16 / 100
	if messageBudget-headroom <= retainTokens {
		headroom = messageBudget - retainTokens - 1
	}
	if headroom < 0 {
		headroom = 0
	}
	threshold := contextWindow * 8 / 10
	if pressureBudget := messageBudget - headroom; pressureBudget < threshold {
		threshold = pressureBudget
	}
	if threshold <= retainTokens {
		return nil
	}
	summaryMaxTokens := headroom
	if summaryMaxTokens < 1024 {
		summaryMaxTokens = 1024
	}
	return &compactionModelPolicy{
		Provider:       providerID,
		Model:          modelName,
		HeadroomTokens: headroom,
		MaxTokens:      summaryMaxTokens,
	}
}

// BuildRuntimePatch 生成传给 dsh 的 --patch overlay，把项目配置的 LLM 网关/模型/思考档位/
// 上下文窗口注入 harness，且不覆盖用户 profile 里已有的其他模型路由：
//   - 用 @deepseek-ai/dsh-llm-pi-ai/provider 插入一条 good-review 路由（OpenAI 兼容端点）；
//   - 模型条目带上 contextWindow（来自 llm.context_window）与 maxTokens（窗口的 1/4）：
//     dsh 对未声明的模型默认按 1,000,000 窗口 / 128,000 输出处理，本地 32K 模型会不触发压缩、
//     还可能发出超过窗口的 max_completion_tokens；
//   - 用 id 覆写 agent-default-model，让新建会话默认使用该路由与项目模型；
//   - 覆写 compaction-basic 的 modelPolicies：DSH 默认 headroomTokens=65536，小窗口
//     （如 32K）下压力预算为负会被跳过、永不自动压缩，这里按模型窗口注入合法策略；
//   - 真正的 API key 只通过环境变量 HARNESS_HUB_LLM_API_KEY 传入，不写进补丁文件。
func BuildRuntimePatch(apiBase, modelName, reasoningEffort string, contextWindow int) ([]byte, error) {
	apiBase = strings.TrimSpace(apiBase)
	modelName = strings.TrimSpace(modelName)
	reasoningEffort = strings.TrimSpace(reasoningEffort)
	if apiBase == "" || modelName == "" {
		return nil, fmt.Errorf("llm.api_base 与 llm.model_name 不能为空")
	}

	efforts := map[string]any{
		"off":    nil,
		"low":    "low",
		"medium": "medium",
		"high":   "high",
		"xhigh":  "xhigh",
	}
	if reasoningEffort != "" && reasoningEffort != "off" {
		if _, ok := efforts[reasoningEffort]; !ok {
			efforts[reasoningEffort] = reasoningEffort
		}
	}

	model := piAIModel{
		ID:               modelName,
		Input:            []string{"text", "image"},
		ReasoningEfforts: efforts,
	}
	if contextWindow > 0 {
		model.ContextWindow = contextWindow
		model.MaxTokens = contextWindow / 4
		if model.MaxTokens < 1024 {
			model.MaxTokens = 1024
		}
	}

	provider := piAIProviderConfig{
		Provider:    RuntimeProviderID,
		DisplayName: RuntimeProviderName,
		APIKeyEnv:   RuntimeAPIKeyEnv,
		API:         "openai-completions",
		BaseURL:     apiBase,
		Models:      []piAIModel{model},
	}
	defaultModel := agentDefaultModelConfig{
		Provider:        RuntimeProviderID,
		Model:           modelName,
		ReasoningEffort: reasoningEffort,
	}

	doc := []runtimePatchDoc{
		{Insert: []runtimePatchRow{{
			ID:     "llm-good-review",
			Name:   "@deepseek-ai/dsh-llm-pi-ai/provider",
			Config: provider,
		}}},
		{
			ID:     "agent-default-model",
			Name:   "@deepseek-ai/dsh-agent-default-model",
			Config: defaultModel,
		},
	}
	if policy := buildCompactionPolicy(RuntimeProviderID, modelName, contextWindow, model.MaxTokens); policy != nil {
		doc = append(doc, runtimePatchDoc{
			ID:   "compaction-basic",
			Name: "@deepseek-ai/dsh-compaction-basic",
			Config: compactionBasicConfig{
				ModelPolicies: []compactionModelPolicy{*policy},
			},
		})
	}
	body, err := yaml.Marshal(doc)
	if err != nil {
		return nil, err
	}
	header := "# 由 good-review 启动时自动生成：把项目 LLM 网关/模型、上下文窗口与默认选择注入 harness。\n" +
		"# API key 通过环境变量 " + RuntimeAPIKeyEnv + " 传入，不在本文件里。\n"
	return append([]byte(header), body...), nil
}
