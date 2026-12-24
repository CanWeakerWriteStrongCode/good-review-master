package secret

import (
	"testing"
	"time"
)

func TestBroker加密与Git代理令牌(t *testing.T) {
	b, err := New("broker-pass-1")
	if err != nil {
		t.Fatal(err)
	}
	enc, err := b.EncryptJSON(map[string]any{"token": "secret-token", "n": 1})
	if err != nil || len(enc) == 0 || enc[:7] != "enc:v1:" {
		t.Fatalf("EncryptJSON = %q err=%v", enc, err)
	}
	var dec map[string]any
	if err := b.DecryptJSON(enc, &dec); err != nil || dec["token"] != "secret-token" {
		t.Fatalf("DecryptJSON = %v err=%v", dec, err)
	}
	b2, _ := New("other-pass")
	if err := b2.DecryptJSON(enc, &dec); err == nil {
		t.Fatal("错误口令不应解密成功")
	}

	exp := time.Now().Add(time.Hour).Unix()
	sig := b.SignGitProxyToken("psess~sess_1", "ks_1", exp)
	if !b.VerifyGitProxyToken("psess~sess_1", "ks_1", sig, exp) {
		t.Fatal("正确签名应通过校验")
	}
	if b.VerifyGitProxyToken("psess~sess_2", "ks_1", sig, exp) {
		t.Fatal("换 session 后签名必须失效")
	}
	if b.VerifyGitProxyToken("psess~sess_1", "ks_2", sig, exp) {
		t.Fatal("换知识源后签名必须失效")
	}
	e2, sig2, err := DecodeExpToken(EncodeExpToken(exp, sig))
	if err != nil || e2 != exp || sig2 != sig {
		t.Fatalf("Encode/DecodeExpToken 不一致: %d %s %v", e2, sig2, err)
	}
}
