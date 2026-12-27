package app

import (
	"strings"
	"testing"

	"good-review-master/config"
)

func TestValidatePlatformRuntime(t *testing.T) {
	cfg := &config.Config{Platform: config.PlatformConf{Enabled: true, Runtime: "opensandbox", QQTaskEnabled: true}}
	if err := validatePlatformRuntime(cfg); err != nil {
		t.Fatalf("opensandbox + qq_task 应通过：%v", err)
	}

	cfg.Platform.Runtime = "local"
	if err := validatePlatformRuntime(cfg); err == nil || !strings.Contains(err.Error(), "不支持") {
		t.Fatalf("local + qq_task 应被能力校验拒绝，实际 %v", err)
	}

	cfg.Platform.QQTaskEnabled = false
	if err := validatePlatformRuntime(cfg); err != nil {
		t.Fatalf("local 且未开 qq_task 应允许：%v", err)
	}

	cfg.Platform.Runtime = "not-exist"
	if err := validatePlatformRuntime(cfg); err == nil || !strings.Contains(err.Error(), "未注册") {
		t.Fatalf("未注册 runtime 应报错，实际 %v", err)
	}

	cfg.Platform.Enabled = false
	if err := validatePlatformRuntime(cfg); err != nil {
		t.Fatalf("platform 未启用时不校验 runtime：%v", err)
	}
}
