package projectworkspace

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"good-review-master/conversation"
	"good-review-master/state"
)

// syncProjectImages 把当前群窗口已下载的群图片投影到该窗口的 knowledge/images/。
// 优先硬链接内容寻址 blob（失败则复制），并附带 image_notes 的全局文字描述；
// 清理已不在当前窗口集合中的旧投影文件。
func syncProjectImages(store *state.Store, filesRoot, workspaceRoot, projectID, workspaceID, groupID, groupSeg string) ([]ManifestEntry, error) {
	rows, err := store.ListDownloadedProjectImages(projectID, workspaceID, groupID)
	if err != nil {
		return nil, fmt.Errorf("读取群窗口群图片失败：%w", err)
	}
	knowledgeDir := KnowledgeDir(workspaceRoot, workspaceID, projectID, groupSeg)
	imagesDir := filepath.Join(knowledgeDir, ImagesDirName)
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建资料 images 目录失败：%w", err)
	}

	ids := make([]conversation.ImageID, 0, len(rows))
	for _, row := range rows {
		if strings.TrimSpace(row.SHA256) != "" {
			ids = append(ids, conversation.ImageID{SHA: row.SHA256, Size: row.Size})
		}
	}
	notes := map[conversation.ImageID]conversation.ImageNote{}
	var noteErr error
	if len(ids) > 0 {
		got, err := store.GetImageNotes(ids)
		if err != nil {
			noteErr = err
		} else {
			notes = got
		}
	}
	return makeProjectImagesEntries(store, filesRoot, imagesDir, rows, notes, noteErr)
}

func makeProjectImagesEntries(store *state.Store, filesRoot, imagesDir string, rows []state.MessageImage, notes map[conversation.ImageID]conversation.ImageNote, noteErr error) ([]ManifestEntry, error) {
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
	if noteErr != nil {
		errs = append(errs, fmt.Sprintf("读取图片描述失败：%v", noteErr))
	}
	for _, row := range rows {
		fileName := MaterialImageFileName(row.ID, row.FileName)
		target := filepath.Join(imagesDir, fileName)
		if !withinDir(imagesDir, target) {
			errs = append(errs, fmt.Sprintf("图片 %d 目标路径越界", row.ID))
			continue
		}
		desired[fileName] = struct{}{}

		displayName := strings.TrimSpace(row.FileName)
		if displayName == "" {
			displayName = fileName
		}
		entry := ManifestEntry{
			Kind:    "image",
			Name:    displayName,
			Path:    RelativeMaterialPath(ImagesDirName, fileName),
			Source:  "group_image",
			ImageID: row.ImageRef(),
			MsgID:   msgRef(row.WorkspaceID, row.GroupID, row.MessageID),
			Group:   groupRef(row.WorkspaceID, row.GroupID),
			Sender:  strings.TrimSpace(row.SenderName),
			TS:      row.TS,
			SHA256:  row.SHA256,
			Size:    row.Size,
			Width:   row.Width,
			Height:  row.Height,
		}
		if note, ok := notes[conversation.ImageID{SHA: row.SHA256, Size: row.Size}]; ok {
			entry.Description = strings.TrimSpace(note.Note)
		}

		src, problem := resolveDownloadedImageSource(filesRoot, row)
		if problem == "" {
			if err := ensureProjectedFile(src, target, row.SHA256); err != nil {
				problem = fmt.Sprintf("投影图片 %d 失败：%v", row.ID, err)
			}
		}
		if problem != "" {
			errs = append(errs, problem)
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

	if _, err := cleanupDirEntries(imagesDir, desired); err != nil {
		errs = append(errs, fmt.Sprintf("清理旧群图片投影失败：%v", err))
	}
	if len(errs) > 0 {
		return entries, fmt.Errorf("%s", strings.Join(errs, "；"))
	}
	return entries, nil
}

func resolveDownloadedImageSource(filesRoot string, row state.MessageImage) (string, string) {
	local := strings.TrimSpace(row.LocalPath)
	if local == "" {
		return "", fmt.Sprintf("图片 %d 缺少 local_path", row.ID)
	}
	if !filepath.IsAbs(local) {
		local = filepath.Join(filesRoot, local)
	}
	local = filepath.Clean(local)
	if !withinDir(filesRoot, local) {
		return "", fmt.Sprintf("图片 %d 的 local_path 不在 files.root 内", row.ID)
	}
	info, err := os.Stat(local)
	if err != nil {
		return "", fmt.Sprintf("图片 %d 本地副本不可用：%v", row.ID, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Sprintf("图片 %d 本地副本不是普通文件", row.ID)
	}
	return local, ""
}
