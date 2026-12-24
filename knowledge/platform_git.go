package knowledge

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"good-review-master/state"
)

// 平台 Git 代理 scope 前缀：psess~<sessionID> 或 psess~<sessionID>:<knowledgeSourceID>。
const platformGitScopePrefix = "psess~"

// PlatformGitTarget 平台会话对应的解密后仓库配置（仅存在于 Go 服务端）。
type PlatformGitTarget struct {
	TenantID          string
	AppID             string
	SessionID         string
	SourceID          string
	RepoURL           string
	RepoRef           string
	RepoCredential    *state.ProjectRepoCredential
	ProtectedBranches []string
}

// IsPlatformGitScope 判断 scope 是否为平台会话代理 scope。
func IsPlatformGitScope(scope string) bool {
	return strings.HasPrefix(strings.TrimSpace(scope), platformGitScopePrefix)
}

// SetPlatformGitSupport 注入平台知识源解析器与审计落库回调（平台启用时由 web/server 调用一次）。
func (s *Service) SetPlatformGitSupport(
	resolver func(context.Context, string) (*PlatformGitTarget, error),
	sink func(GitProxyAudit),
) {
	s.platformGitMu.Lock()
	defer s.platformGitMu.Unlock()
	s.platformGitResolver = resolver
	s.auditSink = sink
}

func (s *Service) resolvePlatformGitTarget(ctx context.Context, scope string) (*PlatformGitTarget, error) {
	s.platformGitMu.RLock()
	resolver := s.platformGitResolver
	s.platformGitMu.RUnlock()
	if resolver == nil {
		return nil, errors.New("平台 Git 知识源解析未配置")
	}
	return resolver(ctx, scope)
}

func (s *Service) signPlatformGitProxyToken(scope, sourceID string, exp int64) string {
	// 使用独立域字符串，避免与项目级令牌（scope|projectID|exp）混用。
	mac := hmac.New(sha256.New, s.gitProxyKey())
	_, _ = mac.Write([]byte("platform-git|" + scope + "|" + sourceID + "|" + strconv.FormatInt(exp, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

func parseExpToken(token string) (exp int64, sig string, err error) {
	expStr, sig, found := strings.Cut(strings.TrimSpace(token), ".")
	if !found || sig == "" {
		return 0, "", errors.New("代理令牌格式错误")
	}
	exp, err = strconv.ParseInt(expStr, 10, 64)
	return exp, sig, err
}

// ProxyURLForPlatformScope 为平台会话生成带短期令牌的 git 代理 remote 地址。
// scope 形如 psess~<sessionID>[:<sourceID>]，令牌 HMAC 绑定 scope + sourceID + exp（24h 有效）。
func (s *Service) ProxyURLForPlatformScope(ctx context.Context, scope, proxyBase string) (*GitProxyRepoURL, error) {
	scope = strings.TrimSpace(scope)
	if !IsPlatformGitScope(scope) {
		return nil, errors.New("scope 应以 psess~ 开头")
	}
	target, err := s.resolvePlatformGitTarget(ctx, scope)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(target.RepoURL) == "" {
		return nil, errors.New("知识源未配置 repo_url")
	}
	base, err := url.Parse(strings.TrimSpace(proxyBase))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, errors.New("无法确定 git 代理地址（缺少 host）")
	}
	exp := time.Now().Add(gitProxyTokenTTL).Unix()
	tok := strconv.FormatInt(exp, 10) + "." + s.signPlatformGitProxyToken(scope, target.SourceID, exp)
	u := *base
	u.User = url.UserPassword(scope, tok)
	u.Path = "/gitproxy/repo"
	u.RawQuery = ""
	u.Fragment = ""
	return &GitProxyRepoURL{URL: u.String(), ExpiresAt: exp, Branch: strings.TrimSpace(target.RepoRef)}, nil
}
