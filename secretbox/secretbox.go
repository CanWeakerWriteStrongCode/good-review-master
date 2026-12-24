// Package secretbox 提供项目凭据落库前的对称加密（AES-256-GCM）。
//
// 加密结果带版本前缀 enc:v1:，未带前缀的历史明文值在 Decrypt 时原样透传，
// 便于平滑升级已有 projects.knowledge 中的凭据。
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Prefix 密文前缀，格式为 enc:v1:<base64url(nonce+ciphertext)>。
const Prefix = "enc:v1:"

const keyDomain = "good-review/secretbox/aes-256-gcm/v1\x00"

// DeriveKey 从口令/密钥字符串派生 32 字节 AES 密钥（SHA-256 域分隔）。
// 接受任意非空随机串（例如 openssl rand -hex 32 的输出）。
func DeriveKey(passphrase string) []byte {
	sum := sha256.Sum256([]byte(keyDomain + passphrase))
	key := make([]byte, len(sum))
	copy(key, sum[:])
	return key
}

// IsEncrypted 判断字符串是否已是本包加密的密文。
func IsEncrypted(value string) bool {
	return strings.HasPrefix(value, Prefix)
}

// Encrypt 用 AES-256-GCM 加密明文并返回带 enc:v1: 前缀的字符串；空串原样返回空串。
func Encrypt(key []byte, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	gcm, err := newGCM(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("生成加密随机数失败：%w", err)
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return Prefix + base64.RawStdEncoding.EncodeToString(sealed), nil
}

// Decrypt 解密 enc:v1: 密文；非密文（历史明文）原样返回。
func Decrypt(key []byte, value string) (string, error) {
	if value == "" || !IsEncrypted(value) {
		return value, nil
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(value, Prefix))
	if err != nil {
		return "", errors.New("凭据密文编码损坏")
	}
	gcm, err := newGCM(key)
	if err != nil {
		return "", err
	}
	if len(raw) <= gcm.NonceSize() {
		return "", errors.New("凭据密文长度不合法")
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return "", errors.New("凭据解密失败（credential_encryption_key / jwt_secret 可能已变更）")
	}
	return string(plain), nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, errors.New("加密密钥必须为 32 字节")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
