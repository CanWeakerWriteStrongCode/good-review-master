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
	RuntimeAPIKeyEnv    = "GOOD_REVIEW_API_KEY"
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
	ReasoningEfforts map[string]any `yaml:"reasoningEfforts"`
}

type agentDefaultModelConfig struct {
	Provider        string `yaml:"provider"`
	Model           string `yaml:"model"`
	ReasoningEffort string `yaml:"reasoningEffort,omitempty"`
}

// BuildRuntimePatch 生成传给 dsh 的 --patch overlay，把项目配置的 LLM 网关/模型/思考档位
// 注入 harness，且不覆盖用户 profile 里已有的其他模型路由：
//   - 用 @deepseek-ai/dsh-llm-pi-ai/provider 插入一条 good-review 路由（OpenAI 兼容端点）；
//   - 用 id 覆写 agent-default-model，让新建会话默认使用该路由与项目模型；
//   - 真正的 API key 只通过环境变量 GOOD_REVIEW_API_KEY 传入，不写进补丁文件。
func BuildRuntimePatch(apiBase, modelName, reasoningEffort string) ([]byte, error) {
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

	provider := piAIProviderConfig{
		Provider:    RuntimeProviderID,
		DisplayName: RuntimeProviderName,
		APIKeyEnv:   RuntimeAPIKeyEnv,
		API:         "openai-completions",
		BaseURL:     apiBase,
		Models: []piAIModel{{
			ID:               modelName,
			Input:            []string{"text", "image"},
			ReasoningEfforts: efforts,
		}},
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
	body, err := yaml.Marshal(doc)
	if err != nil {
		return nil, err
	}
	header := "# 由 good-review 启动时自动生成：把项目 LLM 网关/模型与默认选择注入 harness。\n" +
		"# API key 通过环境变量 " + RuntimeAPIKeyEnv + " 传入，不在本文件里。\n"
	return append([]byte(header), body...), nil
}
