package state

import (
	"strings"
	"testing"

	"good-review-master/conversation"
	"good-review-master/internal/testutil"
)

// 旧库（v20，缺少 message_images）启动时应原地补齐新表/索引并推进版本号，原数据保留。
func TestSchema从旧版本原地升级(t *testing.T) {
	cfg := testutil.Database(t)
	st, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	st.Scope("ws1").SaveMessage(conversation.Message{
		GroupID: "g1", MessageID: "m1", UserID: "u1", Content: "保留的消息", Time: 100,
	})
	if err := st.SetHarnessSession("ws1", "g1", "old-session"); err != nil {
		t.Fatalf("SetHarnessSession: %v", err)
	}
	// 模拟 v20 旧结构：删掉 v21 新增的表，版本号退回 20。
	if err := st.db.Exec(`DROP TABLE message_images`).Error; err != nil {
		t.Fatalf("DROP TABLE message_images: %v", err)
	}
	if err := st.db.Exec(`UPDATE schema_meta SET version = 20 WHERE id = 1`).Error; err != nil {
		t.Fatalf("回退版本号: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	upgraded, err := Open(cfg)
	if err != nil {
		t.Fatalf("旧库原地升级失败：%v", err)
	}
	defer func() { _ = upgraded.Close() }()

	if !tableExists(upgraded.db, "message_images") {
		t.Fatal("升级后缺少 message_images 表")
	}
	var version int
	if err := upgraded.db.Raw(`SELECT version FROM schema_meta WHERE id = 1`).Scan(&version).Error; err != nil {
		t.Fatal(err)
	}
	if version != schemaVersion {
		t.Fatalf("schema_meta.version = %d, want %d", version, schemaVersion)
	}
	for _, idx := range []string{"idx_message_images_group", "idx_message_images_sha"} {
		var exists bool
		if err := upgraded.db.Raw(`SELECT EXISTS (
			SELECT 1 FROM pg_indexes WHERE schemaname = current_schema() AND indexname = ?
		)`, idx).Scan(&exists).Error; err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Fatalf("升级后缺少索引 %s", idx)
		}
	}
	var messages int64
	if err := upgraded.db.Raw(`SELECT COUNT(*) FROM messages`).Scan(&messages).Error; err != nil {
		t.Fatal(err)
	}
	if messages != 1 {
		t.Fatalf("升级不应丢数据：messages=%d", messages)
	}
	// v22 升级一次性清空旧工作区布局的根会话映射，群配置行本身保留。
	if row, ok, err := upgraded.GroupSettingsOf("ws1", "g1"); err != nil || !ok || row.HarnessSessionID != "" {
		t.Fatalf("升级后应清空旧 harness_session_id 且保留群配置：%+v, ok=%v, err=%v", row, ok, err)
	}
	// 升级出的新表可正常读写。
	if _, err := upgraded.UpsertMessageImage(MessageImage{
		WorkspaceID: "ws1", GroupID: "g1", MessageID: "m1", AssetIndex: 0,
		URL: "https://example.com/a.png", FileName: "a.png",
	}); err != nil {
		t.Fatalf("升级后写入 message_images 失败：%v", err)
	}
}

func TestSchema拒绝无法原地升级的版本(t *testing.T) {
	cfg := testutil.Database(t)
	st, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	// 版本高于当前程序：旧程序不认识新结构，必须拒绝。
	if err := st.db.Exec(`UPDATE schema_meta SET version = ? WHERE id = 1`, schemaVersion+1).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := Open(cfg); err == nil || !strings.Contains(err.Error(), "高于当前程序") {
		t.Fatalf("高于当前版本应拒绝启动，err=%v", err)
	}

	// 低于最低可升级版本：没有可靠的列定义，仍要求重建。
	if err := st.db.Exec(`UPDATE schema_meta SET version = ? WHERE id = 1`, minUpgradeVersion-1).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := Open(cfg); err == nil || !strings.Contains(err.Error(), "不支持从该版本原地升级") {
		t.Fatalf("过旧版本应拒绝升级，err=%v", err)
	}
}
