//go:build windows

package proc

import (
	"os/exec"
	"strconv"
	"syscall"
)

// createNoWindow 子进程不创建控制台窗口。桌面版是图形界面程序，没有这个标志时
// 每启动一个 svn、git、dotnet 都会闪出一个黑色控制台窗口。
const createNoWindow = 0x08000000

func setAttr(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | createNoWindow}
}

// Hide 让子进程不弹出控制台窗口（用于不需要进程树管理的短命令）。
func Hide(c *exec.Cmd) {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.HideWindow = true
	c.SysProcAttr.CreationFlags |= createNoWindow
}

// KillTree 使用 taskkill /T /F 终止进程树。
func KillTree(c *exec.Cmd) error {
	if c.Process == nil {
		return nil
	}
	k := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(c.Process.Pid))
	Hide(k)
	if err := k.Run(); err != nil {
		return c.Process.Kill()
	}
	return nil
}
