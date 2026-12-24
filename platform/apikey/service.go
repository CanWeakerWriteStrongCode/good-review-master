// Package apikey 管理平台 API Key 的签发、哈希存储、scope 校验与吊销。
package apikey

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"good-review-master/state"
)

var (
	ErrInvalidKey   = errors.New("invalid API key")
	ErrInvalidScope = errors.New("invalid scope")
)

// AllowedScopes 平台支持的 API Key scope（"*" 表示全部权限）。
var AllowedScopes = map[string]bool{
	"*": true, "admin": true,
	"sessions:read": true, "sessions:write": true,
	"runs:write": true, "templates:read": true, "templates:write": true,
	"files:write": true, "usage:read": true, "audit:read": true,
	"apikeys:admin": true, "webhooks:write": true, "webhooks:read": true,
	"knowledge:read": true, "knowledge:write": true,
}

// View 对外展示的 API Key（不含哈希与明文）。
type View struct {
	ID         string   `json:"id"`
	TenantID   string   `json:"tenant_id"`
	AppID      string   `json:"app_id"`
	Name       string   `json:"name"`
	Prefix     string   `json:"prefix"`
	Scopes     []string `json:"scopes"`
	ExpiresAt  int64    `json:"expires_at"`
	LastUsedAt int64    `json:"last_used_at"`
	Status     string   `json:"status"`
	CreatedAt  int64    `json:"created_at"`
}

// Created 创建结果：PlainKey 只在创建响应返回一次。
type Created struct {
	Key  string `json:"key"` // 明文 API Key（仅此一次返回）
	Info View   `json:"info"`
}

// Service API Key 服务。
type Service struct{ store *state.Store }

// NewService 构造 API Key 服务。
func NewService(store *state.Store) *Service { return &Service{store: store} }

// Hash 计算明文 key 的 SHA-256 十六进制哈希。
func Hash(plain string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(plain)))
	return hex.EncodeToString(sum[:])
}

// ValidateScopes 校验 scope 列表是否都在已知集合内；空列表默认给最小只读权限。
func ValidateScopes(scopes []string) ([]string, error) {
	out := make([]string, 0, len(scopes))
	seen := make(map[string]bool)
	for _, s := range scopes {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !AllowedScopes[s] {
			return nil, errors.New(ErrInvalidScope.Error() + ": " + s)
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		out = []string{"sessions:read"}
	}
	return out, nil
}

// Create 签发新 API Key（形如 hk_<48hex>），明文只在返回值中给出。
func (s *Service) Create(ctx context.Context, tenantID, appID, name string, scopes []string, expiresInDays int) (Created, error) {
	if s.store == nil {
		return Created{}, errors.New("store not initialized")
	}
	tenantID, appID, name = strings.TrimSpace(tenantID), strings.TrimSpace(appID), strings.TrimSpace(name)
	if tenantID == "" || appID == "" || name == "" {
		return Created{}, errors.New("tenant_id、app_id、name 不能为空")
	}
	cleanScopes, err := ValidateScopes(scopes)
	if err != nil {
		return Created{}, err
	}
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return Created{}, err
	}
	plain := "hk_" + hex.EncodeToString(b[:])
	var expiresAt int64
	if expiresInDays > 0 {
		expiresAt = time.Now().Add(time.Duration(expiresInDays) * 24 * time.Hour).Unix()
	}
	var idb [8]byte
	_, _ = rand.Read(idb[:])
	row, err := s.store.CreatePlatformAPIKey(ctx, state.PlatformAPIKey{
		ID:         "key_" + hex.EncodeToString(idb[:]),
		TenantID:   tenantID,
		AppID:      appID,
		Name:       name,
		KeyHash:    Hash(plain),
		Prefix:     plain[:11],
		ScopesJSON: string(mustJSON(cleanScopes)),
		ExpiresAt:  expiresAt,
	})
	if err != nil {
		return Created{}, err
	}
	return Created{Key: plain, Info: toView(row, cleanScopes)}, nil
}

// List 列出 API Key（不含哈希/明文）。
func (s *Service) List(ctx context.Context, tenantID, appID string) ([]View, error) {
	rows, err := s.store.ListPlatformAPIKeys(ctx, tenantID, appID)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(rows))
	for _, r := range rows {
		out = append(out, toView(r, decodeScopes(r.ScopesJSON)))
	}
	return out, nil
}

// Revoke 吊销 API Key。
func (s *Service) Revoke(ctx context.Context, tenantID, id string) error {
	return s.store.RevokePlatformAPIKey(ctx, tenantID, id)
}

// Authenticate 校验 API Key 明文，返回所属记录与 scopes（并异步更新 last_used_at）。
func (s *Service) Authenticate(ctx context.Context, plain string) (state.PlatformAPIKey, []string, error) {
	if s.store == nil || !strings.HasPrefix(strings.TrimSpace(plain), "hk_") {
		return state.PlatformAPIKey{}, nil, ErrInvalidKey
	}
	row, ok, err := s.store.GetPlatformAPIKeyByHash(ctx, Hash(plain))
	if err != nil || !ok {
		return state.PlatformAPIKey{}, nil, ErrInvalidKey
	}
	if row.Status != "active" {
		return state.PlatformAPIKey{}, nil, ErrInvalidKey
	}
	if row.ExpiresAt > 0 && time.Now().Unix() > row.ExpiresAt {
		return state.PlatformAPIKey{}, nil, ErrInvalidKey
	}
	go func() { _ = s.store.TouchPlatformAPIKeyUsed(context.Background(), row.ID) }()
	return row, decodeScopes(row.ScopesJSON), nil
}

// HasScope 判断 scopes 是否包含所需权限。
func HasScope(scopes []string, required string) bool {
	for _, s := range scopes {
		if s == "*" || s == "admin" || s == required {
			return true
		}
	}
	return false
}

func toView(r state.PlatformAPIKey, scopes []string) View {
	return View{
		ID: r.ID, TenantID: r.TenantID, AppID: r.AppID, Name: r.Name, Prefix: r.Prefix,
		Scopes: scopes, ExpiresAt: r.ExpiresAt, LastUsedAt: r.LastUsedAt, Status: r.Status, CreatedAt: r.CreatedAt,
	}
}

func decodeScopes(raw string) []string {
	var out []string
	_ = jsonUnmarshal([]byte(raw), &out)
	return out
}
