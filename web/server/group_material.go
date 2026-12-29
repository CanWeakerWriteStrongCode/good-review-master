package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"good-review-master/projectworkspace"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

// 平台沙箱按需拉取群资料（群文件 / 群图片）：
// 本地 projectworkspace worker 已把文件/图片投影到窗口 knowledge/ 目录并生成 manifest.json，
// 这里把索引与文件字节以只读流式接口提供给沙箱内插件（平台短期令牌严格限定绑定群窗口）。

func (s *Server) harnessWorkspaceRootAbs() string {
	root := strings.TrimSpace(s.cfg().AppHarness.WorkspaceRoot)
	if root == "" {
		root = "data/superagent-sessions"
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return root
	}
	return abs
}

func groupKnowledgePaths(st *state.Store, workspaceRoot, wsID, groupID string) (projectID, knowledgeDir, manifestPath string, ok bool) {
	pg, found, err := st.ProjectOfGroup(wsID, groupID)
	if err != nil || !found || strings.TrimSpace(pg.ProjectID) == "" {
		return "", "", "", false
	}
	groupRef := projectworkspace.GroupDirSegment(st, wsID, groupID)
	kdir := projectworkspace.KnowledgeDir(workspaceRoot, wsID, pg.ProjectID, groupRef)
	return pg.ProjectID, kdir, filepath.Join(kdir, projectworkspace.ManifestFileName), true
}

func (s *Server) handleInternalGroupManifest(c *gin.Context) {
	st := s.harnessStore()
	if st == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "state 未初始化"})
		return
	}
	wsID := strings.TrimSpace(c.Query("workspace_id"))
	groupID := strings.TrimSpace(c.Query("group_id"))
	if wsID == "" || groupID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workspace_id 与 group_id 必填"})
		return
	}
	if s.denyIfGroupOutsideBinding(c, wsID, groupID) {
		return
	}
	projectID, _, manifestPath, ok := groupKnowledgePaths(st, s.harnessWorkspaceRootAbs(), wsID, groupID)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "该群未关联项目或无法定位资料目录"})
		return
	}
	manifest := projectworkspace.Manifest{
		WorkspaceID: wsID,
		ProjectID:   projectID,
		GroupID:     groupID,
		GeneratedAt: time.Now().Unix(),
		Files:       []projectworkspace.ManifestEntry{},
		Images:      []projectworkspace.ManifestEntry{},
		Docs:        []projectworkspace.ManifestEntry{},
	}
	if raw, err := os.ReadFile(manifestPath); err == nil {
		var parsed projectworkspace.Manifest
		if json.Unmarshal(raw, &parsed) == nil {
			if parsed.Files == nil {
				parsed.Files = []projectworkspace.ManifestEntry{}
			}
			if parsed.Images == nil {
				parsed.Images = []projectworkspace.ManifestEntry{}
			}
			if parsed.Docs == nil {
				parsed.Docs = []projectworkspace.ManifestEntry{}
			}
			// 不信任文件内标识，强制回写请求绑定的群窗口标识。
			parsed.WorkspaceID, parsed.ProjectID, parsed.GroupID = wsID, projectID, groupID
			manifest = parsed
		}
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, manifest)
}

func (s *Server) handleInternalGroupFile(c *gin.Context) {
	st := s.harnessStore()
	if st == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "state 未初始化"})
		return
	}
	wsID := strings.TrimSpace(c.Query("workspace_id"))
	groupID := strings.TrimSpace(c.Query("group_id"))
	relPath := strings.TrimSpace(c.Query("path"))
	if wsID == "" || groupID == "" || relPath == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workspace_id、group_id 与 path 必填"})
		return
	}
	if s.denyIfGroupOutsideBinding(c, wsID, groupID) {
		return
	}
	norm := strings.ReplaceAll(relPath, "\\", "/")
	if strings.HasPrefix(norm, "/") || strings.Contains(norm, "..") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "非法资料路径"})
		return
	}
	if !strings.HasPrefix(norm, projectworkspace.KnowledgeDirName+"/"+projectworkspace.FilesDirName+"/") &&
		!strings.HasPrefix(norm, projectworkspace.KnowledgeDirName+"/"+projectworkspace.ImagesDirName+"/") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "仅支持下载 knowledge/files/ 或 knowledge/images/ 下的资料"})
		return
	}
	_, knowledgeDir, _, ok := groupKnowledgePaths(st, s.harnessWorkspaceRootAbs(), wsID, groupID)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "该群未关联项目或无法定位资料目录"})
		return
	}
	target := filepath.Join(knowledgeDir, filepath.FromSlash(strings.TrimPrefix(norm, projectworkspace.KnowledgeDirName+"/")))
	relToRoot, err := filepath.Rel(knowledgeDir, target)
	if err != nil || relToRoot == "." || strings.HasPrefix(relToRoot, "..") || filepath.IsAbs(relToRoot) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "非法资料路径"})
		return
	}
	f, err := os.Open(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			c.JSON(http.StatusNotFound, gin.H{"error": "资料文件不存在或尚未下载到本地"})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "读取资料失败"})
		}
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		c.JSON(http.StatusBadRequest, gin.H{"error": "目标不是文件"})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Type", "application/octet-stream")
	c.Status(http.StatusOK)
	_, _ = io.Copy(c.Writer, io.LimitReader(f, info.Size()))
}
