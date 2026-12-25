package knowledge

import (
	"strings"
	"testing"
)

func TestP5代理日志与审计脱敏(t *testing.T) {
	pem := "-----BEGIN OPENSSH PRIVATE KEY-----\nABC123SECRETKEYBODY\n-----END OPENSSH PRIVATE KEY-----"
	raw := "fatal: unable to access 'https://user:superSecretToken123@example.com/repo.git/': access_token=abcdef123456; " +
		"Authorization: Bearer pst_AbCdEf.123456Sig hk_0123456789abcdef0123456789abcdef123456; " + pem
	clean := ScrubProxyLogError(raw)
	for _, secret := range []string{"superSecretToken123", "abcdef123456", "pst_AbCdEf", "123456Sig", "hk_0123456789abcdef", "ABC123SECRETKEYBODY", "BEGIN OPENSSH PRIVATE KEY"} {
		if strings.Contains(clean, secret) {
			t.Fatalf("脱敏后仍包含敏感片段 %q：%s", secret, clean)
		}
	}
	if !strings.Contains(clean, "https://***@example.com") || !strings.Contains(clean, "access_token=***") {
		t.Fatalf("脱敏占位符不符合预期：%s", clean)
	}
}
