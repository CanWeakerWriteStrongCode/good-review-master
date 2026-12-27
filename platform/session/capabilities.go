package session

// Capabilities 描述当前 harness 后端（本地/沙盒等）支持的能力。
//
// 上层（web/server、app）据此判断是否开放某项功能或满足前置条件，
// 而不是依赖 platform.runtime 的具体字符串名称。
type Capabilities struct {
	// Exec 是否支持命令执行（dsh-exec / 管理台 Shell 侧栏）。
	Exec bool
	// WebUI 是否支持内嵌 DSH Web 反代（/harness-ui/<session_id>/）。
	WebUI bool
	// MultiSession 是否每 Session 独立隔离实例（QQ 远程沙箱任务要求）。
	MultiSession bool
	// PullMode 是否由 harness 侧主动拉取 Run（PullQueueBridge）。
	PullMode bool
}
