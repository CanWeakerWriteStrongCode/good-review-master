package telemetry

import "github.com/prometheus/client_golang/prometheus"

// 云 Harness 平台指标（P5）。遵循本包原则：声明在包级但不 init 注册，统一由 NewRegistry 注册；
// 标签取值全部走下面的归一化函数或枚举集合，禁止把 session_id/run_id/原始 URL 放进 label（防基数爆炸）。
var (
	// PlatformSessionStartDuration 会话创建到 ready 的耗时分布（P50/P95 由 histogram_quantile 计算）。
	PlatformSessionStartDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "platform_session_start_duration_seconds",
		Help:    "平台会话启动耗时（秒），按 provider 与结果分组",
		Buckets: []float64{0.5, 1, 2, 3, 5, 10, 20, 30, 60, 120},
	}, []string{"provider", "result"})

	// PlatformSandboxStartTotal 沙箱启动尝试次数（用于计算启动成功率）。
	PlatformSandboxStartTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "platform_sandbox_start_total",
		Help: "平台沙箱启动次数（provider / ok|error）",
	}, []string{"provider", "result"})

	// PlatformSandboxRunning 当前台账标记为 running 的沙箱数（每次创建/停止/孤儿回收后按 DB 同步）。
	PlatformSandboxRunning = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "platform_sandbox_running",
		Help: "当前平台运行中沙箱实例数（台账 running 计数）",
	})

	// PlatformRunsFinishedTotal 进入终态的 Run 次数（status: completed/failed/cancelled）。
	PlatformRunsFinishedTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "platform_runs_finished_total",
		Help: "平台 Run 终态计数（completed / failed / cancelled）",
	}, []string{"status"})

	// PlatformEventsTotal 平台会话事件计数（type 限定已知枚举，未知归 other）。
	PlatformEventsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "platform_events_total",
		Help: "平台会话事件落库计数（按归一化事件类型分组）",
	}, []string{"type"})

	// PlatformQuotaRejectedTotal 配额拒绝次数（resource 限定配额字段名）。
	PlatformQuotaRejectedTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "platform_quota_rejected_total",
		Help: "平台配额超限拒绝次数（按配额维度分组）",
	}, []string{"resource"})

	// PlatformGitProxyRequestsTotal Git 代理请求计数（action: fetch/push；result: ok/denied/error）。
	PlatformGitProxyRequestsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "platform_git_proxy_requests_total",
		Help: "Git 代理请求次数（action / result）",
	}, []string{"action", "result"})
)

var knownPlatformEventTypes = map[string]bool{
	"session.started": true, "session.failed": true,
	"run.queued": true, "run.started": true, "run.completed": true, "run.failed": true, "run.cancelled": true,
	"message.delta": true, "tool.called": true, "reply": true,
}

// PlatformEventTypeLabel 归一化事件类型标签，未知类型统一归 other。
func PlatformEventTypeLabel(t string) string {
	if knownPlatformEventTypes[t] {
		return t
	}
	return "other"
}

var knownQuotaResources = map[string]bool{
	"max_concurrent_sessions": true, "max_concurrent_sandboxes": true,
	"max_session_ttl_seconds": true, "max_cpu_millicores": true, "max_memory_mb": true,
}

// PlatformQuotaResourceLabel 归一化配额维度标签。
func PlatformQuotaResourceLabel(r string) string {
	if knownQuotaResources[r] {
		return r
	}
	return "other"
}

// PlatformRunStatusLabel 归一化 Run 终态标签。
func PlatformRunStatusLabel(s string) string {
	switch s {
	case "completed", "failed", "cancelled":
		return s
	default:
		return "failed"
	}
}

// PlatformGitResultLabel 按 HTTP 状态码映射 Git 代理结果标签。
func PlatformGitResultLabel(httpStatus int) string {
	switch {
	case httpStatus >= 200 && httpStatus < 400:
		return ResultOK
	case httpStatus >= 400 && httpStatus < 500:
		return "denied"
	default:
		return ResultError
	}
}
