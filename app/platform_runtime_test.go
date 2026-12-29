package app

import (
	"strings"
	"testing"

	"good-review-master/config"
)

func TestValidatePlatformRuntime(t *testing.T) {
	cfg := &config.Config{Platform: config.PlatformConf{Runtime: "opensandbox"}, AppHarness: config.AppHarnessConf{Mode: config.AppHarnessModePlatformSandbox}}
	if err := validatePlatformRuntime(cfg); err != nil {
		t.Fatalf("opensandbox + channel_task 应通过：%v", err)
	}

	cfg.Platform.Runtime = "local"
	if err := validatePlatformRuntime(cfg); err == nil || !strings.Contains(err.Error(), "不支持") {
		t.Fatalf("local + channel_task 应被能力校验拒绝，实际 %v", err)
	}

	cfg.AppHarness.Mode = config.AppHarnessModeLocalDSH
	if err := validatePlatformRuntime(cfg); err != nil {
		t.Fatalf("local 且未开 channel_task 应允许：%v", err)
	}

	cfg.Platform.Runtime = "not-exist"
	if err := validatePlatformRuntime(cfg); err == nil || !strings.Contains(err.Error(), "未注册") {
		t.Fatalf("未注册 runtime 应报错，实际 %v", err)
	}

	// 平台始终启动：非法 runtime 始终报错
	if err := validatePlatformRuntime(cfg); err == nil || !strings.Contains(err.Error(), "未注册") {
		t.Fatalf("平台始终启动，非法 runtime 应始终报错：%v", err)
	}
}
