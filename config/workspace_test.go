package config

import (
	"strings"
	"testing"
)

// TestBotSection拒绝负数 主动插话的数值项 0 是有效配置，负数非法且错误信息点名配置项。
func TestBotSection拒绝负数(t *testing.T) {
	negative := -1
	section := &botSection{ProactiveCooldownSec: &negative}
	err := section.Validate()
	if err == nil || !strings.Contains(err.Error(), "proactive_cooldown_sec") {
		t.Fatalf("负数应被拒绝且点名配置项，实际：%v", err)
	}
}
