//go:build !windows

package proc

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

func setAttr(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// Hide 在 Windows 上让子进程不弹出控制台窗口；其他系统无需处理。
func Hide(*exec.Cmd) {}

// KillTree 向整个进程组发送 SIGTERM，2 秒后发送 SIGKILL。
func KillTree(c *exec.Cmd) error {
	if c.Process == nil {
		return nil
	}
	pgid := c.Process.Pid
	err := syscall.Kill(-pgid, syscall.SIGTERM)
	time.AfterFunc(2*time.Second, func() { _ = syscall.Kill(-pgid, syscall.SIGKILL) })
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		return c.Process.Kill()
	}
	return nil
}
