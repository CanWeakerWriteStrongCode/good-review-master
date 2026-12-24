package server

import (
	"errors"
	"net/http"
	"strings"

	"good-review-master/knowledge"
	"good-review-master/mcpserver"

	"github.com/gin-gonic/gin"
)

// pullKnowledgeService 惰性复用 knowledge.Service（自带对象列表/正文短缓存）。
// 仅在已鉴权的 /internal 路由下调用。
func (s *Server) pullKnowledgeService() (*knowledge.Service, error) {
	st := s.harnessStore()
	if st == nil {
		return nil, errors.New("项目存储未初始化")
	}
	s.pullKnowledgeOnce.Do(func() {
		s.pullKnowledgeSvc = knowledge.New(st, s.cfg)
	})
	return s.pullKnowledgeSvc, nil
}

// handleInternalDocDownload 供 harness 插件在本机拉取单个云文档字节（POST /internal/knowledge/doc/download）。
// 请求 JSON：{scope, path}；成功返回 application/octet-stream 字节流与 X-Doc-Sha256；失败返回 JSON {error}。
func (s *Server) handleInternalDocDownload(c *gin.Context) {
	svc, err := s.pullKnowledgeService()
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": err.Error()})
		return
	}
	var req struct {
		Scope string `json:"scope"`
		Path  string `json:"path"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64*1024)
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体必须是 JSON {scope, path}"})
		return
	}
	data, sha, err := svc.DownloadDocForScope(c.Request.Context(), mcpserver.KnowledgeScope{Scope: req.Scope}, req.Path)
	if err != nil {
		status := http.StatusBadGateway
		msg := err.Error()
		switch {
		case errors.Is(err, knowledge.ErrPullDocInvalid):
			status = http.StatusBadRequest
		case errors.Is(err, knowledge.ErrPullDocTooLarge):
			status = http.StatusRequestEntityTooLarge
		case strings.Contains(msg, "HTTP 404") || strings.Contains(msg, "NoSuchKey"):
			status = http.StatusNotFound
		case strings.Contains(msg, "scope") || strings.Contains(msg, "项目") || strings.Contains(msg, "object_storage") || strings.Contains(msg, "映射"):
			// scope 越权/未绑定或项目未配云存储属于调用条件不满足，按 400 返回可读原因。
			if strings.Contains(msg, "HTTP 5") {
				status = http.StatusBadGateway
			} else {
				status = http.StatusBadRequest
			}
		}
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.Header("X-Doc-Sha256", sha)
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "application/octet-stream", data)
}

// handleInternalRepoGitSource 下发代码仓库地址与解密凭据给 harness 插件在本机执行 git clone/fetch。
// 凭据只在本进程插件内使用，插件不会把凭据字段返回给模型。
func (s *Server) handleInternalRepoGitSource(c *gin.Context) {
	svc, err := s.pullKnowledgeService()
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": err.Error()})
		return
	}
	var req struct {
		Scope string `json:"scope"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16*1024)
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体必须是 JSON {scope}"})
		return
	}
	src, err := svc.RepoGitSourceForScope(mcpserver.KnowledgeScope{Scope: req.Scope})
	if err != nil {
		status := http.StatusBadGateway
		msg := err.Error()
		if strings.Contains(msg, "未配置代码仓库") || strings.Contains(msg, "scope") || strings.Contains(msg, "映射") || strings.Contains(msg, "项目不存在") {
			status = http.StatusBadRequest
		}
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, src)
}
