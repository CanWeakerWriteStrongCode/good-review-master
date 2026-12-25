package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"good-review-master/knowledge"
	"good-review-master/mcpserver"

	"github.com/gin-gonic/gin"
)

func (s *Server) pullKnowledgeService() (*knowledge.Service, error) {
	if s.pullKnowledgeSvc != nil {
		return s.pullKnowledgeSvc, nil
	}
	st := s.platformStoreRef()
	if st == nil {
		return nil, errors.New("项目存储未初始化")
	}
	s.pullKnowledgeOnce.Do(func() {
		s.pullKnowledgeSvc = knowledge.New(st, s.cfg)
	})
	return s.pullKnowledgeSvc, nil
}

// handleInternalDocDownload 供 harness 插件在本机拉取单个云文档字节（POST /internal/knowledge/doc/download）。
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
	if !s.scopeMatchesPlatformBinding(c, s.harnessStore(), req.Scope) {
		c.JSON(http.StatusForbidden, gin.H{"error": "scope 不属于当前平台会话绑定的群窗口"})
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
			status = http.StatusBadRequest
		}
		c.JSON(status, gin.H{"error": msg})
		return
	}
	c.Header("X-Doc-Sha256", sha)
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "application/octet-stream", data)
}

// handleInternalRepoProxyURL 为插件生成带短期令牌的 git 代理 remote 地址（POST /internal/knowledge/repo/proxy-url）。
// 地址里的令牌绑定 scope + 项目 + 过期时间，不是真实 git 凭据；插件只用于配置本地 git remote，不返回给模型。
func (s *Server) handleInternalRepoProxyURL(c *gin.Context) {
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
	if !s.scopeMatchesPlatformBinding(c, s.harnessStore(), req.Scope) {
		c.JSON(http.StatusForbidden, gin.H{"error": "scope 不属于当前平台会话绑定的群窗口"})
		return
	}
	base := requestProxyBase(c.Request)
	var info *knowledge.GitProxyRepoURL
	if knowledge.IsPlatformGitScope(req.Scope) {
		info, err = svc.ProxyURLForPlatformScope(c.Request.Context(), req.Scope, base)
	} else {
		info, err = svc.ProxyURLForScope(mcpserver.KnowledgeScope{Scope: req.Scope}, base)
	}
	if err != nil {
		c.JSON(proxyErrStatus(err), gin.H{"error": err.Error()})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"ok": true, "url": info.URL, "expires_at": info.ExpiresAt, "branch": info.Branch})
}

func requestProxyBase(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]); proto == "https" || proto == "http" {
		scheme = proto
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		host = strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	}
	return scheme + "://" + host
}

// handleInternalRepoBranches 列出项目代码仓库远端分支（Go 端 ls-remote，凭据不出服务端）。
func (s *Server) handleInternalRepoBranches(c *gin.Context) {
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
	if !s.scopeMatchesPlatformBinding(c, s.harnessStore(), req.Scope) {
		c.JSON(http.StatusForbidden, gin.H{"error": "scope 不属于当前平台会话绑定的群窗口"})
		return
	}
	list, err := svc.ListProjectBranches(c.Request.Context(), mcpserver.KnowledgeScope{Scope: req.Scope})
	if err != nil {
		c.JSON(proxyErrStatus(err), gin.H{"error": err.Error()})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, list)
}

// handleAPIGitProxyAudits 管理端查询最近的 git 代理访问审计（内存环形缓冲，最多 500 条）。
func (s *Server) handleAPIGitProxyAudits() gin.HandlerFunc {
	return func(c *gin.Context) {
		svc, err := s.pullKnowledgeService()
		if err != nil {
			failWrap(c, CodeInternal, err, nil)
			return
		}
		limit := 50
		if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
			if n, convErr := strconv.Atoi(raw); convErr == nil && n > 0 {
				limit = n
			}
		}
		items := svc.RecentGitProxyAudits(strings.TrimSpace(c.Query("project_id")), limit)
		c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{"items": items}})
	}
}

// registerGitProxyRoute 挂载 git smart HTTP 凭证代理（独立于 /internal 的 Bearer 鉴权，
// 使用 URL 里的 scope + 短期代理令牌做 Basic 鉴权；令牌只用于访问代理，不是真实仓库凭据）。
func (s *Server) registerGitProxyRoute(engine *gin.Engine) {
	engine.Any("/gitproxy/*rest", func(c *gin.Context) {
		svc, err := s.pullKnowledgeService()
		if err != nil {
			c.String(http.StatusServiceUnavailable, err.Error())
			return
		}
		svc.ServeGitProxy(c.Writer, c.Request)
	})
}

func proxyErrStatus(err error) int {
	if err == nil {
		return http.StatusOK
	}
	msg := err.Error()
	if strings.Contains(msg, "scope") || strings.Contains(msg, "映射") || strings.Contains(msg, "项目") || strings.Contains(msg, "未配置") || strings.Contains(msg, "无效") {
		return http.StatusBadRequest
	}
	return http.StatusBadGateway
}
