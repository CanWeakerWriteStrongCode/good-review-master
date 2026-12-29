package session

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// SandboxInternalTokenTTL 沙箱会话内部令牌（pst_，含 MCP）的初始有效期；长期运行沙箱通过 runs/claim 自动换发续期。
const SandboxInternalTokenTTL = 72 * time.Hour

// IssueInternalToken 签发绑定平台会话 ID 与过期时间的短期内部回调令牌（pst_ 前缀）。
// 沙箱内插件用它回调控制面 /internal/platform/*，无需注入全局 harness_token。
func (s *Service) IssueInternalToken(sessionID string, ttl time.Duration) string {
	if ttl == 0 {
		ttl = 24 * time.Hour
	}
	exp := time.Now().Add(ttl).Unix()
	payload := sessionID + "." + strconv.FormatInt(exp, 10)
	enc := base64.RawURLEncoding.EncodeToString([]byte(payload))
	return "pst_" + enc + "." + s.signInternalPayload(payload)
}

// VerifyInternalToken 校验短期内部令牌，并确认其绑定的 session_id 与请求一致。
func (s *Service) VerifyInternalToken(token, expectedSessionID string) bool {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, "pst_") {
		return false
	}
	enc, sig, ok := strings.Cut(strings.TrimPrefix(token, "pst_"), ".")
	if !ok || sig == "" {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return false
	}
	payload := string(raw)
	gotSession, expStr, ok := strings.Cut(payload, ".")
	if !ok || gotSession != expectedSessionID {
		return false
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return false
	}
	want := s.signInternalPayload(payload)
	return hmac.Equal([]byte(strings.ToLower(sig)), []byte(want))
}

// SessionIDFromInternalToken 从未验证的 pst_ 令牌里提取绑定的 session_id（仅用于先找到会话，随后必须再调 VerifyInternalToken 验签）。
func (s *Service) SessionIDFromInternalToken(token string) (string, bool) {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, "pst_") {
		return "", false
	}
	enc, _, ok := strings.Cut(strings.TrimPrefix(token, "pst_"), ".")
	if !ok || enc == "" {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return "", false
	}
	gotSession, _, ok := strings.Cut(string(raw), ".")
	if !ok || strings.TrimSpace(gotSession) == "" {
		return "", false
	}
	return gotSession, true
}

// ExpiresAtFromInternalToken 解析内部短期令牌中的过期时间（Unix 秒）；调用方需自行先做身份校验。
func ExpiresAtFromInternalToken(token string) (int64, bool) {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, "pst_") {
		return 0, false
	}
	enc, _, ok := strings.Cut(strings.TrimPrefix(token, "pst_"), ".")
	if !ok || enc == "" {
		return 0, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return 0, false
	}
	_, expStr, ok := strings.Cut(string(raw), ".")
	if !ok {
		return 0, false
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil {
		return 0, false
	}
	return exp, true
}

func (s *Service) signInternalPayload(payload string) string {
	var key []byte
	if s.broker != nil {
		key = s.broker.HMACKeyFor("platform-internal-token")
	} else {
		sum := sha256.Sum256([]byte("platform-internal-fallback|" + s.defaultTenant))
		key = sum[:]
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("platform-internal-token|" + payload))
	return hex.EncodeToString(mac.Sum(nil))
}
