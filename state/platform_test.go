package state

import (
	"context"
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

// Test平台表v31加自增主键迁移 旧结构（id 是 TEXT 业务键）原地改成 session_id + 自增主键 id，数据保留。
func Test平台表v31加自增主键迁移(t *testing.T) {
	cfg := testutil.Database(t)
	st, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	if err := st.db.Exec(`DROP TABLE platform_sessions`).Error; err != nil {
		t.Fatalf("DROP platform_sessions: %v", err)
	}
	if err := st.db.Exec(`CREATE TABLE platform_sessions (
		id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, app_id TEXT NOT NULL, session_key TEXT NOT NULL,
		external_ref TEXT NOT NULL DEFAULT '', template_id TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'creating', sandbox_id TEXT NOT NULL DEFAULT '',
		workspace_dir TEXT NOT NULL DEFAULT '', harness_session_id TEXT NOT NULL DEFAULT '',
		metadata_json TEXT NOT NULL DEFAULT '{}', created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL)`).Error; err != nil {
		t.Fatalf("建旧表: %v", err)
	}
	if err := st.db.Exec(`INSERT INTO platform_sessions (id, tenant_id, app_id, session_key, status, created_at, updated_at)
		VALUES ('sess_old', 't1', 'a1', 'sk1', 'ready', 1, 1)`).Error; err != nil {
		t.Fatalf("写旧数据: %v", err)
	}
	if err := st.db.Exec(`UPDATE schema_meta SET version = 30 WHERE id = 1`).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrate(st.db, "platform-v31-test"); err != nil {
		t.Fatalf("v30 -> v31 migrate 失败: %v", err)
	}

	row, ok, err := st.GetPlatformSession(context.Background(), "sess_old")
	if err != nil || !ok || row.ID != "sess_old" || row.SessionKey != "sk1" {
		t.Fatalf("迁移后旧数据应保留并可读：%+v ok=%v err=%v", row, ok, err)
	}
	var rowID int64
	var sessionID string
	if err := st.db.Raw(`SELECT id, session_id FROM platform_sessions WHERE session_id = 'sess_old'`).Row().Scan(&rowID, &sessionID); err != nil {
		t.Fatalf("查询迁移后行: %v", err)
	}
	if rowID <= 0 || sessionID != "sess_old" {
		t.Fatalf("应有自增 id 与 session_id：id=%d session_id=%q", rowID, sessionID)
	}
	if _, _, err := st.CreatePlatformSession(context.Background(), PlatformSession{
		ID: "sess_new", TenantID: "t1", AppID: "a1", SessionKey: "sk2", Status: PlatformSessionCreating,
	}); err != nil {
		t.Fatalf("迁移后新建会话失败：%v", err)
	}
	var newRowID int64
	if err := st.db.Raw(`SELECT id FROM platform_sessions WHERE session_id = 'sess_new'`).Scan(&newRowID).Error; err != nil || newRowID <= rowID {
		t.Fatalf("新行自增 id 应大于旧行：new=%d old=%d err=%v", newRowID, rowID, err)
	}
}
