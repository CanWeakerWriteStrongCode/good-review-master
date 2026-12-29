package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"good-review-master/logutil"
)

// SandboxWorkspaceDirName 把任意逻辑工作区键（如 qq:<ws>:<group>）映射为稳定、安全的目录段名：
// 保留可读的规范化前缀（最长 36 字符）+ sha256 前 8 位哈希，保证同一 key 恒定映射同一目录且无路径穿越。
func SandboxWorkspaceDirName(key string) string {
	sum := sha256.Sum256([]byte(key))
	shortHash := hex.EncodeToString(sum[:])[:8]
	var b strings.Builder
	for _, r := range key {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	prefix := strings.Trim(b.String(), "_")
	if len(prefix) > 36 {
		prefix = prefix[:36]
	}
	if prefix == "" {
		prefix = "ws"
	}
	return prefix + "_" + shortHash
}

func (s *Service) lockWorkspaceDir(key string) func() {
	s.wsLocksMu.Lock()
	m, ok := s.wsLocks[key]
	if !ok {
		m = &sync.Mutex{}
		s.wsLocks[key] = m
	}
	s.wsLocksMu.Unlock()
	m.Lock()
	return func() { m.Unlock() }
}

func (s *Service) sandboxIdleTTL(specTTL time.Duration) time.Duration {
	ttl := specTTL
	if ttl <= 0 {
		ttl = s.defaultTTL
	}
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}
	return ttl
}

// reclaimRunningSandboxesInWorkspace 挂载共享工作目录前，确认同工作区下其它会话遗留的 running 沙箱全部停止。
func (s *Service) reclaimRunningSandboxesInWorkspace(ctx context.Context, workspaceDirKey, excludeSessionID string) error {
	if s.store == nil {
		return nil
	}
	rows, err := s.store.ListRunningSandboxInstancesByWorkspaceKey(ctx, workspaceDirKey, excludeSessionID)
	if err != nil || len(rows) == 0 {
		return err
	}
	for _, inst := range rows {
		if err := s.stopInstanceIfAlive(ctx, inst.ID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) stopInstanceIfAlive(ctx context.Context, sandboxID string) error {
	stCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	st, err := s.provider.Status(stCtx, sandboxID)
	cancel()
	if err != nil || !strings.EqualFold(st.State, "running") {
		_ = s.store.MarkPlatformSandboxStopped(ctx, sandboxID, "workspace_reuse_cleanup")
		return nil
	}
	logutil.Info("共享工作目录前回收仍在运行的旧沙箱容器", "sandbox_id", sandboxID)
	if err := s.provider.Stop(ctx, sandboxID); err != nil {
		logutil.Warn("回收旧沙箱容器失败", "sandbox_id", sandboxID, "err", err)
	}
	// 轮询等待容器真正退出（最多 20s），杜绝新旧容器同时挂载写同一目录。
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		stCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		st, err := s.provider.Status(stCtx, sandboxID)
		cancel()
		if err != nil || !strings.EqualFold(st.State, "running") {
			_ = s.store.MarkPlatformSandboxStopped(ctx, sandboxID, "workspace_reuse_cleanup")
			return nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	return nil
}

// touchSandboxActivity 在真实任务活动发生时节流续期沙箱空闲 TTL：
// 仅当剩余有效期不足一半空闲 TTL 时才调用 OpenSandbox RenewExpiration 并更新台账 expires_at。
func (s *Service) touchSandboxActivity(sessionID string) {
	if s.store == nil || s.provider == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	// 只有远程沙箱需要实例续期；本地 local 进程 provider 无容器过期概念。
	if s.provider.Name() == "local" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		inst, ok, err := s.store.GetActivePlatformSandboxForSession(ctx, sessionID)
		if err != nil || !ok {
			return
		}
		ttl := s.sandboxIdleTTL(s.defaultTTL)
		now := time.Now()
		// 节流窗口：剩余时间 > ttl/2 说明刚续过期，跳过。
		if inst.ExpiresAt > 0 && inst.ExpiresAt-now.Unix() > int64(ttl/time.Second)/2 {
			return
		}
		if r, ok := s.provider.(interface {
			Renew(ctx context.Context, id string, ttl time.Duration) error
		}); ok {
			if err := r.Renew(ctx, inst.ID, ttl); err != nil {
				logutil.Warn("沙箱空闲 TTL 续期失败", "sandbox_id", inst.ID, "err", err)
			}
		}
		newExpires := now.Add(ttl).Unix()
		_ = s.store.UpdatePlatformSandboxExpiresAt(ctx, inst.ID, newExpires)
	}()
}
