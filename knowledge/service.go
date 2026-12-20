// Package knowledge 实现内嵌 MCP 的项目知识工具后端：按 scope 限定项目，
// 查询 state.db 的 message_files 并读取内容寻址文件库（files.root/objects/...）。
package knowledge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
}

// New 创建项目知识服务。
func New(store *state.Store, cfg config.Snapshot) *Service {
	return &Service{store: store, cfg: cfg}
}

// ResolveProject 校验 scope 里的范围与调用方身份并解析出唯一 project_id：
//   - workspace_id + group_id 必须映射到活跃项目，且等于传入的 project_id；
//   - 子代理（task_id + subagent_id）：任务必须存在、属于该群/项目，且 tasks.external_id
//     必须等于 subagent_id（子代理身份由派发时分配并写入数据库，不能冒用别的任务或群）；
//   - 根会话（root_session_id）：必须等于 group_settings.harness_session_id（该群当前绑定的窗口）。
//
// 任何一项在数据库里对不上都拒绝，确保子代理只能查自己项目的内容。
func (s *Service) ResolveProject(scope mcpserver.KnowledgeScope) (string, error) {
	if s == nil || s.store == nil {
		return "", errors.New("项目知识服务未初始化")
	}
	ws := strings.TrimSpace(scope.WorkspaceID)
	group := strings.TrimSpace(scope.GroupID)
	projectID := strings.TrimSpace(scope.ProjectID)
	taskID := strings.TrimSpace(scope.TaskID)
	subagentID := strings.TrimSpace(scope.SubagentID)
	rootSessionID := strings.TrimSpace(scope.RootSessionID)
	if ws == "" || group == "" || projectID == "" {
		return "", errors.New("缺少范围：workspace_id、group_id、project_id 均为必填")
	}
	pg, ok, err := s.store.ProjectOfGroup(ws, group)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("群 %s/%s 未映射到活跃项目", ws, group)
	}
	if pg.ProjectID != projectID {
		return "", fmt.Errorf("project_id 校验失败：群 %s/%s 当前映射的是另一个项目", ws, group)
	}
	if taskID != "" || subagentID != "" {
		if taskID == "" || subagentID == "" {
			return "", errors.New("子代理查询必须同时传 task_id 与 subagent_id")
		}
		task, ok, err := s.store.GetTask(taskID)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", fmt.Errorf("任务 %s 不存在", taskID)
		}
		if strings.TrimSpace(task.ExternalID) == "" || task.ExternalID != subagentID {
			return "", fmt.Errorf("subagent_id 校验失败：与任务 %s 记录的子代理身份不一致", taskID)
		}
		if task.WorkspaceID != ws || task.GroupID != group {
			return "", fmt.Errorf("任务 %s 不属于该群（%s/%s）", taskID, ws, group)
		}
		if task.ProjectID != projectID {
			return "", fmt.Errorf("任务 %s 不属于该项目", taskID)
		}
		return projectID, nil
	}
	if rootSessionID == "" {
		return "", errors.New("缺少身份：子代理传 task_id + subagent_id；根会话传 root_session_id")
	}
	gs, ok, err := s.store.GroupSettingsOf(ws, group)
	if err != nil {
		return "", err
	}
	if !ok || strings.TrimSpace(gs.HarnessSessionID) == "" || gs.HarnessSessionID != rootSessionID {
		return "", fmt.Errorf("root_session_id 校验失败：不是群 %s/%s 当前绑定的根会话", ws, group)
	}
	return projectID, nil
}

func (s *Service) ListFiles(_ context.Context, scope mcpserver.KnowledgeScope, group string, limit int) ([]mcpserver.ProjectFileInfo, error) {
	projectID, err := s.ResolveProject(scope)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = defaultListLimit
	}
	rows, err := s.store.ListProjectFiles(projectID, strings.TrimSpace(group), limit)
	if err != nil {
		return nil, err
	}
	return toInfos(rows), nil
}

func (s *Service) SearchFiles(_ context.Context, scope mcpserver.KnowledgeScope, query string, limit int) ([]mcpserver.ProjectFileInfo, error) {
	projectID, err := s.ResolveProject(scope)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = defaultSearchLim
	}
	rows, err := s.store.SearchProjectFiles(projectID, query, limit)
	if err != nil {
		return nil, err
	}
	return toInfos(rows), nil
}

func (s *Service) ReadFile(_ context.Context, scope mcpserver.KnowledgeScope, fileID, mode string, maxChars int) (mcpserver.ProjectFileContent, error) {
	projectID, err := s.ResolveProject(scope)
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
	// 文件必须属于该项目映射的某个群。
	groups, err := s.store.ListProjectGroups(projectID)
	if err != nil {
		return mcpserver.ProjectFileContent{}, err
	}
	belongs := false
	for _, g := range groups {
		if g.WorkspaceID == row.WorkspaceID && g.GroupID == row.GroupID {
			belongs = true
			break
		}
	}
	if !belongs {
		return mcpserver.ProjectFileContent{}, errors.New("文件不属于当前项目")
	}
	result := mcpserver.ProjectFileContent{ProjectFileInfo: toInfo(row), Mode: mode}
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
	resolved, err := securePathWithin(root, row.LocalPath)
	if err != nil {
		return mcpserver.ProjectFileContent{}, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return mcpserver.ProjectFileContent{}, fmt.Errorf("读取本地副本失败：%w", err)
	}
	if !info.Mode().IsRegular() {
		return mcpserver.ProjectFileContent{}, errors.New("本地副本不是普通文件")
	}
	if info.Size() > maxReadFileBytes {
		return mcpserver.ProjectFileContent{}, fmt.Errorf("文件超过 %dMB，请用 meta 模式查看路径", maxReadFileBytes>>20)
	}
	data, err := os.ReadFile(resolved)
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

func toInfo(row state.MessageFile) mcpserver.ProjectFileInfo {
	return mcpserver.ProjectFileInfo{
		FileID: row.FileID(), FileName: row.FileName, Mime: row.Mime, Size: row.Size,
		SHA256: row.SHA256, Workspace: row.WorkspaceID, GroupID: row.GroupID,
		MessageID: row.MessageID, SenderID: row.SenderID, SenderName: row.SenderName,
		TS: row.TS, Status: row.Status, LocalPath: row.LocalPath,
	}
}

func toInfos(rows []state.MessageFile) []mcpserver.ProjectFileInfo {
	out := make([]mcpserver.ProjectFileInfo, 0, len(rows))
	for _, row := range rows {
		out = append(out, toInfo(row))
	}
	return out
}
