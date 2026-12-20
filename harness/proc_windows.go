//go:build windows

package harness

import (
	"os/exec"
	"strconv"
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
