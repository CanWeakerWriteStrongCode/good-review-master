package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"good-review-master/knowledge"
	"good-review-master/logutil"
	platformapi "good-review-master/platform/api"
	platformbackend "good-review-master/platform/backend"
	platknowledge "good-review-master/platform/knowledge"
	platformquota "good-review-master/platform/quota"
	platformsecret "good-review-master/platform/secret"
	platformsession "good-review-master/platform/session"
	templatesvc "good-review-master/platform/template"
	webhookservice "good-review-master/platform/webhook"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

// registerPlatformRoutes 挂载云 Harness 平台 /v1 接口（平台随主程序始终启动）。
func (s *Server) registerPlatformRoutes(engine *gin.Engine) {
	startup := s.cfg()

	st := s.platformStoreRef()
	var (
		svc        *platformsession.Service
		tmplSvc    *templatesvc.Service
		ksMgr      *platknowledge.Manager
		gitSvc     *knowledge.Service
		whMgr      *webhookservice.Manager
		secretBrkr *platformsecret.Broker
	)
	if st != nil {
		svc = s.getPlatformService(st)
		tmplSvc = templatesvc.NewService(st)
		passphrase := startup.CredentialKey
		if passphrase == "" {
			passphrase = startup.JWTSecret
		}
		if broker, bErr := s.getPlatformBroker(passphrase); bErr == nil {
			secretBrkr = broker
			ksMgr = platknowledge.NewManager(st, broker)
			whMgr = webhookservice.NewManager(st, broker)
			s.wirePlatformGitProxy(st, ksMgr)
			s.wirePlatformWebhooks(st, broker, svc)
		} else {
			logutil.Error("平台 Secret Broker 初始化失败", "err", bErr)
		}
		gitSvc, _ = s.pullKnowledgeService()
	} else {
		logutil.Error("平台已启用但 state Store 未初始化，跳过默认租户/App seed 与 SessionService")
	}
	if err := platformapi.RegisterRoutes(engine, platformapi.Options{
		BasePath:              startup.Platform.BasePath,
		DefaultTenant:         startup.Platform.DefaultTenant,
		DefaultApp:            startup.Platform.DefaultApp,
		JWTSecret:             startup.JWTSecret,
		Store:                 st,
		SessionService:        svc,
		TemplateService:       tmplSvc,
		KnowledgeMgr:          ksMgr,
		GitProxyIssuer:        gitSvc,
		PublicBaseURLForProxy: startup.Platform.PublicBaseURL,
		WebhookManager:        whMgr,
		SecretBroker:          secretBrkr,
		QuotaService:          s.getPlatformQuotaService(st),
		ChatTicketIssuer:      s.getDSHProxyManager(),
	}); err != nil {
		logutil.Error("平台路由注册失败（默认租户/App seed 出错）", "err", err)
		return
	}
	s.registerPlatformConsole(engine)
	logutil.Info("平台 API 已挂载",
		"base_path", startup.Platform.BasePath,
		"default_tenant", startup.Platform.DefaultTenant,
		"default_app", startup.Platform.DefaultApp,
		"admin_console", "/platform-console/")
}

// getPlatformBroker 获取共享的 Secret Broker（含 platform.previous_secret_keys 历史口令）。
func (s *Server) getPlatformBroker(passphrase string) (*platformsecret.Broker, error) {
	s.platformMu.Lock()
	defer s.platformMu.Unlock()
	if s.platformBroker != nil {
		return s.platformBroker, nil
	}
	broker, err := platformsecret.NewWithPrevious(passphrase, s.cfg().Platform.PreviousSecretKeys)
	if err != nil {
		return nil, err
	}
	s.platformBroker = broker
	return broker, nil
}

// getPlatformQuotaService 获取共享的配额服务实例（/v1 限流与 /api/platform 配置管理共用同一份令牌桶缓存）。
func (s *Server) getPlatformQuotaService(st *state.Store) *platformquota.Service {
	s.platformMu.Lock()
	defer s.platformMu.Unlock()
	if s.platformQuotaSvc == nil {
		s.platformQuotaSvc = platformquota.NewService(st)
	}
	return s.platformQuotaSvc
}

// wirePlatformWebhooks 把平台会话事件接入 Webhook 投递器（只挂一次）。
func (s *Server) wirePlatformWebhooks(st *state.Store, broker *platformsecret.Broker, svc *platformsession.Service) {
	s.platformMu.Lock()
	defer s.platformMu.Unlock()
	if s.platformWebhookDisp != nil || svc == nil {
		return
	}
	disp := webhookservice.NewDispatcher(st, broker, webhookservice.DispatcherOptions{})
	s.platformWebhookDisp = disp
	svc.AddEventListener(disp.HandleEvent)
}

// wirePlatformGitProxy 给知识服务注入平台知识源解析器与审计落库回调（保留原有内存审计环形）。
func (s *Server) wirePlatformGitProxy(st *state.Store, mgr *platknowledge.Manager) {
	svc, err := s.pullKnowledgeService()
	if err != nil {
		logutil.Warn("平台 Git 代理未就绪", "err", err)
		return
	}
	svc.SetPlatformGitSupport(
		func(ctx context.Context, scope string) (*knowledge.PlatformGitTarget, error) {
			t, err := mgr.ResolveGitScope(ctx, scope)
			if err != nil {
				return nil, err
			}
			return &knowledge.PlatformGitTarget{
				TenantID: t.TenantID, AppID: t.AppID, SessionID: t.SessionID, SourceID: t.SourceID,
				RepoURL: t.RepoURL, RepoRef: t.RepoRef, RepoCredential: t.RepoCredential,
				ProtectedBranches: t.ProtectedBranches,
			}, nil
		},
		func(entry knowledge.GitProxyAudit) {
			if entry.SessionID == "" {
				return // 仅平台会话令牌落平台审计表；项目请求仍走原管理端审计
			}
			detail, _ := json.Marshal(map[string]any{
				"scope": entry.Scope, "source_id": entry.ProjectID, "service": entry.Service,
				"op": entry.Op, "action": entry.Action, "http_status": entry.Status,
				"duration_ms": entry.DurationMS, "refs": entry.Refs, "error": entry.Error,
			})
			statusText := "success"
			if entry.Status >= 400 && entry.Status < 500 {
				statusText = "denied"
			} else if entry.Status >= 500 {
				statusText = "failed"
			}
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if err := st.AppendPlatformAuditLog(ctx, state.PlatformAuditLog{
					TenantID: entry.TenantID, AppID: entry.AppID, SessionID: entry.SessionID,
					Actor: entry.Scope, Action: "git." + entry.Action, Target: entry.ProjectID,
					Status: statusText, DetailJSON: string(detail),
				}); err != nil {
					logutil.Warn("平台 Git 代理审计落库失败", "err", err)
				}
			}()
		},
	)
}

func (s *Server) platformStoreRef() *state.Store {
	if s.platformStore != nil {
		return s.platformStore
	}
	return s.harnessStore()
}

func (s *Server) getPlatformService(st *state.Store) *platformsession.Service {
	quotaSvc := s.getPlatformQuotaService(st)
	s.platformMu.Lock()
	defer s.platformMu.Unlock()
	if s.platformSessionSvc != nil {
		return s.platformSessionSvc
	}
	cfg := s.cfg()
	root := filepath.Join(cfg.Platform.WorkspaceRoot, "platform")

	passphrase := cfg.CredentialKey
	if passphrase == "" {
		passphrase = cfg.JWTSecret
	}
	broker, bErr := platformsecret.NewWithPrevious(passphrase, cfg.Platform.PreviousSecretKeys)
	if bErr != nil {
		logutil.Warn("平台 Secret Broker 创建失败（会话令牌签发降级）", "err", bErr)
	}

	harnessBackend, err := newPlatformBackend(cfg, root, s.getLocalHarnessEnsurer)
	if err != nil {
		logutil.Warn("平台 Harness Backend 创建失败，回退本地模式", "runtime", cfg.Platform.Runtime, "err", err)
		harnessBackend, _ = platformbackend.New(platformbackend.Options{
			Name:          "local",
			WorkspaceRoot: root,
			PluginURL:     cfg.Platform.PluginURL,
			HarnessToken:  cfg.HarnessToken,
		})
	}

	var svc *platformsession.Service
	envForSession := func(sessionID string) map[string]string {
		return harnessBackend.EnvForSession(platformbackend.EnvContext{
			SessionID:  sessionID,
			IssueToken: svc.IssueInternalToken,
		})
	}
	svc = platformsession.NewService(platformsession.Options{
		Store:               st,
		Provider:            harnessBackend,
		Bridge:              harnessBackend.Bridge(),
		Templates:           templatesvc.NewService(st),
		DefaultImage:        cfg.Platform.SandboxImage,
		DefaultTTL:          time.Duration(cfg.Platform.SandboxTTLSeconds) * time.Second,
		EnvForSession:       envForSession,
		Broker:              broker,
		DefaultTenant:       cfg.Platform.DefaultTenant,
		DefaultApp:          cfg.Platform.DefaultApp,
		WorkspaceRoot:       root,
		Quota:               quotaSvc,
		SerializePull:       harnessBackend.SerializePull(),
		Capabilities:        harnessBackend.Capabilities(),
		SandboxHostDataRoot: cfg.Platform.SandboxHostDataRoot,
	})
	s.platformSessionSvc = svc
	s.platformBackend = harnessBackend
	s.startPlatformReplyDispatcher(svc, st)
	harnessBackend.Recover(context.Background(), svc)
	return svc
}

// getPlatformBackend 返回当前平台的 Harness Backend（供 DSH 反代等按能力/端点访问）。
// 测试若直接注入 platformSessionSvc 而未走 getPlatformService，则按已有 Provider 现场包一层兜底。
func (s *Server) getPlatformBackend(st *state.Store) platformbackend.Backend {
	_ = s.getPlatformService(st)
	s.platformMu.Lock()
	defer s.platformMu.Unlock()
	if s.platformBackend != nil {
		return s.platformBackend
	}
	if s.platformSessionSvc != nil {
		return platformbackend.FromSandboxProvider(s.platformSessionSvc.Provider())
	}
	return nil
}

// handleInternalPlatformEvent 接收插件桥接器回传的 Run 事件（Bearer harness_token，挂在 /internal/* 下）。
func (s *Server) handleInternalPlatformEvent(c *gin.Context) {
	st := s.platformStoreRef()
	if st == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "存储未初始化"})
		return
	}
	var ev platformsession.BridgeEvent
	if err := c.ShouldBindJSON(&ev); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体不是合法 JSON"})
		return
	}
	if !s.platformCallbackAuthorized(c, ev.SessionID) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	svc := s.getPlatformService(st)
	if err := svc.HandleBridgeEvent(c.Request.Context(), ev); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, platformsession.ErrNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, platformsession.ErrInvalidInput) {
			status = http.StatusBadRequest
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// platformCallbackAuthorized 校验平台内部回调：允许全局 harness_token 或绑定该 sessionID 的短期 pst_ 令牌。
func (s *Server) platformCallbackAuthorized(c *gin.Context, sessionID string) bool {
	raw := strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	if expected := strings.TrimSpace(s.cfg().HarnessToken); expected != "" && raw == expected {
		return true
	}
	st := s.platformStoreRef()
	if st == nil {
		return false
	}
	return s.getPlatformService(st).VerifyInternalToken(raw, sessionID)
}

// handleInternalPlatformClaimRun 沙箱内插件轮询领取下一个 queued Run（POST /internal/platform/runs/claim）。
func (s *Server) handleInternalPlatformClaimRun(c *gin.Context) {
	st := s.platformStoreRef()
	if st == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "存储未初始化"})
		return
	}
	var req struct {
		SessionID string `json:"session_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.SessionID) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "session_id 必填"})
		return
	}
	if !s.platformCallbackAuthorized(c, req.SessionID) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	svc := s.getPlatformService(st)
	claim, ok, err := svc.ClaimNextRun(c.Request.Context(), req.SessionID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	resp := gin.H{"claimed": false}
	if ok {
		resp = gin.H{
			"claimed": true, "run_id": claim.RunID, "session_id": claim.SessionID,
			"prompt": claim.Prompt, "cwd": claim.Cwd, "harness_session_id": claim.HarnessSessionID,
			"kind": claim.Kind, "input": claim.Input,
		}
	}
	// pst_ 会话令牌滑动续签：复用插件每 1.5s 一次的 claim 轮询，令牌剩余有效期不足阈值时顺带下发新令牌（未领到 Run 也下发）。
	rawToken := strings.TrimSpace(strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer "))
	if strings.HasPrefix(rawToken, "pst_") {
		const refreshThreshold = platformsession.SandboxInternalTokenTTL / 3
		if exp, ok := platformsession.ExpiresAtFromInternalToken(rawToken); ok && time.Until(time.Unix(exp, 0)) < refreshThreshold {
			newToken := svc.IssueInternalToken(req.SessionID, platformsession.SandboxInternalTokenTTL)
			resp["session_token"] = newToken
			if newExp, ok := platformsession.ExpiresAtFromInternalToken(newToken); ok {
				resp["token_expires_at"] = newExp
			}
		}
	}
	c.JSON(http.StatusOK, resp)
}

// PlatformSessionServiceForApp 供 app 层（如通讯平台渠道任务桥接）获取共享的平台会话服务。
func (s *Server) PlatformSessionServiceForApp() (*platformsession.Service, error) {
	st := s.platformStoreRef()
	if st == nil {
		return nil, errors.New("存储未初始化")
	}
	return s.getPlatformService(st), nil
}

// VerifyPlatformMCPToken 校验平台会话短期 pst_ 令牌（用于内嵌 MCP 允许渠道群沙箱访问）。
// 仅开放绑定了渠道群窗口元数据且未停止的平台会话令牌；普通平台会话没有群窗口知识权限。
func (s *Server) VerifyPlatformMCPToken(rawToken string) bool {
	_, ok := s.platformChannelBindingForToken(context.Background(), strings.TrimSpace(rawToken))
	return ok
}

// VerifyPlatformMCPScope 供内嵌 MCP 校验 pst_ 令牌调用工具时传入的 scope（r<id>/t<id>）属于其绑定群窗口。
func (s *Server) VerifyPlatformMCPScope(rawToken, scope string) bool {
	b, ok := s.platformChannelBindingForToken(context.Background(), strings.TrimSpace(rawToken))
	if !ok {
		return false
	}
	return scopeAllowedForBinding(context.Background(), s.platformStoreRef(), b, scope)
}

// sandboxLLMBaseURL 把控制面配置中的回环模型地址改写为沙箱可达的地址（取 publicBaseURL 的主机，即 docker 网关）。
func sandboxLLMBaseURL(rawURL, publicBaseURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	pu, err := url.Parse(strings.TrimSpace(publicBaseURL))
	if err != nil || pu.Hostname() == "" {
		return rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return rawURL
	}
	switch strings.ToLower(u.Hostname()) {
	case "127.0.0.1", "localhost", "0.0.0.0", "::1":
		if port := u.Port(); port != "" {
			u.Host = net.JoinHostPort(pu.Hostname(), port)
		} else {
			u.Host = pu.Hostname()
		}
	}
	return u.String()
}
