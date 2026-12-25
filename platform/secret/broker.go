// Package secret 提供平台级凭据加密与短期令牌签发（Secret Broker）。
//
// 底层复用 secretbox（AES-256-GCM）与 HMAC-SHA256；支持多版本密钥（kid）平滑轮换：
//   - 新密文格式：enc:v1:<kid>.<base64url(nonce+ct)>（保留 enc:v1: 前缀兼容 IsEncrypted 判断）；
//   - 旧格式 enc:v1:<base64url> 不带 kid，解密时自动依次尝试主密钥与历史密钥；
//   - Rotate 可将知识源与 Webhook 的存量密文统一重加密为当前活跃主密钥。
package secret

import (
	"context"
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
	"good-review-master/state"
)

// Broker 凭据加密与令牌签名器。
type Broker struct {
	keys      map[string][]byte // kid -> 32B AES key
	activeKid string
	hmacKey   []byte // HMAC key（跟随当前活跃主口令派生）
}

// kidForPassphrase 由口令派生确定性的 8 位十六进制 key ID（不含口令本身，只作为密文路由标签）。
func kidForPassphrase(passphrase string) string {
	sum := sha256.Sum256([]byte("platform-secret-broker-kid/v1|" + passphrase))
	return hex.EncodeToString(sum[:4])
}

// New 构造 Broker；passphrase 为密钥口令（如 credential_encryption_key / jwt_secret）。
func New(passphrase string) (*Broker, error) {
	return NewWithPrevious(passphrase, nil)
}

// NewWithPrevious 构造带历史口令的 Broker：previous 中的口令仅用于解密与轮换，新加密始终使用主口令。
func NewWithPrevious(passphrase string, previous []string) (*Broker, error) {
	passphrase = strings.TrimSpace(passphrase)
	if passphrase == "" {
		return nil, errors.New("secret broker: 口令不能为空")
	}
	mac := sha256.Sum256([]byte("platform-secret-broker-hmac|" + passphrase))
	activeKid := kidForPassphrase(passphrase)
	keys := map[string][]byte{activeKid: secretbox.DeriveKey(passphrase)}
	for _, p := range previous {
		p = strings.TrimSpace(p)
		if p == "" || p == passphrase {
			continue
		}
		keys[kidForPassphrase(p)] = secretbox.DeriveKey(p)
	}
	return &Broker{keys: keys, activeKid: activeKid, hmacKey: mac[:]}, nil
}

// ActiveKeyID 返回当前活跃加密密钥的 kid。
func (b *Broker) ActiveKeyID() string { return b.activeKid }

// IsCurrentEnvelope 判断密文是否已由当前活跃密钥加密（无需再轮换）。
func (b *Broker) IsCurrentEnvelope(ciphertext string) bool {
	body, ok := strings.CutPrefix(ciphertext, secretbox.Prefix)
	if !ok {
		return false
	}
	kid, _, hasKid := strings.Cut(body, ".")
	return hasKid && kid == b.activeKid
}

// HMACKeyFor 派生一个用途隔离的 HMAC 密钥（domain 隔离不同令牌用途）。
func (b *Broker) HMACKeyFor(domain string) []byte {
	mac := hmac.New(sha256.New, b.hmacKey)
	_, _ = mac.Write([]byte(domain))
	return mac.Sum(nil)
}

// EncryptJSON 将任意结构用当前活跃密钥加密为 enc:v1:<kid>.<base64url> 字符串。
func (b *Broker) EncryptJSON(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	sealed, err := secretbox.Encrypt(b.keys[b.activeKid], string(raw))
	if err != nil {
		return "", err
	}
	return secretbox.Prefix + b.activeKid + "." + strings.TrimPrefix(sealed, secretbox.Prefix), nil
}

// DecryptJSON 解密 JSON 密文：带 kid 的密文按 kid 选密钥；旧 enc:v1: 密文依次尝试全部已配置密钥。
func (b *Broker) DecryptJSON(ciphertext string, out any) error {
	if ciphertext == "" || !secretbox.IsEncrypted(ciphertext) {
		return json.Unmarshal([]byte(ciphertext), out)
	}
	body := strings.TrimPrefix(ciphertext, secretbox.Prefix)
	if kid, b64, hasKid := strings.Cut(body, "."); hasKid {
		key, ok := b.keys[kid]
		if !ok {
			return fmt.Errorf("未知加密密钥版本 kid=%s（请在 platform.previous_secret_keys 配置对应历史口令）", kid)
		}
		plain, err := secretbox.Decrypt(key, secretbox.Prefix+b64)
		if err != nil {
			return err
		}
		return json.Unmarshal([]byte(plain), out)
	}
	// 旧格式无 kid：先试活跃密钥再试历史密钥
	var firstErr error
	tryKeys := [][]byte{b.keys[b.activeKid]}
	for k, key := range b.keys {
		if k != b.activeKid {
			tryKeys = append(tryKeys, key)
		}
	}
	for _, key := range tryKeys {
		plain, err := secretbox.Decrypt(key, ciphertext)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		return json.Unmarshal([]byte(plain), out)
	}
	return firstErr
}

// RotationReport 一次密文轮换的统计结果。
type RotationReport struct {
	ActiveKeyID    string   `json:"active_key_id"`
	Scanned        int      `json:"scanned"`
	Rotated        int      `json:"rotated"`
	AlreadyCurrent int      `json:"already_current"`
	Failures       []string `json:"failures,omitempty"`
}

// RotateStore 把知识源与 Webhook 表中非当前活跃密钥加密的密文重加密为新密文。
// 单行失败不中断整批，失败明细记入 Failures（只记录资源类型与 ID，不含密文或明文）。
func (b *Broker) RotateStore(ctx context.Context, store *state.Store) (RotationReport, error) {
	rep := RotationReport{ActiveKeyID: b.activeKid, Failures: []string{}}
	if store == nil {
		return rep, errors.New("secret rotate: store 不能为空")
	}

	ksRows, err := store.ListAllPlatformKnowledgeSourceSecrets(ctx)
	if err != nil {
		return rep, err
	}
	for _, row := range ksRows {
		rep.Scanned++
		if b.IsCurrentEnvelope(row.ConfigEncrypted) {
			rep.AlreadyCurrent++
			continue
		}
		newEnc, err := b.rewrap(row.ConfigEncrypted)
		if err != nil {
			rep.Failures = append(rep.Failures, "knowledge_source:"+row.ID)
			continue
		}
		if err := store.UpdatePlatformKnowledgeSourceSecret(ctx, row.ID, newEnc); err != nil {
			rep.Failures = append(rep.Failures, "knowledge_source:"+row.ID)
			continue
		}
		rep.Rotated++
	}

	whRows, err := store.ListAllPlatformWebhookSecrets(ctx)
	if err != nil {
		return rep, err
	}
	for _, row := range whRows {
		rep.Scanned++
		if b.IsCurrentEnvelope(row.SecretEncrypted) {
			rep.AlreadyCurrent++
			continue
		}
		newEnc, err := b.rewrap(row.SecretEncrypted)
		if err != nil {
			rep.Failures = append(rep.Failures, "webhook:"+row.ID)
			continue
		}
		if err := store.UpdatePlatformWebhookSecret(ctx, row.ID, newEnc); err != nil {
			rep.Failures = append(rep.Failures, "webhook:"+row.ID)
			continue
		}
		rep.Rotated++
	}
	return rep, nil
}

func (b *Broker) rewrap(ciphertext string) (string, error) {
	var plainValue any
	if err := b.DecryptJSON(ciphertext, &plainValue); err != nil {
		return "", err
	}
	return b.EncryptJSON(plainValue)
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
