package state

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"good-review-master/internal/testutil"
)

func TestP5租户App配额与原子并发限额(t *testing.T) {
	cfg := testutil.Database(t)
	st, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()

	if CurrentSchemaVersion() != schemaVersion {
		t.Fatalf("CurrentSchemaVersion = %d, want %d", CurrentSchemaVersion(), schemaVersion)
	}
	if err := st.EnsurePlatformDefaults("t1", "app1"); err != nil {
		t.Fatal(err)
	}

	// 租户 CRUD 与状态白名单
	tn, created, err := st.CreatePlatformTenant(ctx, PlatformTenant{ID: "t2", Name: "测试团队"})
	if err != nil || !created || tn.Status != "active" {
		t.Fatalf("CreatePlatformTenant = %+v created=%v err=%v", tn, created, err)
	}
	if _, created, _ := st.CreatePlatformTenant(ctx, PlatformTenant{ID: "t2", Name: "重复"}); created {
		t.Fatal("重复创建同名租户不应返回 created=true")
	}
	if _, _, err := st.UpdatePlatformTenant(ctx, "t2", "测试团队2", "bad-status"); !errors.Is(err, ErrInvalidPlatformScope) {
		t.Fatalf("非法租户状态应拒绝，got %v", err)
	}
	if _, _, err := st.CreatePlatformApp(ctx, PlatformApp{TenantID: "no-such-tenant", ID: "a"}); !errors.Is(err, ErrInvalidPlatformScope) {
		t.Fatalf("不存在租户下建 App 应拒绝，got %v", err)
	}
	app, created, err := st.CreatePlatformApp(ctx, PlatformApp{TenantID: "t2", ID: "app-a", Name: "应用A"})
	if err != nil || !created || app.Status != "active" {
		t.Fatalf("CreatePlatformApp = %+v created=%v err=%v", app, created, err)
	}
	tenants, _ := st.ListPlatformTenants(ctx)
	apps, _ := st.ListPlatformApps(ctx, "t2")
	if len(tenants) < 2 || len(apps) != 1 {
		t.Fatalf("列表数量不符 tenants=%d apps=%d", len(tenants), len(apps))
	}

	// 配额 CRUD
	q, err := st.UpsertPlatformQuota(ctx, PlatformQuota{
		TenantID: "t2", MaxConcurrentSessions: 3, MaxCPUMillicores: 4000, APIQPS: 20,
	})
	if err != nil || q.MaxConcurrentSessions != 3 {
		t.Fatalf("UpsertPlatformQuota = %+v err=%v", q, err)
	}
	if _, err := st.UpsertPlatformQuota(ctx, PlatformQuota{TenantID: "t2", AppID: "app-a", MaxConcurrentSessions: 1}); err != nil {
		t.Fatal(err)
	}
	gotQ, ok, _ := st.GetPlatformQuota(ctx, "t2", "app-a")
	if !ok || gotQ.MaxConcurrentSessions != 1 {
		t.Fatalf("GetPlatformQuota = %+v ok=%v", gotQ, ok)
	}
	allQ, _ := st.ListPlatformQuotas(ctx, "t2")
	if len(allQ) != 2 {
		t.Fatalf("ListPlatformQuotas len=%d, want 2", len(allQ))
	}
	if err := st.DeletePlatformQuota(ctx, "t2", "app-a"); err != nil {
		t.Fatal(err)
	}

	// 并发 10 个请求抢 3 个并发会话额度，必须恰好成功 3 个
	st.UpsertPlatformQuota(ctx, PlatformQuota{TenantID: "t2", MaxConcurrentSessions: 3})

	var wg sync.WaitGroup
	var mu sync.Mutex
	successIDs := map[string]int{}
	var quotaErrors int
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, created, err := st.CreatePlatformSessionWithinQuota(ctx, PlatformSession{
				ID: fmt.Sprintf("sess_c_%d", i), TenantID: "t2", AppID: "app-a",
				SessionKey: fmt.Sprintf("ck-%d", i), Status: PlatformSessionCreating,
			}, PlatformQuota{TenantID: "t2", MaxConcurrentSessions: 3})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				var qe *PlatformQuotaExceededError
				if errors.As(err, &qe) && qe.Resource == "max_concurrent_sessions" {
					quotaErrors++
				}
			} else if created {
				successIDs[fmt.Sprintf("sess_c_%d", i)] = 1
			}
		}(i)
	}
	wg.Wait()
	if len(successIDs) != 3 || quotaErrors != 7 {
		t.Fatalf("并发限额结果不符：成功 %d 个（期望 3），配额拒绝 %d 次（期望 7）", len(successIDs), quotaErrors)
	}

	// 幂等复用已有 session_key 不占新名额（配额已满时也不应报错）
	sessions, total, err := st.ListPlatformSessionsAdmin(ctx, "t2", "app-a", "", 10, 0)
	if err != nil || total != 3 || len(sessions) != 3 {
		t.Fatalf("ListPlatformSessionsAdmin total=%d len=%d err=%v, want 3", total, len(sessions), err)
	}
	realKey := sessions[0].SessionKey
	reused, created, err := st.CreatePlatformSessionWithinQuota(ctx, PlatformSession{
		ID: "sess_dup", TenantID: "t2", AppID: "app-a", SessionKey: realKey, Status: PlatformSessionCreating,
	}, PlatformQuota{TenantID: "t2", MaxConcurrentSessions: 3})
	if err != nil || created || reused.ID != sessions[0].ID {
		t.Fatalf("配额满时幂等复用应成功且不新建：%+v created=%v err=%v", reused, created, err)
	}

	// 并发沙箱数限制（先释放沙箱计数之外测：max_concurrent_sandboxes=0 不限制，另建干净租户测）
	if _, _, err := st.CreatePlatformSessionWithinQuota(ctx, PlatformSession{
		ID: "sess_sb_0", TenantID: "t1", AppID: "app1", SessionKey: "sb0", Status: PlatformSessionCreating,
	}, PlatformQuota{}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreatePlatformSandboxInstance(ctx, PlatformSandboxInstance{
		ID: "sb_inst_0", SessionID: "sess_sb_0", Provider: "test", ProviderRef: "sb_inst_0", Status: "running",
	}); err != nil {
		t.Fatal(err)
	}
	_, _, err = st.CreatePlatformSessionWithinQuota(ctx, PlatformSession{
		ID: "sess_sb_1", TenantID: "t1", AppID: "app1", SessionKey: "sb1", Status: PlatformSessionCreating,
	}, PlatformQuota{MaxConcurrentSandboxes: 1})
	var qe *PlatformQuotaExceededError
	if !errors.As(err, &qe) || qe.Resource != "max_concurrent_sandboxes" {
		t.Fatalf("并发沙箱配额应拦截：err=%v", err)
	}
	if err := st.MarkPlatformSandboxStopped(ctx, "sb_inst_0", "test-stop"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CreatePlatformSessionWithinQuota(ctx, PlatformSession{
		ID: "sess_sb_1", TenantID: "t1", AppID: "app1", SessionKey: "sb1", Status: PlatformSessionCreating,
	}, PlatformQuota{MaxConcurrentSandboxes: 1}); err != nil {
		t.Fatalf("停止旧沙箱后应能继续建：%v", err)
	}

	// 停用租户 / App 拦截
	st.UpdatePlatformTenant(ctx, "t1", "", "suspended")
	_, _, err = st.CreatePlatformSessionWithinQuota(ctx, PlatformSession{
		ID: "sess_inactive_t", TenantID: "t1", AppID: "app1", SessionKey: "s-inactive-t", Status: PlatformSessionCreating,
	}, PlatformQuota{})
	var se *PlatformScopeInactiveError
	if !errors.As(err, &se) || se.Scope != "tenant" {
		t.Fatalf("停用租户应拒绝建会话：err=%v", err)
	}
	st.UpdatePlatformTenant(ctx, "t1", "", "active")
	st.UpdatePlatformApp(ctx, "t1", "app1", "", "", "suspended")
	_, _, err = st.CreatePlatformSessionWithinQuota(ctx, PlatformSession{
		ID: "sess_inactive_a", TenantID: "t1", AppID: "app1", SessionKey: "s-inactive-a", Status: PlatformSessionCreating,
	}, PlatformQuota{})
	if !errors.As(err, &se) || se.Scope != "app" {
		t.Fatalf("停用 App 应拒绝建会话：err=%v", err)
	}

	// 按天用量聚合 SQL 验证
	st.AppendPlatformUsageRecord(ctx, PlatformUsageRecord{TenantID: "t1", AppID: "app1", Metric: "run", Value: 1, Unit: "count", RecordedAt: 1700000000})
	st.AppendPlatformUsageRecord(ctx, PlatformUsageRecord{TenantID: "t1", AppID: "app1", Metric: "run", Value: 2, Unit: "count", RecordedAt: 1700000100})
	daily, err := st.SummarizePlatformUsageDaily(ctx, "t1", "app1", 0)
	if err != nil || len(daily) != 1 || daily[0].TotalValue != 3 {
		t.Fatalf("SummarizePlatformUsageDaily = %+v err=%v", daily, err)
	}
}
