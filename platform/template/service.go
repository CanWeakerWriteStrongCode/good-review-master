// Package template 实现云 Harness 平台模板/Playbook 的版本化管理与 SandboxSpec 渲染。
package template

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"good-review-master/platform/sandbox"
	"good-review-master/state"
)

var ErrNotFound = errors.New("template not found")

// Input 模板输入（同名每次创建新版本，历史版本不可变）。
type Input struct {
	TenantID     string            `json:"tenant_id,omitempty"` // 空 = 平台全局模板
	Name         string            `json:"name"`
	Image        string            `json:"image"`
	Entrypoint   []string          `json:"entrypoint"`
	Presets      map[string]any    `json:"presets"`
	Resources    map[string]string `json:"resources"` // cpu / memory
	Playbook     map[string]any    `json:"playbook"`  // 可复用任务指令/知识挂载等
	Env          map[string]string `json:"env"`
	WorkspaceDir string            `json:"workspace_dir"`
	TTLSeconds   int               `json:"ttl_seconds"`
	EgressAllow  []string          `json:"egress_allow,omitempty"` // 沙箱出站白名单（域名/FQDN通配/IP/CIDR）；空表示默认网络策略
}

// View 模板对外视图（结构化 JSON 字段而非字符串列）。
type View struct {
	ID           string            `json:"id"`
	TenantID     string            `json:"tenant_id"`
	Name         string            `json:"name"`
	Version      int               `json:"version"`
	Image        string            `json:"image"`
	Entrypoint   []string          `json:"entrypoint,omitempty"`
	Presets      map[string]any    `json:"presets,omitempty"`
	Resources    map[string]string `json:"resources,omitempty"`
	Playbook     map[string]any    `json:"playbook,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	WorkspaceDir string            `json:"workspace_dir,omitempty"`
	TTLSeconds   int               `json:"ttl_seconds,omitempty"`
	EgressAllow  []string          `json:"egress_allow,omitempty"`
	Status       string            `json:"status"`
	CreatedAt    int64             `json:"created_at"`
}

type sandboxSpecJSON struct {
	Env          map[string]string `json:"env,omitempty"`
	WorkspaceDir string            `json:"workspace_dir,omitempty"`
	TTLSeconds   int               `json:"ttl_seconds,omitempty"`
	EgressAllow  []string          `json:"egress_allow,omitempty"`
}

// Service 模板服务。
type Service struct {
	store *state.Store
}

// NewService 构造模板服务。
func NewService(store *state.Store) *Service { return &Service{store: store} }

// CreateVersion 创建模板的新版本。
func (s *Service) CreateVersion(ctx context.Context, tenantID string, in Input) (View, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Image = strings.TrimSpace(in.Image)
	if in.Name == "" || in.Image == "" {
		return View{}, errors.New("模板 name 与 image 必填")
	}
	if strings.TrimSpace(in.TenantID) != "" {
		tenantID = strings.TrimSpace(in.TenantID)
	}
	sb := sandboxSpecJSON{Env: in.Env, WorkspaceDir: in.WorkspaceDir, TTLSeconds: in.TTLSeconds, EgressAllow: cleanStringSlice(in.EgressAllow)}
	row, err := s.store.CreatePlatformTemplateVersion(ctx, state.PlatformTemplate{
		ID:             newTemplateID(),
		TenantID:       tenantID,
		Name:           in.Name,
		Image:          in.Image,
		EntrypointJSON: string(mustJSON(in.Entrypoint)),
		PresetsJSON:    string(mustJSON(in.Presets)),
		ResourcesJSON:  string(mustJSON(in.Resources)),
		PlaybookJSON:   string(mustJSON(in.Playbook)),
		SandboxJSON:    string(mustJSON(sb)),
	})
	if err != nil {
		return View{}, err
	}
	return toView(row), nil
}

// ListLatest 列出当前租户可见（含全局）的各 name 最新版本。
func (s *Service) ListLatest(ctx context.Context, tenantID string) ([]View, error) {
	rows, err := s.store.ListPlatformTemplatesLatest(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(rows))
	for _, r := range rows {
		out = append(out, toView(r))
	}
	return out, nil
}

// Get 按 ID 获取模板并校验租户可见性（全局模板或本租户模板可见）。
func (s *Service) Get(ctx context.Context, tenantID, id string) (View, error) {
	row, ok, err := s.store.GetPlatformTemplate(ctx, id)
	if err != nil {
		return View{}, err
	}
	if !ok || (row.TenantID != "" && row.TenantID != tenantID) {
		return View{}, ErrNotFound
	}
	return toView(row), nil
}

// Rollback 以某个历史版本的内容生成一个新版本（不改历史版本，实现可审计回滚）。
func (s *Service) Rollback(ctx context.Context, tenantID, templateID string) (View, error) {
	view, err := s.Get(ctx, tenantID, templateID)
	if err != nil {
		return View{}, err
	}
	owner := view.TenantID
	return s.CreateVersion(ctx, owner, Input{
		TenantID:     owner,
		Name:         view.Name,
		Image:        view.Image,
		Entrypoint:   view.Entrypoint,
		Presets:      view.Presets,
		Resources:    view.Resources,
		Playbook:     view.Playbook,
		Env:          view.Env,
		WorkspaceDir: view.WorkspaceDir,
		TTLSeconds:   view.TTLSeconds,
		EgressAllow:  view.EgressAllow,
	})
}

// RenderSandboxSpec 把模板渲染为计算面 SandboxSpec。
func (v View) RenderSandboxSpec(sessionKey string) (sandbox.SandboxSpec, error) {
	if strings.TrimSpace(sessionKey) == "" {
		return sandbox.SandboxSpec{}, errors.New("渲染 SandboxSpec 需要 sessionKey")
	}
	ttl := time.Duration(v.TTLSeconds) * time.Second
	return sandbox.SandboxSpec{
		SessionKey:   sessionKey,
		Image:        v.Image,
		Entrypoint:   v.Entrypoint,
		WorkspaceDir: v.WorkspaceDir,
		Env:          v.Env,
		Resources: sandbox.SandboxResources{
			CPU:    v.Resources["cpu"],
			Memory: v.Resources["memory"],
		},
		TTL: ttl,
		Network: sandbox.SandboxNetwork{
			EgressAllow: append([]string(nil), v.EgressAllow...),
		},
		Metadata: map[string]string{
			"template_id": v.ID,
			"template":    fmt.Sprintf("%s@%d", v.Name, v.Version),
		},
	}, nil
}

func toView(r state.PlatformTemplate) View {
	v := View{
		ID: r.ID, TenantID: r.TenantID, Name: r.Name, Version: r.Version, Image: r.Image, Status: r.Status, CreatedAt: r.CreatedAt,
	}
	_ = json.Unmarshal([]byte(r.EntrypointJSON), &v.Entrypoint)
	_ = json.Unmarshal([]byte(r.PresetsJSON), &v.Presets)
	_ = json.Unmarshal([]byte(r.ResourcesJSON), &v.Resources)
	_ = json.Unmarshal([]byte(r.PlaybookJSON), &v.Playbook)
	var sb sandboxSpecJSON
	_ = json.Unmarshal([]byte(r.SandboxJSON), &sb)
	v.Env, v.WorkspaceDir, v.TTLSeconds = sb.Env, sb.WorkspaceDir, sb.TTLSeconds
	v.EgressAllow = sb.EgressAllow
	return v
}

func cleanStringSlice(in []string) []string {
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

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("null")
	}
	return b
}

func newTemplateID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "tpl_" + hex.EncodeToString(b[:])
}
