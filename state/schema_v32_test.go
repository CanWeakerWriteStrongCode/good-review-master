package state

import (
	"context"
	"testing"

	"good-review-master/internal/testutil"
)

func TestSchemaV32字段与读写(t *testing.T) {
	st, err := Open(testutil.Database(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	var ver int
	if err := st.db.Raw(`SELECT version FROM schema_meta WHERE id = 1`).Scan(&ver).Error; err != nil || ver != 32 {
		t.Fatalf("schema version = %d err=%v，期望 32", ver, err)
	}
	ctx := context.Background()
	sess, _, err := st.CreatePlatformSession(ctx, PlatformSession{
		ID: "sess_v32", TenantID: "default", AppID: "default", SessionKey: "sk_v32",
		Status: PlatformSessionReady, WorkspaceKey: "qq_bot1_888_abcd1234",
	})
	if err != nil {
		t.Fatalf("CreatePlatformSession: %v", err)
	}
	got, ok, err := st.GetPlatformSession(ctx, sess.ID)
	if err != nil || !ok || got.WorkspaceKey != "qq_bot1_888_abcd1234" {
		t.Fatalf("读取 WorkspaceKey = %+v ok=%v err=%v", got, ok, err)
	}
	inst := PlatformSandboxInstance{
		ID: "sbx_v32", SessionID: sess.ID, Provider: "opensandbox", Status: "running", StartedAt: 100, ExpiresAt: 9999999999,
	}
	if err := st.CreatePlatformSandboxInstance(ctx, inst); err != nil {
		t.Fatalf("CreatePlatformSandboxInstance: %v", err)
	}
	gotInst, ok, err := st.GetActivePlatformSandboxForSession(ctx, sess.ID)
	if err != nil || !ok || gotInst.ExpiresAt != 9999999999 {
		t.Fatalf("读取沙箱 ExpiresAt = %+v ok=%v err=%v", gotInst, ok, err)
	}
	// 跨会话按 WorkspaceKey 查运行中实例。
	sess2, _, err := st.CreatePlatformSession(ctx, PlatformSession{
		ID: "sess_v32_2", TenantID: "default", AppID: "default", SessionKey: "sk_v32_2",
		Status: PlatformSessionReady, WorkspaceKey: "qq_bot1_888_abcd1234",
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := st.ListRunningSandboxInstancesByWorkspaceKey(ctx, "qq_bot1_888_abcd1234", sess2.ID)
	if err != nil || len(rows) != 1 || rows[0].ID != "sbx_v32" {
		t.Fatalf("按 workspace_key 查同工作区 running 实例异常: %+v err=%v", rows, err)
	}
	_ = st.MarkPlatformSandboxStopped(ctx, inst.ID, "test")
}
