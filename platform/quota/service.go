// Package quota 提供云 Harness 平台多租户配额解析、规格限额校验与租户级 QPS 限流。
package quota

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	platformsandbox "good-review-master/platform/sandbox"
	"good-review-master/state"

	"golang.org/x/time/rate"
)

// Service 配额服务。
type Service struct {
	store *state.Store

	mu       sync.Mutex
	limiters map[string]limiterEntry
}

type limiterEntry struct {
	qps     float64
	limiter *rate.Limiter
}

// NewService 构造配额服务。
func NewService(store *state.Store) *Service {
	return &Service{store: store, limiters: make(map[string]limiterEntry)}
}

// Effective 解析租户/App 的有效配额：
// 先取租户级默认（app_id=”），再用该 App 的专属行中非 0 字段覆盖（0 表示继承租户级）。
func (s *Service) Effective(ctx context.Context, tenantID, appID string) (state.PlatformQuota, error) {
	if s == nil || s.store == nil {
		return state.PlatformQuota{}, nil
	}
	base, _, err := s.store.GetPlatformQuota(ctx, tenantID, "")
	if err != nil {
		return state.PlatformQuota{}, err
	}
	base.TenantID, base.AppID = tenantID, ""
	if strings.TrimSpace(appID) == "" {
		return base, nil
	}
	appQ, ok, err := s.store.GetPlatformQuota(ctx, tenantID, appID)
	if err != nil || !ok {
		return base, err
	}
	base.AppID = appID
	overlayNonZero(&base, appQ)
	return base, nil
}

func overlayNonZero(base *state.PlatformQuota, override state.PlatformQuota) {
	if override.MaxConcurrentSessions != 0 {
		base.MaxConcurrentSessions = override.MaxConcurrentSessions
	}
	if override.MaxConcurrentSandboxes != 0 {
		base.MaxConcurrentSandboxes = override.MaxConcurrentSandboxes
	}
	if override.MaxSessionTTLSeconds != 0 {
		base.MaxSessionTTLSeconds = override.MaxSessionTTLSeconds
	}
	if override.MaxCPUMillicores != 0 {
		base.MaxCPUMillicores = override.MaxCPUMillicores
	}
	if override.MaxMemoryMB != 0 {
		base.MaxMemoryMB = override.MaxMemoryMB
	}
	if override.APIQPS != 0 {
		base.APIQPS = override.APIQPS
	}
	if override.MaxWebhookAttempts != 0 {
		base.MaxWebhookAttempts = override.MaxWebhookAttempts
	}
}

// CheckSpec 校验沙箱规格（TTL/CPU/内存）是否超出配额。超限返回 *state.PlatformQuotaExceededError。
func CheckSpec(q state.PlatformQuota, spec platformsandbox.SandboxSpec) error {
	if q.MaxSessionTTLSeconds > 0 && spec.TTL > 0 {
		ttlSec := int(spec.TTL / time.Second)
		if ttlSec > q.MaxSessionTTLSeconds {
			return &state.PlatformQuotaExceededError{Resource: "max_session_ttl_seconds", Max: q.MaxSessionTTLSeconds, Current: ttlSec, Unit: "s"}
		}
	}
	if q.MaxCPUMillicores > 0 {
		cpuMC := ParseCPUMillicores(spec.Resources.CPU)
		if cpuMC > q.MaxCPUMillicores {
			return &state.PlatformQuotaExceededError{Resource: "max_cpu_millicores", Max: q.MaxCPUMillicores, Current: cpuMC, Unit: "m"}
		}
	}
	if q.MaxMemoryMB > 0 {
		memMB := ParseMemoryMB(spec.Resources.Memory)
		if memMB > q.MaxMemoryMB {
			return &state.PlatformQuotaExceededError{Resource: "max_memory_mb", Max: q.MaxMemoryMB, Current: memMB, Unit: "MB"}
		}
	}
	return nil
}

// ParseCPUMillicores 解析 "500m" / "2" / "1.5" 形式的 CPU 规格为毫核数（非法返回 0，交给沙箱后端报错）。
func ParseCPUMillicores(raw string) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if strings.HasSuffix(s, "m") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "m"))
		if err != nil || n < 0 {
			return 0
		}
		return n
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 {
		return 0
	}
	return int(f*1000 + 0.5)
}

// ParseMemoryMB 解析 "512Mi" / "1Gi" / "2GB" / 纯字节数字 形式的内存规格为 MB（按 1024 进制换算 Ki/Mi/Gi）。
func ParseMemoryMB(raw string) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	units := []struct {
		suffix string
		mult   float64
	}{
		{"KiB", 1.0 / 1024}, {"Ki", 1.0 / 1024},
		{"MiB", 1}, {"Mi", 1},
		{"GiB", 1024}, {"Gi", 1024},
		{"TiB", 1024 * 1024}, {"Ti", 1024 * 1024},
		{"KB", 1000.0 / (1024 * 1024)}, {"K", 1.0 / 1024},
		{"MB", 1000.0 * 1000 / (1024 * 1024)}, {"M", 1},
		{"GB", 1000.0 * 1000 * 1000 / (1024 * 1024)}, {"G", 1024},
	}
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			num := strings.TrimSpace(strings.TrimSuffix(s, u.suffix))
			f, err := strconv.ParseFloat(num, 64)
			if err != nil || f < 0 {
				return 0
			}
			return int(f*u.mult + 0.999)
		}
	}
	// 纯整数按字节处理
	bytesVal, err := strconv.ParseInt(s, 10, 64)
	if err != nil || bytesVal <= 0 {
		return 0
	}
	return int(bytesVal/(1024*1024) + 1)
}

// AllowQPS 按租户检查 QPS 限流：qps<=0 或未配置直接放行；否则按令牌桶限流（突发容量取 max(2, 2*qps)）。
func (s *Service) AllowQPS(tenantID string, qps float64) bool {
	if s == nil || qps <= 0 {
		return true
	}
	if tenantID == "" {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.limiters[tenantID]
	if !ok || entry.qps != qps {
		burst := int(qps*2 + 0.999)
		if burst < 2 {
			burst = 2
		}
		entry = limiterEntry{qps: qps, limiter: rate.NewLimiter(rate.Limit(qps), burst)}
		s.limiters[tenantID] = entry
	}
	return entry.limiter.Allow()
}

// ValidateQuota 校验配额行字段合法性（负数不合法）。
func ValidateQuota(q state.PlatformQuota) error {
	if strings.TrimSpace(q.TenantID) == "" {
		return fmt.Errorf("quota tenant_id 必填")
	}
	if q.MaxConcurrentSessions < 0 || q.MaxConcurrentSandboxes < 0 || q.MaxSessionTTLSeconds < 0 ||
		q.MaxCPUMillicores < 0 || q.MaxMemoryMB < 0 || q.APIQPS < 0 || q.MaxWebhookAttempts < 0 || q.MaxWebhookAttempts > 16 {
		return fmt.Errorf("配额数值不能为负，且 max_webhook_attempts 不能超过 16")
	}
	return nil
}
