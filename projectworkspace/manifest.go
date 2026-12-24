package projectworkspace

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// Manifest 是给 DSH 模型直接读取的资料索引（窗口 cwd 下的 knowledge/manifest.json）。
// path 统一相对当前群窗口会话 cwd（projects/<workspace_id>/<project_id>/<group_ref>/），
// 资料区在 knowledge/ 下，代码工作副本在可写区的 code/ 下。
type Manifest struct {
	WorkspaceID string          `json:"workspace_id"`
	ProjectID   string          `json:"project_id"`
	GroupID     string          `json:"group_id"`
	GeneratedAt int64           `json:"generated_at"`
	Files       []ManifestEntry `json:"files"`
	Images      []ManifestEntry `json:"images"`
	Docs        []ManifestEntry `json:"docs"`
	Code        *ManifestEntry  `json:"code,omitempty"`
}

// ManifestEntry 一条可读资料/代码记录。
type ManifestEntry struct {
	Kind        string `json:"kind"` // file / image / doc / code
	Name        string `json:"name"`
	Path        string `json:"path"`
	Source      string `json:"source,omitempty"`
	FileID      string `json:"file_id,omitempty"`
	ImageID     string `json:"image_id,omitempty"`
	MsgID       string `json:"msg_id,omitempty"`
	Group       string `json:"group,omitempty"`
	Sender      string `json:"sender,omitempty"`
	TS          int64  `json:"ts,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
	ETag        string `json:"etag,omitempty"` // 对象存储对象 ETag，用于增量判断
	Size        int64  `json:"size,omitempty"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
	Description string `json:"description,omitempty"`
	RepoURL     string `json:"repo_url,omitempty"`
	RepoRef     string `json:"repo_ref,omitempty"`
	RepoPath    string `json:"repo_path,omitempty"`
	Commit      string `json:"commit,omitempty"`
}

// SyncState 当前群窗口各来源同步状态（knowledge/.sync.json）。
type SyncState struct {
	WorkspaceID string                 `json:"workspace_id"`
	ProjectID   string                 `json:"project_id"`
	GroupID     string                 `json:"group_id"`
	UpdatedAt   int64                  `json:"updated_at"`
	Sources     map[string]SourceState `json:"sources"`
}

// SourceState 单个来源（files / docs / code）的同步结果。
type SourceState struct {
	OK                  bool   `json:"ok"`
	Count               int    `json:"count,omitempty"`
	Error               string `json:"error,omitempty"`
	LastSyncAt          int64  `json:"last_sync_at,omitempty"`
	SourcePath          string `json:"source_path,omitempty"`
	RepoURL             string `json:"repo_url,omitempty"`
	RepoRef             string `json:"repo_ref,omitempty"`
	RepoPath            string `json:"repo_path,omitempty"`
	Commit              string `json:"commit,omitempty"`
	ConflictOverwritten bool   `json:"conflict_overwritten,omitempty"`
	Cleared             bool   `json:"cleared,omitempty"`
}

const (
	// SourceFiles 当前群窗口已下载群文件。
	SourceFiles = "files"
	// SourceImages 当前群窗口已下载群图片。
	SourceImages = "images"
	// SourceDocs 云对象存储文档（object_storage）。
	SourceDocs = "docs"
	// SourceCode 代码仓库工作副本（repo_url）。
	SourceCode = "code"
)

// managedState 工作区根目录下的受管群窗口列表（相对 projects/ 的路径），
// 用于映射移除或项目删除后清理对应窗口目录（避免误删未知目录）。
type managedState struct {
	Windows []string `json:"windows"`
}

func readJSON(path string, out any) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	if err := json.Unmarshal(data, out); err != nil {
		return false
	}
	return true
}

func writeJSONAtomic(path string, v any, perm os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomic(path, data, perm)
}

// writeFileAtomic 写同目录临时文件再 rename 替换，避免模型读到半截文件。
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(perm); err != nil && !errors.Is(err, os.ErrPermission) {
		// Windows 上 Chmod 能力有限，失败不致命。
		_ = err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		// Windows 某些情况下 rename 不能覆盖已有文件，退化为先删再改名。
		if removeErr := os.Remove(path); removeErr == nil {
			if retryErr := os.Rename(tmpPath, path); retryErr == nil {
				return nil
			}
		}
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// withinDir 校验 target 在 root 目录内（不跟随符号链接，仅做路径规范化判断）。
func withinDir(root, target string) bool {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(rootAbs), filepath.Clean(targetAbs))
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || len(rel) >= 3 && rel[:3] == ".."+string(filepath.Separator) {
		return false
	}
	return !filepath.IsAbs(rel)
}
