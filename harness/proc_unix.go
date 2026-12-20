//go:build !windows

package harness

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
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

// killListenPort 结束监听指定 TCP 端口的进程（用于停掉旧版 harness 插件进程）。
func killListenPort(port string) error {
	out, err := exec.Command("lsof", "-t", "-iTCP:"+port, "-sTCP:LISTEN").Output()
	pids := strings.Fields(strings.TrimSpace(string(out)))
	if len(pids) == 0 {
		if err != nil {
			return fmt.Errorf("查找监听端口 %s 的进程失败：%w", port, err)
		}
		return fmt.Errorf("未找到监听端口 %s 的进程", port)
	}
	for _, raw := range pids {
		pid, parseErr := strconv.Atoi(raw)
		if parseErr != nil {
			continue
		}
		if killErr := syscall.Kill(pid, syscall.SIGKILL); killErr != nil && killErr != syscall.ESRCH {
			return fmt.Errorf("kill %d 失败：%w", pid, killErr)
		}
	}
	return nil
}
