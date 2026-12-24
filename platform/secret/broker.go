// Package secret 提供平台级凭据加密与短期令牌签发（Secret Broker 雏形）。
//
// 底层复用 secretbox（AES-256-GCM）与 HMAC-SHA256；后续接入 KMS/OpenBao 时只替换本包实现。
package secret

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"good-review-master/secretbox"
)

// Broker 凭据加密与令牌签名器。
type Broker struct {
	key     []byte // 32B AES key
	hmacKey []byte // HMAC key
}

// New 构造 Broker；passphrase 为密钥口令（如 credential_encryption_key / jwt_secret）。
func New(passphrase string) (*Broker, error) {
	passphrase = strings.TrimSpace(passphrase)
	if passphrase == "" {
		return nil, errors.New("secret broker: 口令不能为空")
	}
	mac := sha256.Sum256([]byte("platform-secret-broker-hmac|" + passphrase))
	return &Broker{key: secretbox.DeriveKey(passphrase), hmacKey: mac[:]}, nil
}

// HMACKeyFor 派生一个用途隔离的 HMAC 密钥（domain 隔离不同令牌用途）。
func (b *Broker) HMACKeyFor(domain string) []byte {
	mac := hmac.New(sha256.New, b.hmacKey)
	_, _ = mac.Write([]byte(domain))
	return mac.Sum(nil)
}

// EncryptJSON 将任意结构加密为 enc:v1:... 字符串。
func (b *Broker) EncryptJSON(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return secretbox.Encrypt(b.key, string(raw))
}

// DecryptJSON 解密 enc:v1:... 到目标结构（非密文也兼容透传解析）。
func (b *Broker) DecryptJSON(ciphertext string, out any) error {
	plain, err := secretbox.Decrypt(b.key, ciphertext)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(plain), out)
}

// SignGitProxyToken 计算平台 Git 代理令牌签名（域名隔离 domain="platform-git"）。
// 明文串格式：platform-git|<scope>|<sourceID>|<exp>。
func (b *Broker) SignGitProxyToken(scope, sourceID string, exp int64) string {
	mac := hmac.New(sha256.New, b.hmacKey)
	_, _ = mac.Write([]byte("platform-git|" + scope + "|" + sourceID + "|" + strconv.FormatInt(exp, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyGitProxyToken 校验平台 Git 代理签名。
func (b *Broker) VerifyGitProxyToken(scope, sourceID, sig string, exp int64) bool {
	if time.Now().Unix() > exp {
		return false
	}
	want := b.SignGitProxyToken(scope, sourceID, exp)
	return hmac.Equal([]byte(strings.ToLower(strings.TrimSpace(sig))), []byte(want))
}

// EncodeExpToken 生成 <exp>.<sig> 形式令牌。
func EncodeExpToken(exp int64, sig string) string {
	return strconv.FormatInt(exp, 10) + "." + sig
}

// DecodeExpToken 解析 <exp>.<sig> 形式令牌。
func DecodeExpToken(token string) (exp int64, sig string, err error) {
	expStr, sig, found := strings.Cut(strings.TrimSpace(token), ".")
	if !found || sig == "" {
		return 0, "", errors.New("令牌格式错误")
	}
	exp, err = strconv.ParseInt(expStr, 10, 64)
	if err != nil || exp <= 0 {
		return 0, "", fmt.Errorf("令牌过期时间非法")
	}
	return exp, sig, nil
}
