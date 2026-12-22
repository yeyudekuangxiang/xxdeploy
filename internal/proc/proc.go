// Package proc 负责子进程的进程树管理：超时或取消时终止整个进程树。
package proc

import (
	"os/exec"
	"time"
)

// WaitDelay 主进程退出（或被取消）后，等待输出管道关闭的最长时间。
// 防止孙进程（例如 MSBuild 节点）占用管道导致 Wait 卡住。
const WaitDelay = 5 * time.Second

// Prepare 设置独立进程组与取消行为。必须在 Start 之前调用。
func Prepare(c *exec.Cmd) {
	setAttr(c)
	c.Cancel = func() error { return KillTree(c) }
	c.WaitDelay = WaitDelay
}
