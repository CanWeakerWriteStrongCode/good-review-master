package telemetry

import (
	"os"
	"testing"

	"gopkg.in/yaml.v3"
)

func Test平台指标注册与标签归一化(t *testing.T) {
	// NewRegistry 内部执行 MustRegister(allCollectors()...)，若新指标未注册或重复注册会直接失败
	reg := NewRegistry()
	PlatformSandboxStartTotal.WithLabelValues("test", ResultOK).Inc()
	PlatformSandboxRunning.Set(1)
	gathered, err := reg.Gatherer().Gather()
	if err != nil {
		t.Fatalf("Gather 失败：%v", err)
	}
	wantNames := map[string]bool{
		"platform_sandbox_start_total": true,
		"platform_sandbox_running":     true,
	}
	for _, mf := range gathered {
		delete(wantNames, mf.GetName())
	}
	if len(wantNames) != 0 {
		t.Fatalf("Gather 缺少平台指标：%v", wantNames)
	}

	if PlatformEventTypeLabel("evil-label-xyz") != "other" || PlatformEventTypeLabel("tool.called") != "tool.called" {
		t.Fatal("事件类型标签归一化失败")
	}
	if PlatformQuotaResourceLabel("tenant_id") != "other" || PlatformQuotaResourceLabel("max_concurrent_sessions") != "max_concurrent_sessions" {
		t.Fatal("配额资源标签归一化失败")
	}
	if PlatformGitResultLabel(200) != "ok" || PlatformGitResultLabel(401) != "denied" || PlatformGitResultLabel(502) != "error" {
		t.Fatal("Git 代理结果标签映射失败")
	}

	raw, err := os.ReadFile("../deploy/prometheus-alerts.yml")
	if err != nil {
		t.Fatalf("读取告警规则失败：%v", err)
	}
	var doc struct {
		Groups []struct {
			Name  string `yaml:"name"`
			Rules []struct {
				Alert string `yaml:"alert"`
				Expr  string `yaml:"expr"`
			} `yaml:"rules"`
		} `yaml:"groups"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil || len(doc.Groups) == 0 || len(doc.Groups[0].Rules) < 4 {
		t.Fatalf("告警规则 YAML 校验失败：err=%v groups=%d", err, len(doc.Groups))
	}
}
