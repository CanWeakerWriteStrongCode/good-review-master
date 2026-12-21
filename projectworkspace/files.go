package projectworkspace

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"good-review-master/state"
)

// syncProjectFiles 把当前群窗口已下载的群文件投影到该窗口的 knowledge/files/。
// 优先硬链接内容寻址 blob（失败则复制），清理已不在当前窗口集合中的旧投影文件。
func syncProjectFiles(store *state.Store, filesRoot, workspaceRoot, projectID, workspaceID, groupID, groupSeg string) ([]ManifestEntry, error) {
	rows, err := store.ListDownloadedProjectFiles(projectID, workspaceID, groupID)
	if err != nil {
		return nil, fmt.Errorf("读取群窗口群文件失败：%w", err)
	}
	knowledgeDir := KnowledgeDir(workspaceRoot, workspaceID, projectID, groupSeg)
	filesDir := filepath.Join(knowledgeDir, FilesDirName)
	if err := os.MkdirAll(filesDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建资料 files 目录失败：%w", err)
	}

	groupRefs := make(map[string]string)
	msgRefs := make(map[string]string)
	groupRef := func(workspaceID, groupID string) string {
		key := workspaceID + "\x00" + groupID
		if ref, ok := groupRefs[key]; ok {
			return ref
		}
		ref := store.GroupRef(workspaceID, groupID)
		groupRefs[key] = ref
		return ref
	}
	msgRef := func(workspaceID, groupID, messageID string) string {
		key := workspaceID + "\x00" + groupID + "\x00" + messageID
		if ref, ok := msgRefs[key]; ok {
			return ref
		}
		ref := store.MessageRef(workspaceID, groupID, messageID)
		msgRefs[key] = ref
		return ref
	}

	desired := make(map[string]struct{}, len(rows))
	entries := make([]ManifestEntry, 0, len(rows))
	errs := make([]string, 0)
	for _, row := range rows {
		fileName := MaterialFileName(row.ID, row.FileName)
		target := filepath.Join(filesDir, fileName)
		if !withinDir(filesDir, target) {
			errs = append(errs, fmt.Sprintf("文件 %d 目标路径越界", row.ID))
			continue
		}
		desired[fileName] = struct{}{}

		displayName := strings.TrimSpace(row.FileName)
		if displayName == "" {
			displayName = fileName
		}
		entry := ManifestEntry{
			Kind:   "file",
			Name:   displayName,
			Path:   RelativeMaterialPath(FilesDirName, fileName),
			Source: "group_file",
			FileID: state.FormatRef(state.RefFile, row.ID),
			MsgID:  msgRef(row.WorkspaceID, row.GroupID, row.MessageID),
			Group:  groupRef(row.WorkspaceID, row.GroupID),
			Sender: strings.TrimSpace(row.SenderName),
			TS:     row.TS,
			SHA256: row.SHA256,
			Size:   row.Size,
		}

		src, problem := resolveDownloadedSource(filesRoot, row)
		if problem == "" {
			if err := ensureProjectedFile(src, target, row.SHA256); err != nil {
				problem = fmt.Sprintf("投影文件 %d 失败：%v", row.ID, err)
			}
		}
		if problem != "" {
			errs = append(errs, problem)
			// 失败时若旧副本仍在，保留它（不破坏已有可读内容）。
			if info, statErr := os.Stat(target); statErr != nil || !info.Mode().IsRegular() {
				continue
			}
			if entry.Size <= 0 {
				entry.Size = fileSize(target)
			}
		} else if entry.Size <= 0 {
			entry.Size = fileSize(target)
		}
		if entry.SHA256 == "" {
			if sum, sumErr := fileSHA256(target); sumErr == nil {
				entry.SHA256 = sum
			}
		}
		entries = append(entries, entry)
	}

	// 清理掉不再属于项目的投影文件。
	if removed, err := cleanupDirEntries(filesDir, desired); err != nil {
		errs = append(errs, fmt.Sprintf("清理旧群文件投影失败：%v", err))
	} else {
		_ = removed
	}

	if len(errs) > 0 {
		return entries, fmt.Errorf("%s", strings.Join(errs, "；"))
	}
	return entries, nil
}

func resolveDownloadedSource(filesRoot string, row state.MessageFile) (string, string) {
	local := strings.TrimSpace(row.LocalPath)
	if local == "" {
		return "", fmt.Sprintf("文件 %d 缺少 local_path", row.ID)
	}
	if !filepath.IsAbs(local) {
		local = filepath.Join(filesRoot, local)
	}
	local = filepath.Clean(local)
	if !withinDir(filesRoot, local) {
		return "", fmt.Sprintf("文件 %d 的 local_path 不在 files.root 内", row.ID)
	}
	info, err := os.Stat(local)
	if err != nil {
		return "", fmt.Sprintf("文件 %d 本地副本不可用：%v", row.ID, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Sprintf("文件 %d 本地副本不是普通文件", row.ID)
	}
	return local, ""
}

func fileSize(path string) int64 {
	if info, err := os.Stat(path); err == nil {
		return info.Size()
	}
	return 0
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ensureProjectedFile 确保 target 是 src 的可用投影：优先硬链接，不支持则复制；
// 先写同目录临时文件再 rename 替换，模型不会读到半截文件。
func ensureProjectedFile(src, target, wantSHA string) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !srcInfo.Mode().IsRegular() {
		return fmt.Errorf("源不是普通文件")
	}
	if dstInfo, err := os.Stat(target); err == nil && dstInfo.Mode().IsRegular() && dstInfo.Size() == srcInfo.Size() {
		if os.SameFile(srcInfo, dstInfo) {
			return nil
		}
		sum := wantSHA
		if sum == "" {
			if computed, err := fileSHA256(src); err == nil {
				sum = computed
			}
		}
		if sum != "" {
			if got, err := fileSHA256(target); err == nil && strings.EqualFold(got, sum) {
				return nil
			}
		}
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".material-*")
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
	if err := os.Link(src, tmpPath); err != nil {
		if err := copyFile(src, tmpPath); err != nil {
			return err
		}
	}
	if err := os.Rename(tmpPath, target); err != nil {
		if removeErr := os.Remove(target); removeErr == nil {
			if retryErr := os.Rename(tmpPath, target); retryErr == nil {
				cleanup = false
				return nil
			}
		}
		return err
	}
	cleanup = false
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return nil
}

// cleanupDirEntries 删除 dir 下不在 desired 中的条目（文件名 → 是否保留）。
func cleanupDirEntries(dir string, desired map[string]struct{}) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	for _, item := range entries {
		if _, keep := desired[item.Name()]; keep {
			continue
		}
		target := filepath.Join(dir, item.Name())
		if !withinDir(dir, target) {
			continue
		}
		if err := os.RemoveAll(target); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}
