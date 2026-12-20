//go:build windows

package harness

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

const (
	createNewProcessGroup = 0x00000200
	// detachedProcess 让子进程不附着父进程的控制台：关闭控制台窗口 / Ctrl+C 不会连带结束 harness。
	detachedProcess = 0x00000008
)

func prepareCommand(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNewProcessGroup | detachedProcess,
	}
}

// killProcessTree 用 taskkill /T /F 结束整棵进程树：
// npx.cmd → node(npx) → node(dsh) → 子进程，只杀 npx 会留下孤儿 dsh。
func killProcessTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	pid := strconv.Itoa(cmd.Process.Pid)
	kill := exec.Command("taskkill", "/PID", pid, "/T", "/F")
	kill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := kill.Run(); err != nil {
		return cmd.Process.Kill()
	}
	return nil
}

// killListenPort 结束监听指定 TCP 端口的进程（用于停掉旧版 harness 插件进程）：
// netstat -ano 找 LISTENING 的 PID → taskkill /T /F 结束整棵进程树。
func killListenPort(port string) error {
	out, err := exec.Command("netstat", "-ano", "-p", "tcp").Output()
	if err != nil {
		return fmt.Errorf("netstat 失败：%w", err)
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || !strings.EqualFold(fields[0], "TCP") || !strings.EqualFold(fields[3], "LISTENING") {
			continue
		}
		// 本地地址形如 127.0.0.1:19300 / 0.0.0.0:19300 / [::1]:19300
		if idx := strings.LastIndex(fields[1], ":"); idx < 0 || fields[1][idx+1:] != port {
			continue
		}
		pid := fields[4]
		if pid == "0" || seen[pid] {
			continue
		}
		seen[pid] = true
		kill := exec.Command("taskkill", "/PID", pid, "/T", "/F")
		kill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		if err := kill.Run(); err != nil {
			return fmt.Errorf("taskkill PID %s 失败：%w", pid, err)
		}
	}
	if len(seen) == 0 {
		return fmt.Errorf("未找到监听端口 %s 的进程", port)
	}
	return nil
}
