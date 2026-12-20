package config

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// botSection 机器人运行参数（config.yaml 的 bot 段）。
//
// 「哪些群、哪些账号、谁说了算」已经迁到 state.db（group_settings / workspace_settings /
// project_groups），由管理端维护；这里只保留全局运行参数与主动插话配置。
type botSection struct {
	// ---- 主动插话（非 @ 时由大模型裁决要不要接话） ----
	// 全局一份，所有工作空间共用；关闭时行为与改造前完全一致。

	// ProactiveEnabled 主动插话总开关。默认 false。
	ProactiveEnabled bool `yaml:"proactive_enabled"`
	// 裁判看的窗口与生成一致：都用 runtime.llm_send_count 条，不再单独配置。
	// ProactiveCooldownSec 机器人主动发言后，该群多少秒内不再判定。默认 0（不冷却）。
	// 用指针区分"没写（用默认值）"与"显式写 0"。
	ProactiveCooldownSec *int `yaml:"proactive_cooldown_sec"`
	// ProactiveMaxStreak 同一话题最多连续主动发言次数。默认 5；显式 0 = 不主动发言。
	ProactiveMaxStreak *int `yaml:"proactive_max_streak"`
	// ProactiveJudgeIntervalSec 两次判定的最小间隔（秒）。默认 0（不设最小间隔）。
	// 从"上一次裁判开始"计时，含该轮裁判+生成的大模型耗时：单轮耗时 ≥ 间隔时，
	// 下一轮会立刻放行；间隔内到达的消息直接丢弃（不排队延后）。
	// 主动发言后的冷却（ProactiveCooldownSec）优先于它，冷却期内根本不判定。
	ProactiveJudgeIntervalSec *int `yaml:"proactive_judge_interval_sec"`
	// ProactiveJudgeTimeoutSec 单次判定调用超时（秒）。默认 60；显式 0 = 沿用 runtime.llm_timeout_sec。
	ProactiveJudgeTimeoutSec *int `yaml:"proactive_judge_timeout_sec"`
	// ProactiveJudgeImages 每次判定最多附几张图（纯图片消息）。默认 3；0 = 图片消息不判定。
	ProactiveJudgeImages *int `yaml:"proactive_judge_images"`
}

func (s *botSection) Name() string { return "bot" }

func (s *botSection) Unmarshal(document *yaml.Node) error {
	return decodeSection(document, s.Name(), s)
}

// SetDefaults 只给"没写"的项补默认值。显式写 0 是有效配置（不冷却/不设间隔/
// 不主动发言等），不能再被默认值覆盖——用指针区分"没写"和"写了 0"。
func (s *botSection) SetDefaults() {
	setDefault := func(target **int, def int) {
		if *target == nil {
			value := def
			*target = &value
		}
	}
	setDefault(&s.ProactiveCooldownSec, 0)
	setDefault(&s.ProactiveMaxStreak, 5)
	setDefault(&s.ProactiveJudgeIntervalSec, 0)
	setDefault(&s.ProactiveJudgeTimeoutSec, 60)
	setDefault(&s.ProactiveJudgeImages, 3)
}

// Validate 只做"不可能工作"的判定：主动插话的数值项不能为负。
// 0 是有效值（不冷却/不设间隔/不主动发言等）。
func (s *botSection) Validate() error {
	for _, item := range []struct {
		name  string
		value *int
	}{
		{"proactive_cooldown_sec", s.ProactiveCooldownSec},
		{"proactive_max_streak", s.ProactiveMaxStreak},
		{"proactive_judge_interval_sec", s.ProactiveJudgeIntervalSec},
		{"proactive_judge_timeout_sec", s.ProactiveJudgeTimeoutSec},
		{"proactive_judge_images", s.ProactiveJudgeImages},
	} {
		if item.value != nil && *item.value < 0 {
			return fmt.Errorf("bot.%s 不能为负（当前 %d）：0 是有效配置，不想自定义就删掉这一行用默认值",
				item.name, *item.value)
		}
	}
	return nil
}
