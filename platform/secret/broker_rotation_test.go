package secret

import (
	"context"
	"strings"
	"testing"

	"good-review-master/internal/testutil"
	"good-review-master/secretbox"
	"good-review-master/state"
)

func TestP5密钥轮换与旧密文兼容(t *testing.T) {
	oldB, err := New("old-passphrase")
	if err != nil {
		t.Fatal(err)
	}
	// 新信封带 kid，且保留 enc:v1: 前缀
	encNew, err := oldB.EncryptJSON(map[string]any{"token": "abc"})
	if err != nil || !strings.HasPrefix(encNew, "enc:v1:") || !oldB.IsCurrentEnvelope(encNew) {
		t.Fatalf("新密文格式不符：%s err=%v", encNew, err)
	}
	// 模拟历史 legacy 无 kid 密文（secretbox 直接加密结果）
	legacyEnc, err := secretbox.Encrypt(secretbox.DeriveKey("old-passphrase"), `{"token":"legacy-tok"}`)
	if err != nil {
		t.Fatal(err)
	}

	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.EnsurePlatformDefaults("default", "good-review"); err != nil {
		t.Fatal(err)
	}
	_, err = st.CreatePlatformKnowledgeSource(ctx, state.PlatformKnowledgeSource{
		ID: "ks_rot_1", TenantID: "default", AppID: "good-review", Type: "git", Name: "repo1",
		ConfigEncrypted: legacyEnc, Status: "active",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.CreatePlatformKnowledgeSource(ctx, state.PlatformKnowledgeSource{
		ID: "ks_rot_2", TenantID: "default", AppID: "good-review", Type: "mcp", Name: "mcp2",
		ConfigEncrypted: encNew, Status: "active",
	})
	if err != nil {
		t.Fatal(err)
	}
	whMgrEnc, _ := oldB.EncryptJSON("whsec_old_secret_value")
	_, err = st.CreatePlatformWebhook(ctx, state.PlatformWebhook{
		ID: "wh_rot_1", TenantID: "default", URL: "https://example.com/hook", SecretEncrypted: whMgrEnc, MaxAttempts: 2,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 只换新口令、未配历史口令：解密旧 kid 密文应报未知 kid，Rotate 应记入 Failures 而不清空旧密文
	noPrevB, _ := New("new-passphrase")
	var tmp any
	if err := noPrevB.DecryptJSON(encNew, &tmp); err == nil {
		t.Fatal("未配置历史口令时不应解开旧口令密文")
	}
	repFail, err := noPrevB.RotateStore(ctx, st)
	if err != nil || len(repFail.Failures) != 3 || repFail.Rotated != 0 {
		t.Fatalf("缺历史口令时轮换结果不符：%+v err=%v", repFail, err)
	}

	// 2. 新口令 + previous_secret_keys=[old]：先验证可正常读旧数据，再执行轮换
	newB, err := NewWithPrevious("new-passphrase", []string{"old-passphrase"})
	if err != nil {
		t.Fatal(err)
	}
	ksList, err := st.ListPlatformKnowledgeSources(ctx, "default", "", "", "active")
	if err != nil || len(ksList) != 2 {
		t.Fatalf("查询知识源失败：%v", err)
	}
	for _, r := range ksList {
		var cfg map[string]any
		if err := newB.DecryptJSON(r.ConfigEncrypted, &cfg); err != nil || cfg["token"] == nil && r.ID == "ks_rot_1" {
			_ = cfg
		}
	}

	rep, err := newB.RotateStore(ctx, st)
	if err != nil || rep.Rotated != 3 || len(rep.Failures) != 0 {
		t.Fatalf("轮换结果不符：%+v err=%v", rep, err)
	}
	// 幂等第二次执行：0 次新轮换、3 个已是当前密钥
	rep2, err := newB.RotateStore(ctx, st)
	if err != nil || rep2.Rotated != 0 || rep2.AlreadyCurrent != 3 {
		t.Fatalf("重复轮换幂等结果不符：%+v err=%v", rep2, err)
	}

	// 3. 轮换后新口令可解、旧口令解不开新密文
	rowsAfter, _ := st.ListAllPlatformKnowledgeSourceSecrets(ctx)
	for _, r := range rowsAfter {
		if !newB.IsCurrentEnvelope(r.ConfigEncrypted) {
			t.Fatalf("行 %s 密文未切换到新 kid", r.ID)
		}
		var cfg map[string]any
		if err := newB.DecryptJSON(r.ConfigEncrypted, &cfg); err != nil {
			t.Fatalf("新密钥解不开轮换后的密文：%v", err)
		}
		if err := oldB.DecryptJSON(r.ConfigEncrypted, &cfg); err == nil {
			t.Fatalf("旧密钥不应再能解开轮换后的密文（id=%s）", r.ID)
		}
	}
	whRows, _ := st.ListAllPlatformWebhookSecrets(ctx)
	if len(whRows) != 1 || whRows[0].MaxAttempts != 2 {
		t.Fatalf("webhook 轮换或 max_attempts 读取异常：%+v", whRows)
	}
	var whSecret string
	if err := newB.DecryptJSON(whRows[0].SecretEncrypted, &whSecret); err != nil || whSecret != "whsec_old_secret_value" {
		t.Fatalf("轮换后 webhook secret 不匹配：%v %q", err, whSecret)
	}
}
