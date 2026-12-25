package quota

import (
	"context"
	"errors"
	"testing"
	"time"

	"good-review-master/internal/testutil"
	platformsandbox "good-review-master/platform/sandbox"
	"good-review-master/state"
)

func Test规格解析与限额检查(t *testing.T) {
	if ParseCPUMillicores("500m") != 500 || ParseCPUMillicores("2") != 2000 || ParseCPUMillicores("1.5") != 1500 {
		t.Fatalf("CPU 解析不符: 500m=%d 2=%d 1.5=%d", ParseCPUMillicores("500m"), ParseCPUMillicores("2"), ParseCPUMillicores("1.5"))
	}
	if ParseMemoryMB("512Mi") != 512 || ParseMemoryMB("2Gi") != 2048 || ParseMemoryMB("1G") != 1024 {
		t.Fatalf("内存解析不符: 512Mi=%d 2Gi=%d 1G=%d", ParseMemoryMB("512Mi"), ParseMemoryMB("2Gi"), ParseMemoryMB("1G"))
	}
	q := state.PlatformQuota{MaxSessionTTLSeconds: 600, MaxCPUMillicores: 2000, MaxMemoryMB: 2048}
	err := CheckSpec(q, platformsandbox.SandboxSpec{TTL: 20 * time.Minute, Resources: platformsandbox.SandboxResources{CPU: "1", Memory: "1Gi"}})
	var qe *state.PlatformQuotaExceededError
	if !errors.As(err, &qe) || qe.Resource != "max_session_ttl_seconds" {
		t.Fatalf("TTL 超限应拒绝: %v", err)
	}
	err = CheckSpec(q, platformsandbox.SandboxSpec{TTL: 5 * time.Minute, Resources: platformsandbox.SandboxResources{CPU: "4", Memory: "1Gi"}})
	if !errors.As(err, &qe) || qe.Resource != "max_cpu_millicores" {
		t.Fatalf("CPU 超限应拒绝: %v", err)
	}
	if err := CheckSpec(q, platformsandbox.SandboxSpec{TTL: 5 * time.Minute, Resources: platformsandbox.SandboxResources{CPU: "1", Memory: "512Mi"}}); err != nil {
		t.Fatalf("规格内应放行: %v", err)
	}
}

func Test配额继承覆盖与租户QPS(t *testing.T) {
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	st.UpsertPlatformQuota(ctx, state.PlatformQuota{TenantID: "t1", MaxConcurrentSessions: 10, MaxCPUMillicores: 8000, APIQPS: 5})
	st.UpsertPlatformQuota(ctx, state.PlatformQuota{TenantID: "t1", AppID: "appA", MaxConcurrentSessions: 3})

	svc := NewService(st)
	q, err := svc.Effective(ctx, "t1", "appA")
	if err != nil || q.MaxConcurrentSessions != 3 || q.MaxCPUMillicores != 8000 || q.APIQPS != 5 || q.AppID != "appA" {
		t.Fatalf("Effective 合并结果不符: %+v err=%v", q, err)
	}
	if err := ValidateQuota(state.PlatformQuota{TenantID: "", MaxConcurrentSessions: -1}); err == nil {
		t.Fatal("空 tenant_id 与负值应校验失败")
	}
	if !svc.AllowQPS("t-other", 0) {
		t.Fatal("qps=0 应不限流")
	}
	// qps=1（burst=2）前两次通过，紧接着第三次拒绝
	if !svc.AllowQPS("t-rate", 1) || !svc.AllowQPS("t-rate", 1) || svc.AllowQPS("t-rate", 1) {
		t.Fatal("令牌桶 burst 行为不符")
	}
}
