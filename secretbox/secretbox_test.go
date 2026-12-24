package secretbox

import (
	"strings"
	"testing"
)

func TestEncryptDecryptRoundTrip(t *testing.T) {
	key := DeriveKey("test-secret-passphrase")
	secret := "LTAI-test-secret-key-中文-123"
	cipherText, err := Encrypt(key, secret)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if !IsEncrypted(cipherText) || strings.Contains(cipherText, secret) {
		t.Fatalf("密文格式不对或泄露明文：%q", cipherText)
	}
	again, err := Encrypt(key, secret)
	if err != nil || again == cipherText {
		t.Fatalf("相同明文两次加密应产生不同随机密文：%q vs %q (%v)", cipherText, again, err)
	}
	plain, err := Decrypt(key, cipherText)
	if err != nil || plain != secret {
		t.Fatalf("Decrypt 往返不一致：%q, %v", plain, err)
	}
	// 历史明文透传
	legacy, err := Decrypt(key, "plain-value")
	if err != nil || legacy != "plain-value" {
		t.Fatalf("历史明文应透传：%q, %v", legacy, err)
	}
	// 错误密钥解密失败且不泄露密文细节
	if _, err := Decrypt(DeriveKey("other-key"), cipherText); err == nil || strings.Contains(err.Error(), cipherText) {
		t.Fatalf("错误密钥应返回脱敏错误，实际：%v", err)
	}
	empty, err := Encrypt(key, "")
	if err != nil || empty != "" {
		t.Fatalf("空串应保持空：%q %v", empty, err)
	}
}
