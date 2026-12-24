// Package knowledge 实现内嵌 MCP 的项目知识工具后端：按 scope 句柄限定项目，
// 查询 state.db 的 message_files 并读取内容寻址文件库（files.root/objects/...）。
package knowledge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"good-review-master/apppath"
	"good-review-master/config"
	"good-review-master/mcpserver"
	"good-review-master/state"
)

const (
	defaultListLimit = 50
	defaultSearchLim = 30
	defaultMaxChars  = 8000
	maxReadChars     = 32000
	maxReadFileBytes = 8 << 20
)

// Service 项目知识服务。
type Service struct {
	store *state.Store
	cfg   config.Snapshot

	docCacheMu   sync.Mutex
	docListCache map[string]docListCacheItem
	docObjCache  map[string]docObjCacheItem

	branchCacheMu sync.Mutex
	branchCache   map[string]branchCacheEntry

	auditMu   sync.Mutex
	auditRing []GitProxyAudit
	auditNext int

	// 平台 Git 代理支持（tenant/app/session 维度令牌与知识源解析、审计落库回调）。
	platformGitMu       sync.RWMutex
	platformGitResolver func(context.Context, string) (*PlatformGitTarget, error)
	auditSink           func(GitProxyAudit)
}

// New 创建项目知识服务。
func New(store *state.Store, cfg config.Snapshot) *Service {
	return &Service{store: store, cfg: cfg}
}

// Resolved 一次调用解析出的项目范围。
type Resolved struct {
	ProjectID   string
	WorkspaceID string
	GroupID     string
}

// Resolve 按模型侧短号 scope 解析调用方身份并对照数据库校验（计划 5.8）：
//   - 子代理：scope = t<tasks.id>（任务号）→ 任务必须存在、所在群仍映射到同一活跃项目；
//   - 根会话：scope = r<group_settings.id>（根会话号）→ 已绑定 harness_session_id、群仍映射到活跃项目；
//
// 短号无效、已解绑或映射失效一律拒绝。模型不能传 project_id / group_id / task_id 等范围参数，
// 项目范围完全由 scope 对应的数据库记录决定。
func (s *Service) Resolve(scope mcpserver.KnowledgeScope) (Resolved, error) {
	if s == nil || s.store == nil {
		return Resolved{}, errors.New("项目知识服务未初始化")
	}
	handle := strings.TrimSpace(scope.Scope)
	if handle == "" {
		return Resolved{}, errors.New("缺少身份：scope 必填")
	}
	switch {
	case state.HasRefPrefix(handle, state.RefTask):
		task, ok, err := s.store.ResolveTaskRef(handle)
		if err != nil {
			return Resolved{}, err
		}
		if !ok {
			return Resolved{}, fmt.Errorf("scope 无效：任务 %s 不存在", handle)
		}
		pg, mapped, err := s.store.ProjectOfGroup(task.WorkspaceID, task.GroupID)
		if err != nil {
			return Resolved{}, err
		}
		if !mapped || pg.ProjectID != task.ProjectID {
			return Resolved{}, fmt.Errorf("任务 %s 所在群未映射到对应活跃项目", state.TaskRef(task))
		}
		return Resolved{ProjectID: task.ProjectID, WorkspaceID: task.WorkspaceID, GroupID: task.GroupID}, nil
	case state.HasRefPrefix(handle, state.RefRoot):
		id, ok := state.ParseRef(handle, state.RefRoot)
		if !ok {
			return Resolved{}, fmt.Errorf("scope 无效：%s（应为根会话号 r<id> 或任务号 t<id>）", handle)
		}
		gs, ok, err := s.store.GroupSettingsByID(id)
		if err != nil {
			return Resolved{}, err
		}
		if !ok {
			return Resolved{}, fmt.Errorf("scope 无效：根会话 %s 不存在", handle)
		}
		if strings.TrimSpace(gs.HarnessSessionID) == "" {
			return Resolved{}, errors.New("scope 校验失败：根会话尚未绑定")
		}
		pg, mapped, err := s.store.ProjectOfGroup(gs.WorkspaceID, gs.GroupID)
		if err != nil {
			return Resolved{}, err
		}
		if !mapped {
			return Resolved{}, fmt.Errorf("群 %s/%s 未映射到活跃项目", gs.WorkspaceID, gs.GroupID)
		}
		return Resolved{ProjectID: pg.ProjectID, WorkspaceID: gs.WorkspaceID, GroupID: gs.GroupID}, nil
	default:
		return Resolved{}, fmt.Errorf("scope 无效：%s（应为根会话号 r<id> 或任务号 t<id>）", handle)
	}
}

// resolveGroupFilter 把模型传的群短号（g12）解析为平台 (workspace_id, group_id)，
// 并校验该群就是当前 scope 所属的群窗口（同项目下的其他群也不允许）。
func (s *Service) resolveGroupFilter(resolved Resolved, group string) (workspaceID, groupID string, err error) {
	group = strings.TrimSpace(group)
	if group == "" {
		return "", "", nil
	}
	ws, gid, ok, err := s.store.GroupByRef(group)
	if err != nil {
		return "", "", err
	}
	if !ok {
		return "", "", fmt.Errorf("群参数无效：%s（应传群短号，如 g12）", group)
	}
	pg, mapped, err := s.store.ProjectOfGroup(ws, gid)
	if err != nil {
		return "", "", err
	}
	if !mapped || pg.ProjectID != resolved.ProjectID {
		return "", "", errors.New("群不属于当前项目")
	}
	if ws != resolved.WorkspaceID || gid != resolved.GroupID {
		return "", "", errors.New("群不属于当前会话窗口")
	}
	return ws, gid, nil
}

func (s *Service) ListFiles(_ context.Context, scope mcpserver.KnowledgeScope, group string, limit int) ([]mcpserver.ProjectFileInfo, error) {
	resolved, err := s.Resolve(scope)
	if err != nil {
		return nil, err
	}
	if _, _, err := s.resolveGroupFilter(resolved, group); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = defaultListLimit
	}
	rows, err := s.store.ListProjectFiles(resolved.ProjectID, resolved.WorkspaceID, resolved.GroupID, limit)
	if err != nil {
		return nil, err
	}
	return s.toInfos(rows), nil
}

func (s *Service) SearchFiles(_ context.Context, scope mcpserver.KnowledgeScope, query string, limit int) ([]mcpserver.ProjectFileInfo, error) {
	resolved, err := s.Resolve(scope)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = defaultSearchLim
	}
	rows, err := s.store.SearchProjectFiles(resolved.ProjectID, resolved.WorkspaceID, resolved.GroupID, query, limit)
	if err != nil {
		return nil, err
	}
	return s.toInfos(rows), nil
}

func (s *Service) ReadFile(_ context.Context, scope mcpserver.KnowledgeScope, fileID, mode string, maxChars int) (mcpserver.ProjectFileContent, error) {
	resolved, err := s.Resolve(scope)
	if err != nil {
		return mcpserver.ProjectFileContent{}, err
	}
	row, ok, err := s.store.FileByID(fileID)
	if err != nil {
		return mcpserver.ProjectFileContent{}, err
	}
	if !ok {
		return mcpserver.ProjectFileContent{}, fmt.Errorf("文件 %s 不存在", fileID)
	}
	// 文件必须属于当前 scope 对应的群窗口，不能用同项目其它群的文件。
	if row.WorkspaceID != resolved.WorkspaceID || row.GroupID != resolved.GroupID {
		return mcpserver.ProjectFileContent{}, errors.New("文件不属于当前会话窗口")
	}
	result := mcpserver.ProjectFileContent{ProjectFileInfo: s.toInfo(row), Mode: mode}
	if strings.TrimSpace(mode) == "" {
		mode = "text"
		result.Mode = mode
	}
	if mode == "meta" {
		return result, nil
	}
	if row.Status != state.FileStatusDownloaded || strings.TrimSpace(row.LocalPath) == "" {
		return mcpserver.ProjectFileContent{}, fmt.Errorf("文件尚未下载到本地（状态 %s）", row.Status)
	}
	root := s.filesRoot()
	resolvedPath, err := securePathWithin(root, row.LocalPath)
	if err != nil {
		return mcpserver.ProjectFileContent{}, err
	}
	info, err := os.Stat(resolvedPath)
	if err != nil {
		return mcpserver.ProjectFileContent{}, fmt.Errorf("读取本地副本失败：%w", err)
	}
	if !info.Mode().IsRegular() {
		return mcpserver.ProjectFileContent{}, errors.New("本地副本不是普通文件")
	}
	if info.Size() > maxReadFileBytes {
		return mcpserver.ProjectFileContent{}, fmt.Errorf("文件超过 %dMB，请用 meta 模式查看路径", maxReadFileBytes>>20)
	}
	data, err := os.ReadFile(resolvedPath)
	if err != nil {
		return mcpserver.ProjectFileContent{}, fmt.Errorf("读取本地副本失败：%w", err)
	}
	limit := maxChars
	if limit <= 0 {
		limit = defaultMaxChars
	}
	if limit > maxReadChars {
		limit = maxReadChars
	}
	text, truncated := truncateRunes(string(data), limit)
	result.Content = text
	result.Truncated = truncated
	return result, nil
}

// ReadImage 按 scope + 图片短号（i<id>）读取当前群窗口内某张已下载的图片本地副本。
// 其他群/项目图片、未下载图片或不在 files.root 内的路径一律拒绝。
func (s *Service) ReadImage(_ context.Context, scope mcpserver.KnowledgeScope, imageID string) ([]byte, string, error) {
	resolved, err := s.Resolve(scope)
	if err != nil {
		return nil, "", err
	}
	imageID = strings.TrimSpace(imageID)
	if imageID == "" {
		return nil, "", errors.New("image_id 不能为空（应传图片短号 i<id>）")
	}
	row, ok, err := s.store.ProjectImageByRef(resolved.ProjectID, resolved.WorkspaceID, resolved.GroupID, imageID)
	if err != nil {
		return nil, "", err
	}
	if !ok {
		return nil, "", fmt.Errorf("图片 %s 不存在或不属于当前会话窗口", imageID)
	}
	if row.Status != state.ImageStatusDownloaded || strings.TrimSpace(row.LocalPath) == "" {
		return nil, "", fmt.Errorf("图片尚未下载到本地（状态 %s）", row.Status)
	}
	resolvedPath, err := securePathWithin(s.filesRoot(), row.LocalPath)
	if err != nil {
		return nil, "", err
	}
	info, err := os.Stat(resolvedPath)
	if err != nil {
		return nil, "", fmt.Errorf("读取本地图片失败：%w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, "", errors.New("本地图片不是普通文件")
	}
	if info.Size() > maxReadFileBytes {
		return nil, "", fmt.Errorf("图片超过 %dMB 上限", maxReadFileBytes>>20)
	}
	data, err := os.ReadFile(resolvedPath)
	if err != nil {
		return nil, "", fmt.Errorf("读取本地图片失败：%w", err)
	}
	if len(data) == 0 {
		return nil, "", errors.New("图片内容为空")
	}
	mimeType := http.DetectContentType(data)
	if !strings.HasPrefix(mimeType, "image/") {
		return nil, "", fmt.Errorf("内容不是图片（%s）", mimeType)
	}
	return data, mimeType, nil
}

func (s *Service) filesRoot() string {
	root := ""
	if s.cfg != nil {
		root = strings.TrimSpace(s.cfg().Files.StorageRoot)
	}
	if root == "" {
		root = "data/files"
	}
	if !filepath.IsAbs(root) {
		root = filepath.Join(apppath.ExeDir(), root)
	}
	if abs, err := filepath.Abs(root); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(root)
}

// securePathWithin 校验 target 落在 root 内（解析符号链接后），拒绝路径穿越。
func securePathWithin(root, target string) (string, error) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", fmt.Errorf("解析文件存储根目录失败：%w", err)
	}
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	targetReal, err := filepath.EvalSymlinks(targetAbs)
	if err != nil {
		return "", fmt.Errorf("解析本地副本路径失败：%w", err)
	}
	rel, err := filepath.Rel(rootReal, targetReal)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errors.New("本地副本路径越出文件存储根目录")
	}
	return targetReal, nil
}

func truncateRunes(text string, max int) (string, bool) {
	if utf8.RuneCountInString(text) <= max {
		return text, false
	}
	runes := []rune(text)
	return string(runes[:max]), true
}

// toInfo 模型视图裁剪：只给短引用与必要字段，不下发 workspace_id / group_id /
// 平台 message_id / sender_id / sha256 等内部长字段（计划 5.8）。
func (s *Service) toInfo(row state.MessageFile) mcpserver.ProjectFileInfo {
	return mcpserver.ProjectFileInfo{
		FileID:     row.FileID(),
		FileName:   row.FileName,
		Mime:       row.Mime,
		Size:       row.Size,
		SenderName: row.SenderName,
		TS:         row.TS,
		Status:     row.Status,
		LocalPath:  row.LocalPath,
		MsgRef:     s.store.MessageRef(row.WorkspaceID, row.GroupID, row.MessageID),
	}
}

func (s *Service) toInfos(rows []state.MessageFile) []mcpserver.ProjectFileInfo {
	out := make([]mcpserver.ProjectFileInfo, 0, len(rows))
	for _, row := range rows {
		out = append(out, s.toInfo(row))
	}
	return out
}
