// Package projectworkspace 把项目知识投影到 harness 群窗口工作区：
//
//	<workspace_root>/
//	  projects/<workspace_id>/<project_id>/<group_ref>/   会话 cwd（workspace-write 可写）
//	    code/                                             由 repo_url 初始化/更新的 git 工作副本
//	    output/                                           任务产物
//	    knowledge/                                        Go 同步的资料区（cwd 内，按只读约定使用）
//	      files/<file_id>_<safe_name>
//	      images/<image_id>_<safe_name>
//	      docs/...
//	      manifest.json                                   给模型看的资料索引（路径相对会话 cwd）
//	      .sync.json                                      各来源同步状态 / 错误 / 版本
//
// group_ref 是群短号 g<groups.id>（如 g12），不再使用平台长 group_id，避免目录名过长。
// 同一项目映射多个群、或不同机器人账号映射各自的群时，窗口目录按三维路径完全隔离。
// 插件侧使用同一套路径分段清洗规则；相对路径统一用 /。
package projectworkspace

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"good-review-master/state"
)

const (
	// ProjectsDirName workspace 根下的可写项目目录名。
	ProjectsDirName = "projects"
	// KnowledgeDirName 群窗口 cwd 下的资料目录名。
	KnowledgeDirName = "knowledge"
	// ManifestFileName 资料索引文件名。
	ManifestFileName = "manifest.json"
	// SyncStateFileName 同步状态文件名。
	SyncStateFileName = ".sync.json"
	// FilesDirName 群文件投影目录。
	FilesDirName = "files"
	// DocsDirName 本地文档投影目录。
	DocsDirName = "docs"
	// ImagesDirName 图片投影目录（Phase 2）。
	ImagesDirName = "images"
	// CodeDirName 可写区里的代码工作副本目录。
	CodeDirName = "code"
	// OutputDirName 可写区里的任务产物目录。
	OutputDirName = "output"
)

// SafeSegment 校验项目/工作空间/群 ID 等路径分段：只允许字母、数字、下划线和短横线，最长 64。
func SafeSegment(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 64 {
		return false
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

// PathSegment 与插件 safePathSegment 完全一致：非法字符替换为 _，去掉首尾 _，最长 64；
// 清洗后为空时回退 fallback。结果只含 [A-Za-z0-9_-]，不可能出现 .. / \ 等路径分隔符。
func PathSegment(value, fallback string) string {
	value = strings.TrimSpace(value)
	var b strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	cleaned := strings.Trim(b.String(), "_")
	if len(cleaned) > 64 {
		cleaned = cleaned[:64]
	}
	if cleaned == "" {
		return fallback
	}
	return cleaned
}

// WindowDir 群窗口会话 cwd 绝对路径：<root>/projects/<workspace_id>/<project_id>/<group_ref>。
// groupRef 传群短号 g<groups.id>（如 g12）；三个路径分段都会按 PathSegment 清洗，
// 与插件侧 workspaceSpecFor 保持一致。
func WindowDir(workspaceRoot, workspaceID, projectID, groupRef string) string {
	return filepath.Join(
		workspaceRoot,
		ProjectsDirName,
		PathSegment(workspaceID, "workspace"),
		PathSegment(projectID, "project"),
		PathSegment(groupRef, "group"),
	)
}

// GroupDirSegment 返回群窗口目录的群分段：群短号 g<groups.id>（如 g12）。
// 群行缺失时 GroupRef 会补建；仍取不到（如 state 不可用）则退回清洗后的平台群号。
func GroupDirSegment(store *state.Store, workspaceID, groupID string) string {
	if store != nil {
		if ref := store.GroupRef(workspaceID, groupID); ref != "" {
			return ref
		}
	}
	return PathSegment(groupID, "group")
}

// ProjectDir 兼容旧调用名，等价于 WindowDir（群窗口 cwd）。
func ProjectDir(workspaceRoot, workspaceID, projectID, groupRef string) string {
	return WindowDir(workspaceRoot, workspaceID, projectID, groupRef)
}

// KnowledgeDir 群窗口资料区绝对路径（窗口 cwd 下的 knowledge/）。
func KnowledgeDir(workspaceRoot, workspaceID, projectID, groupRef string) string {
	return filepath.Join(WindowDir(workspaceRoot, workspaceID, projectID, groupRef), KnowledgeDirName)
}

// RelativeMaterialPath 从群窗口会话 cwd 到资料区文件的相对路径（/ 分隔）。
// 例：knowledge/files/f123_design.md；聊天附件与 manifest 均使用该约定。
func RelativeMaterialPath(parts ...string) string {
	segments := append([]string{KnowledgeDirName}, parts...)
	cleaned := make([]string, 0, len(segments))
	for _, part := range segments {
		part = strings.Trim(strings.ReplaceAll(part, "\\", "/"), "/")
		if part != "" {
			cleaned = append(cleaned, part)
		}
	}
	return strings.Join(cleaned, "/")
}

// RelativeCodePath 从群窗口会话 cwd 到 code 目录的相对路径。
func RelativeCodePath() string { return CodeDirName }

// SanitizeFileName 清洗文件名：只保留 basename，剔除控制字符与文件系统非法字符，
// 去掉结尾的点/空格，拒绝 . 与 ..；过长时截断并保留扩展名。
func SanitizeFileName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.ReplaceAll(name, `\`, "/")
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	name = strings.Map(func(r rune) rune {
		switch {
		case r < 0x20 || r == 0x7f:
			return -1
		case strings.ContainsRune(`<>:"|?*`, r):
			return '_'
		}
		return r
	}, name)
	name = strings.TrimRight(name, ". ")
	if name == "." || name == ".." || name == "" {
		return ""
	}
	name = truncateFileName(name, 120)
	base := strings.ToUpper(name)
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	switch base {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		name = "_" + name
	}
	return name
}

func truncateFileName(name string, maxRunes int) string {
	if utf8.RuneCountInString(name) <= maxRunes {
		return name
	}
	ext := filepath.Ext(name)
	if utf8.RuneCountInString(ext) > 16 {
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	runes := []rune(stem)
	keep := maxRunes - utf8.RuneCountInString(ext)
	if keep < 1 {
		keep = 1
	}
	if len(runes) > keep {
		runes = runes[:keep]
	}
	return strings.TrimRight(string(runes), ". ") + ext
}

// MaterialFileName 群文件投影文件名：<file_id>_<sanitized_file_name>。
func MaterialFileName(fileID int64, fileName string) string {
	safe := SanitizeFileName(fileName)
	if safe == "" {
		safe = "file"
	}
	return fmt.Sprintf("f%d_%s", fileID, safe)
}

// MaterialImageFileName 群图片投影文件名：i<image_id>_<sanitized_file_name>。
func MaterialImageFileName(imageID int64, fileName string) string {
	safe := SanitizeFileName(fileName)
	if safe == "" {
		safe = "image"
	}
	return fmt.Sprintf("i%d_%s", imageID, safe)
}
