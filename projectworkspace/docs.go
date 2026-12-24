package projectworkspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"good-review-master/objectstore"
	"good-review-master/state"
)

const (
	// maxObjectDocItems 单个项目对象存储前缀最多同步的对象数（防止误把整个桶根目录配成超大前缀）。
	maxObjectDocItems = 5000
	// maxDocObjectBytes 单个文档大小上限（20MB）。
	maxDocObjectBytes = 20 << 20
)

// syncProjectDocs 把 knowledge.type=object_storage 的 S3 兼容对象存储（阿里云 OSS / MinIO）前缀
// 增量同步到当前群窗口的 knowledge/docs/：
//   - 按 ETag + Size 判断变更，跳过未变化文件；
//   - 清理已删除对象对应的本地投影与空目录；
//   - 跳过目录占位对象、.git 目录与本地文件系统不安全的路径段；
//   - 列表拉取失败时保留上一版完整副本，不清理旧文件。
//
// 传入的 knowledge.Storage.SecretAccessKey 须已是解密后的明文（由 worker 统一解密）。
func syncProjectDocs(ctx context.Context, knowledge state.ProjectKnowledgeConfig, prevManifest *Manifest, workspaceRoot, projectID, workspaceID, groupSeg string) ([]ManifestEntry, error) {
	knowledgeDir := KnowledgeDir(workspaceRoot, workspaceID, projectID, groupSeg)
	docsDir := filepath.Join(knowledgeDir, DocsDirName)
	if knowledge.Type != state.KnowledgeTypeObjectStorage {
		// 知识类型已不是 object_storage（含旧 local_docs）：清掉旧的 docs 投影，避免模型误用过期文档。
		if err := os.RemoveAll(docsDir); err != nil {
			return nil, fmt.Errorf("清理旧 docs 投影失败：%w", err)
		}
		return []ManifestEntry{}, nil
	}
	st := knowledge.Storage
	if st == nil {
		return priorDocs(prevManifest), errors.New("object_storage 未配置 storage")
	}
	prefix := st.EffectivePrefix()
	client, err := objectstore.New(objectstore.Config{
		Endpoint:        st.Endpoint,
		Region:          st.EffectiveRegion(),
		Bucket:          st.Bucket,
		AccessKeyID:     st.AccessKeyID,
		SecretAccessKey: st.SecretAccessKey,
		SecurityToken:   st.SecurityToken,
		PathStyle:       st.UsePathStyle(),
	})
	if err != nil {
		return priorDocs(prevManifest), err
	}
	objects, err := client.ListObjects(ctx, prefix, maxObjectDocItems)
	if err != nil {
		return priorDocs(prevManifest), fmt.Errorf("从对象存储列出文档失败：%w", err)
	}
	sort.Slice(objects, func(i, j int) bool { return objects[i].Key < objects[j].Key })

	previousDocs := make(map[string]ManifestEntry)
	if prevManifest != nil {
		for _, entry := range prevManifest.Docs {
			previousDocs[entry.Path] = entry
		}
	}
	if err := os.MkdirAll(docsDir, 0o755); err != nil {
		return priorDocs(prevManifest), fmt.Errorf("创建资料 docs 目录失败：%w", err)
	}

	desired := make(map[string]struct{}, len(objects))
	entries := make([]ManifestEntry, 0, len(objects))
	errs := make([]string, 0)
	for _, obj := range objects {
		if err := ctx.Err(); err != nil {
			// 扫描被取消时保守保留旧副本，不做清理。
			return priorDocs(prevManifest), err
		}
		rel := strings.TrimPrefix(obj.Key, prefix)
		if rel == "" || !safeObjectDocRelPath(rel) {
			continue
		}
		relPath := filepath.FromSlash(rel)
		target := filepath.Join(docsDir, relPath)
		if !withinDir(docsDir, target) {
			continue
		}
		desired[relPath] = struct{}{}
		entry := ManifestEntry{
			Kind:   "doc",
			Name:   filepath.Base(rel),
			Path:   RelativeMaterialPath(DocsDirName, rel),
			Source: "object_storage",
			Size:   obj.Size,
			ETag:   obj.ETag,
		}
		prevEntry, hadPrev := previousDocs[entry.Path]
		if obj.Size > maxDocObjectBytes {
			errs = append(errs, fmt.Sprintf("文档 %s 超过 %dMB 上限已跳过", rel, maxDocObjectBytes>>20))
			if hadPrev {
				entries = append(entries, prevEntry)
			}
			continue
		}

		upToDate := false
		if dstInfo, statErr := os.Stat(target); statErr == nil && dstInfo.Mode().IsRegular() &&
			dstInfo.Size() == obj.Size && hadPrev && prevEntry.SHA256 != "" && prevEntry.Size == obj.Size &&
			(obj.ETag == "" || prevEntry.ETag == obj.ETag) {
			upToDate = true
		}
		if upToDate {
			entry.SHA256 = prevEntry.SHA256
			entries = append(entries, entry)
			continue
		}
		data, getErr := client.GetObject(ctx, obj.Key, maxDocObjectBytes)
		if getErr != nil {
			errs = append(errs, fmt.Sprintf("下载对象存储文档 %s 失败：%v", rel, getErr))
			if hadPrev {
				entries = append(entries, prevEntry)
			}
			continue
		}
		sum := sha256.Sum256(data)
		entry.SHA256 = hex.EncodeToString(sum[:])
		if writeErr := writeFileAtomic(target, data, 0o644); writeErr != nil {
			errs = append(errs, fmt.Sprintf("写入文档投影 %s 失败：%v", rel, writeErr))
			if hadPrev {
				entries = append(entries, prevEntry)
			}
			continue
		}
		if !obj.LastModified.IsZero() {
			_ = os.Chtimes(target, time.Now(), obj.LastModified)
		}
		entries = append(entries, entry)
	}

	// 只有列表完整拉取成功才清理远端已删除对象对应的旧文件。
	if err := cleanupDocsDir(docsDir, desired); err != nil {
		errs = append(errs, fmt.Sprintf("清理旧文档投影失败：%v", err))
	}
	if len(errs) > 0 {
		return entries, errors.New(strings.Join(errs, "；"))
	}
	return entries, nil
}

// safeObjectDocRelPath 校验对象相对路径能安全落到本地文件系统（Windows/Linux 通用约束）。
func safeObjectDocRelPath(rel string) bool {
	if !validRelativeMaterialPath(rel) || strings.ContainsRune(rel, '\\') {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".git" || len(seg) > 180 || strings.ContainsAny(seg, `:"<>|?*`) || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
			return false
		}
	}
	return true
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
