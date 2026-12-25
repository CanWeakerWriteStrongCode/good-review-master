// Package webhook 提供平台 Webhook 订阅管理与签名投递器（HMAC 签名 + 指数退避重试）。
package webhook

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"good-review-master/platform/secret"
	"good-review-master/state"
)

// View 对外 Webhook 视图（不含 secret）。
type View struct {
	ID          string   `json:"id"`
	TenantID    string   `json:"tenant_id"`
	AppID       string   `json:"app_id"`
	URL         string   `json:"url"`
	Events      []string `json:"events"`
	Status      string   `json:"status"`
	MaxAttempts int      `json:"max_attempts"`
	CreatedAt   int64    `json:"created_at"`
}

// Created 创建结果（Secret 仅在创建时返回一次）。
type Created struct {
	Info   View   `json:"info"`
	Secret string `json:"secret"`
}

// Manager Webhook 订阅管理服务。
type Manager struct {
	store  *state.Store
	broker *secret.Broker
}

// NewManager 构造 Manager。
func NewManager(store *state.Store, broker *secret.Broker) *Manager {
	return &Manager{store: store, broker: broker}
}

// Create 创建订阅；events 为空表示订阅全部事件（等价 ["*"]）。AppID 为空表示订阅租户下所有 App。
func (m *Manager) Create(ctx context.Context, tenantID, appID, rawURL string, events []string) (Created, error) {
	return m.CreateWithOptions(ctx, tenantID, appID, rawURL, events, 0)
}

// CreateWithOptions 创建订阅并指定最大尝试次数（maxAttempts 范围 0..16，0 表示默认 1+重试次数）。
func (m *Manager) CreateWithOptions(ctx context.Context, tenantID, appID, rawURL string, events []string, maxAttempts int) (Created, error) {
	if maxAttempts < 0 || maxAttempts > 16 {
		return Created{}, errors.New("webhook max_attempts 必须在 0-16 之间（0 = 默认）")
	}
	tenantID, appID, rawURL = strings.TrimSpace(tenantID), strings.TrimSpace(appID), strings.TrimSpace(rawURL)
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Created{}, errors.New("webhook url 必须是合法的 http(s) 地址")
	}
	cleanEvents := cleanStringList(events)
	if len(cleanEvents) == 0 {
		cleanEvents = []string{"*"}
	}
	var sb [24]byte
	if _, err := rand.Read(sb[:]); err != nil {
		return Created{}, err
	}
	secretPlain := "whsec_" + hex.EncodeToString(sb[:])
	enc, err := m.broker.EncryptJSON(secretPlain)
	if err != nil {
		return Created{}, err
	}
	var ib [8]byte
	_, _ = rand.Read(ib[:])
	row, err := m.store.CreatePlatformWebhook(ctx, state.PlatformWebhook{
		ID:              "wh_" + hex.EncodeToString(ib[:]),
		TenantID:        tenantID,
		AppID:           appID,
		URL:             rawURL,
		SecretEncrypted: enc,
		EventsJSON:      string(mustJSON(cleanEvents)),
		MaxAttempts:     maxAttempts,
	})
	if err != nil {
		return Created{}, err
	}
	return Created{Info: toView(row, cleanEvents), Secret: secretPlain}, nil
}

// List 列出订阅（不含 secret）。
func (m *Manager) List(ctx context.Context, tenantID, appID string) ([]View, error) {
	rows, err := m.store.ListPlatformWebhooks(ctx, tenantID, appID, "")
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(rows))
	for _, r := range rows {
		out = append(out, toView(r, decodeList(r.EventsJSON)))
	}
	return out, nil
}

// Delete 删除订阅（幂等）。
func (m *Manager) Delete(ctx context.Context, tenantID, id string) error {
	return m.store.DeletePlatformWebhook(ctx, tenantID, id)
}

func toView(r state.PlatformWebhook, events []string) View {
	return View{ID: r.ID, TenantID: r.TenantID, AppID: r.AppID, URL: r.URL, Events: events, Status: r.Status, MaxAttempts: r.MaxAttempts, CreatedAt: r.CreatedAt}
}

func cleanStringList(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func decodeList(raw string) []string {
	var out []string
	_ = json.Unmarshal([]byte(raw), &out)
	if out == nil {
		return []string{}
	}
	return out
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("[]")
	}
	return b
}
