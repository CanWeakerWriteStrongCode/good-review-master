package state

import (
	"context"
	"testing"

	"good-review-master/internal/testutil"
)

func TestP5外部引用查找活跃会话与群主键查询(t *testing.T) {
	ctx := context.Background()
	st, err := Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	gs, err := st.EnsureGroupSettings("ws1", "g1")
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.GetGroupSettingsByID(ctx, gs.ID)
	if err != nil || !ok || got.GroupID != "g1" {
		t.Fatalf("GetGroupSettingsByID: %+v ok=%v err=%v", got, ok, err)
	}

	r1, _, err := st.CreatePlatformSession(ctx, PlatformSession{
		ID: "sess_ext_1", SessionKey: "k1", ExternalRef: "qq:ws1:g1",
		TenantID: "default", AppID: "good-review", Status: PlatformSessionReady,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CreatePlatformSession(ctx, PlatformSession{
		ID: "sess_ext_other", SessionKey: "k_other", ExternalRef: "qq:ws1:g2",
		TenantID: "default", AppID: "good-review", Status: PlatformSessionReady,
	}); err != nil {
		t.Fatal(err)
	}
	found, ok, err := st.FindLatestActivePlatformSessionByExternalRef(ctx, "default", "qq:ws1:g1")
	if err != nil || !ok || found.ID != r1.ID {
		t.Fatalf("应找到外部引用对应活跃会话：%+v ok=%v err=%v", found, ok, err)
	}
	if _, err := st.UpdatePlatformSessionFields(ctx, r1.ID, map[string]any{"status": PlatformSessionStopped}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := st.FindLatestActivePlatformSessionByExternalRef(ctx, "default", "qq:ws1:g1"); err != nil || ok {
		t.Fatalf("stopped 会话不应视为活跃：ok=%v err=%v", ok, err)
	}

	// 串行领取 SQL 约束单测（直接走 store）
	sessID := "sess_serial_store"
	if _, _, err := st.CreatePlatformSession(ctx, PlatformSession{
		ID: sessID, SessionKey: "sk-serial", TenantID: "default", AppID: "good-review", Status: PlatformSessionReady,
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"run_s1", "run_s2"} {
		if _, _, err := st.CreatePlatformRun(ctx, PlatformRun{ID: id, SessionID: sessID, Status: PlatformRunQueued, InputJSON: `{"prompt":"x"}`}); err != nil {
			t.Fatal(err)
		}
	}
	c1, ok, err := st.ClaimNextQueuedPlatformRunIfIdle(ctx, sessID)
	if err != nil || !ok || c1.ID != "run_s1" {
		t.Fatalf("首次领取失败：%+v ok=%v err=%v", c1, ok, err)
	}
	if _, ok, err := st.ClaimNextQueuedPlatformRunIfIdle(ctx, sessID); err != nil || ok {
		t.Fatalf("有 running Run 时不应再领：ok=%v err=%v", ok, err)
	}
	if _, err := st.UpdatePlatformRunFields(ctx, "run_s1", map[string]any{"status": PlatformRunCompleted, "finished_at": 1}); err != nil {
		t.Fatal(err)
	}
	c2, ok, err := st.ClaimNextQueuedPlatformRunIfIdle(ctx, sessID)
	if err != nil || !ok || c2.ID != "run_s2" {
		t.Fatalf("终态后应领到第二个：%+v ok=%v err=%v", c2, ok, err)
	}
}
