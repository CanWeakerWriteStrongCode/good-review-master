package state

import (
	"testing"

	"good-review-master/internal/testutil"
)

func Test平台表v23到v24迁移与默认seed(t *testing.T) {
	cfg := testutil.Database(t)
	st, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	// 模拟 v23 库：删掉平台两张表，把版本退回 23。
	if err := st.db.Exec(`DROP TABLE apps`).Error; err != nil {
		t.Fatalf("DROP apps: %v", err)
	}
	if err := st.db.Exec(`DROP TABLE tenants`).Error; err != nil {
		t.Fatalf("DROP tenants: %v", err)
	}
	if err := st.db.Exec(`UPDATE schema_meta SET version = 23 WHERE id = 1`).Error; err != nil {
		t.Fatal(err)
	}

	if err := migrate(st.db, "platform-test"); err != nil {
		t.Fatalf("v23 -> v24 migrate 失败: %v", err)
	}
	if !tableExists(st.db, "tenants") || !tableExists(st.db, "apps") {
		t.Fatal("升级后应存在 tenants 与 apps 表")
	}
	var version int
	if err := st.db.Raw(`SELECT version FROM schema_meta WHERE id = 1`).Scan(&version).Error; err != nil || version != schemaVersion {
		t.Fatalf("schema_meta.version = %d, err=%v, want %d", version, err, schemaVersion)
	}
	for _, tbl := range []string{"platform_sessions", "platform_runs", "platform_session_events"} {
		if !tableExists(st.db, tbl) {
			t.Fatalf("升级后应存在 %s 表", tbl)
		}
	}

	// seed 幂等：第一次写入，第二次不覆盖已有名称/描述，也不报错。
	if err := st.EnsurePlatformDefaults("default", "good-review"); err != nil {
		t.Fatalf("首次 seed 失败: %v", err)
	}
	if err := st.EnsurePlatformDefaults("default", "good-review"); err != nil {
		t.Fatalf("重复 seed 失败: %v", err)
	}
	if err := st.db.Exec(`UPDATE tenants SET name = '自定义租户' WHERE id = 'default'`).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.EnsurePlatformDefaults("default", "good-review"); err != nil {
		t.Fatal(err)
	}

	tenant, ok, err := st.GetPlatformTenant("default")
	if err != nil || !ok || tenant.Name != "自定义租户" || tenant.Status != "active" {
		t.Fatalf("GetPlatformTenant = %+v ok=%v err=%v", tenant, ok, err)
	}
	app, ok, err := st.GetPlatformApp("default", "good-review")
	if err != nil || !ok || app.TenantID != "default" || app.Status != "active" {
		t.Fatalf("GetPlatformApp = %+v ok=%v err=%v", app, ok, err)
	}
	if _, ok, err := st.GetPlatformApp("other", "good-review"); err != nil || ok {
		t.Fatalf("跨租户不应查到同名 App: ok=%v err=%v", ok, err)
	}
	if err := st.EnsurePlatformDefaults("", "app"); err == nil {
		t.Fatal("空 tenantID 应拒绝")
	}
}
