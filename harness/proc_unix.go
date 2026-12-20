//go:build !windows

package harness

import (
	"os/exec"
	"syscall"
	"time"
)

func prepareCommand(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	// Setsid 让子进程脱离父进程的会话与控制终端：主程序退出或终端挂断不会带走 harness。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// killProcessTree 先给进程组发 SIGTERM，3 秒后仍未退出则 SIGKILL。
func killProcessTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	pid := cmd.Process.Pid
	if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil {
		return cmd.Process.Kill()
	}
	time.AfterFunc(3*time.Second, func() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	})
	return nil
}
