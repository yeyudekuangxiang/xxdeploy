package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ErrLocked 数据目录正被另一个 xxdeploy 进程使用。
var ErrLocked = errors.New("数据目录正被另一个 xxdeploy 使用")

const lockName = "xxdeploy.lock"

// dirLock 数据目录的独占锁：同一个数据目录同时只能由一个 xxdeploy（浏览器版或桌面版）打开，
// 否则两个执行引擎会同时执行同一个流程。进程退出（包括崩溃）时操作系统自动释放。
type dirLock struct {
	f *os.File
}

// lockDir 获取数据目录的锁，锁文件中记录进程号，供被拒绝的进程提示。
func lockDir(dir string) (*dirLock, error) {
	path := filepath.Join(dir, lockName)
	f, err := lockFile(path)
	if err != nil {
		if errors.Is(err, ErrLocked) {
			if pid := readPID(path); pid > 0 {
				return nil, fmt.Errorf("%w（进程 %d）", ErrLocked, pid)
			}
		}
		return nil, err
	}
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	}
	return &dirLock{f: f}, nil
}

func (l *dirLock) release() {
	if l == nil || l.f == nil {
		return
	}
	unlockFile(l.f)
	l.f.Close()
	l.f = nil
}

func readPID(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return pid
}
