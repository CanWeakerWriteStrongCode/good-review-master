package knowledge

import (
	"regexp"
	"strings"
)

var (
	proxyLogUserInfoRe = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/@\s]+@`)
	proxyLogTokenKVRe  = regexp.MustCompile(`(?i)(access_token|private_token|token|api_key|password)=([^&\s]+)`)
	proxyLogBearerRe   = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]+`)
	proxyLogPEMBlockRe = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	proxyLogPSTTokenRe = regexp.MustCompile(`\bpst_[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
	proxyLogAPIKeyRe   = regexp.MustCompile(`\bhk_[a-f0-9]{24,}\b`)
)

// ScrubProxyLogError 清洗写入日志与审计表的代理错误信息，避免上游 stderr 或 URL 里的 token/密码/私钥外泄。
func ScrubProxyLogError(msg string) string {
	if msg == "" {
		return ""
	}
	msg = proxyLogPEMBlockRe.ReplaceAllString(msg, "[REDACTED PRIVATE KEY]")
	msg = proxyLogUserInfoRe.ReplaceAllString(msg, "${1}***@")
	msg = proxyLogTokenKVRe.ReplaceAllString(msg, "${1}=***")
	msg = proxyLogBearerRe.ReplaceAllString(msg, "${1}***")
	msg = proxyLogPSTTokenRe.ReplaceAllString(msg, "pst_***")
	msg = proxyLogAPIKeyRe.ReplaceAllString(msg, "hk_***")
	msg = strings.TrimSpace(msg)
	if len(msg) > 512 {
		msg = msg[:512] + "..."
	}
	return msg
}
