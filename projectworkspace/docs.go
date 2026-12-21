package projectworkspace

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"good-review-master/apppath"
	"good-review-master/state"
)

// syncProjectDocs 递归同步 knowledge.type=local_docs 的本地文档目录到
// 当前群窗口的 knowledge/docs/：跳过 .git 与符号链接，按 size+mtime 增量复制，清理已删除文件。
// 源目录不可用时保留已有副本并在返回错误中说明。
func syncProjectDocs(knowledge state.ProjectKnowledgeConfig, prevManifest *Manifest, workspaceRoot, projectID, workspaceID, groupSeg string) ([]ManifestEntry, error) {
	knowledgeDir := KnowledgeDir(workspaceRoot, workspaceID, projectID, groupSeg)
	docsDir := filepath.Join(knowledgeDir, DocsDirName)
	if knowledge.Type != "local_docs" {
		// 知识类型已不是 local_docs：清掉旧的 docs 投影，避免模型误用过期文档。
		if err := os.RemoveAll(docsDir); err != nil {
			return nil, fmt.Errorf("清理旧 docs 投影失败：%w", err)
		}
		return []ManifestEntry{}, nil
	}
	sourceRoot := strings.TrimSpace(knowledge.Path)
	if sourceRoot == "" {
		return priorDocs(prevManifest), fmt.Errorf("local_docs 未配置 path")
	}
	if !filepath.IsAbs(sourceRoot) {
		sourceRoot = filepath.Join(apppath.ExeDir(), sourceRoot)
	}
	if abs, err := filepath.Abs(sourceRoot); err == nil {
		sourceRoot = abs
	}
	sourceRoot = filepath.Clean(sourceRoot)
	if sourceRoot == docsDir || withinDir(sourceRoot, docsDir) || withinDir(docsDir, sourceRoot) {
		return priorDocs(prevManifest), fmt.Errorf("local_docs.path 不能与资料投影目录重叠：%s", sourceRoot)
	}
	info, err := os.Stat(sourceRoot)
	if err != nil {
		return priorDocs(prevManifest), fmt.Errorf("本地文档目录不可用：%w", err)
	}
	if !info.IsDir() {
		return priorDocs(prevManifest), fmt.Errorf("local_docs.path 不是目录：%s", sourceRoot)
	}

	type sourceFile struct {
		abs  string
		rel  string
		info fs.FileInfo
	}
	previousDocs := make(map[string]ManifestEntry)
	if prevManifest != nil {
		for _, entry := range prevManifest.Docs {
			previousDocs[entry.Path] = entry
		}
	}
	var sources []sourceFile
	walkErr := filepath.WalkDir(sourceRoot, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := entry.Name()
		if entry.IsDir() {
			if name == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if name == ".git" {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(sourceRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !validRelativeMaterialPath(rel) {
			return nil
		}
		fileInfo, err := entry.Info()
		if err != nil {
			return err
		}
		if !fileInfo.Mode().IsRegular() {
			return nil
		}
		sources = append(sources, sourceFile{abs: path, rel: rel, info: fileInfo})
		return nil
	})
	if walkErr != nil {
		// 扫描不完整时不清理旧副本，保留上一版可读内容。
		return priorDocs(prevManifest), fmt.Errorf("扫描本地文档目录失败：%w", walkErr)
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].rel < sources[j].rel })

	if err := os.MkdirAll(docsDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建资料 docs 目录失败：%w", err)
	}
	desired := make(map[string]struct{}, len(sources))
	entries := make([]ManifestEntry, 0, len(sources))
	errs := make([]string, 0)
	for _, src := range sources {
		relPath := filepath.FromSlash(src.rel)
		target := filepath.Join(docsDir, relPath)
		if !withinDir(docsDir, target) {
			errs = append(errs, fmt.Sprintf("文档 %s 目标路径越界", src.rel))
			continue
		}
		desired[relPath] = struct{}{}
		manifestPath := src.rel
		// desired key 用系统路径，清理时与实际目录一致。
		entry := ManifestEntry{
			Kind:   "doc",
			Name:   filepath.Base(src.rel),
			Path:   RelativeMaterialPath(DocsDirName, filepath.ToSlash(relPath)),
			Source: "local_docs",
			Size:   src.info.Size(),
		}
		prevEntry, hadPrev := previousDocs[entry.Path]
		upToDate := false
		if dstInfo, statErr := os.Stat(target); statErr == nil && dstInfo.Mode().IsRegular() &&
			dstInfo.Size() == src.info.Size() && dstInfo.ModTime().Equal(src.info.ModTime()) {
			upToDate = true
		}
		if upToDate && hadPrev && prevEntry.Size == src.info.Size() && prevEntry.SHA256 != "" {
			entry.SHA256 = prevEntry.SHA256
		} else if upToDate {
			if sum, sumErr := fileSHA256(target); sumErr == nil {
				entry.SHA256 = sum
			}
		} else {
			sum, sumErr := fileSHA256(src.abs)
			if sumErr != nil {
				errs = append(errs, fmt.Sprintf("读取文档 %s 失败：%v", manifestPath, sumErr))
				if hadPrev {
					entries = append(entries, prevEntry)
				}
				continue
			}
			entry.SHA256 = sum
			if err := copyFileAtomic(src.abs, target); err != nil {
				errs = append(errs, fmt.Sprintf("投影文档 %s 失败：%v", manifestPath, err))
				if hadPrev {
					entries = append(entries, prevEntry)
				}
				continue
			}
		}
		entries = append(entries, entry)
	}

	// 只清理本次成功扫描到的源目录对应的旧文件。
	if err := cleanupDocsDir(docsDir, desired); err != nil {
		errs = append(errs, fmt.Sprintf("清理旧文档投影失败：%v", err))
	}
	if len(errs) > 0 {
		return entries, fmt.Errorf("%s", strings.Join(errs, "；"))
	}
	return entries, nil
}

func priorDocs(prev *Manifest) []ManifestEntry {
	if prev == nil || len(prev.Docs) == 0 {
		return []ManifestEntry{}
	}
	out := make([]ManifestEntry, len(prev.Docs))
	copy(out, prev.Docs)
	return out
}

func validRelativeMaterialPath(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.ContainsRune(rel, 0) {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// copyFileAtomic 复制到同目录临时文件并 rename；保留源文件 mtime 以便下次增量判断。
func copyFileAtomic(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".doc-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Remove(tmpPath); err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := copyFile(src, tmpPath); err != nil {
		return err
	}
	if srcInfo, err := os.Stat(src); err == nil {
		_ = os.Chtimes(tmpPath, srcInfo.ModTime(), srcInfo.ModTime())
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		if removeErr := os.Remove(dst); removeErr == nil {
			if retryErr := os.Rename(tmpPath, dst); retryErr == nil {
				cleanup = false
				return nil
			}
		}
		return err
	}
	cleanup = false
	return nil
}

// cleanupDocsDir 删除 docsDir 下不在 desired 中的文件，并清理空目录。
func cleanupDocsDir(docsDir string, desired map[string]struct{}) error {
	entries, err := os.ReadDir(docsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	err = filepath.WalkDir(docsDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == docsDir || entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(docsDir, path)
		if err != nil {
			return err
		}
		if _, keep := desired[rel]; keep {
			return nil
		}
		if !withinDir(docsDir, path) {
			return nil
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	// 自底向上删除空目录（保留 docsDir 本身）。
	for _, item := range entries {
		if item.IsDir() {
			pruneEmptyDirs(filepath.Join(docsDir, item.Name()))
		}
	}
	return nil
}

func pruneEmptyDirs(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, item := range entries {
		if item.IsDir() {
			pruneEmptyDirs(filepath.Join(dir, item.Name()))
		}
	}
	entries, err = os.ReadDir(dir)
	if err == nil && len(entries) == 0 {
		_ = os.Remove(dir)
		return true
	}
	return false
}
