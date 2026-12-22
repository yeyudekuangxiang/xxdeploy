package app

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
)

// TestStartLocksDataDir 同一个数据目录只能由一个 xxdeploy 打开（浏览器版和桌面版也不能同时打开）；退出后可以再次打开。
func TestStartLocksDataDir(t *testing.T) {
	dir := t.TempDir()
	a, err := Start(Options{DataDir: dir, AnyPort: true, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if !strings.HasPrefix(a.URL(), "http://127.0.0.1:") || strings.Contains(a.URL(), "token") {
		t.Fatalf("url %q", a.URL())
	}
	// 服务已在监听：未登录 401，带令牌 200
	resp, err := http.Get(a.URL() + "/api/auth/check")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("unauthenticated: %d", resp.StatusCode)
	}
	req, _ := http.NewRequest("GET", a.URL()+"/api/auth/check", nil)
	req.Header.Set("Authorization", "Bearer "+a.Server.Token())
	if resp, err = http.DefaultClient.Do(req); err != nil || resp.StatusCode != 200 {
		t.Fatalf("authenticated: %v %v", resp, err)
	}
	resp.Body.Close()

	_, err = Start(Options{DataDir: dir, AnyPort: true, Version: "test"})
	if !errors.Is(err, ErrLocked) || !strings.Contains(err.Error(), fmt.Sprintf("进程 %d", os.Getpid())) || !strings.Contains(err.Error(), dir) {
		t.Fatalf("second start: %v", err)
	}

	a.Close()
	a.Close() // 可以重复调用
	b, err := Start(Options{DataDir: dir, AnyPort: true, Version: "test"})
	if err != nil {
		t.Fatalf("start after close: %v", err)
	}
	b.Close()
}

// TestStartRejectsNonLoopback 监听地址只能是回环地址；启动失败时释放数据目录。
func TestStartRejectsNonLoopback(t *testing.T) {
	dir := t.TempDir()
	if _, err := Start(Options{DataDir: dir, Listen: "0.0.0.0:5080"}); err == nil || !strings.Contains(err.Error(), "回环地址") {
		t.Fatalf("expected loopback error, got %v", err)
	}
	a, err := Start(Options{DataDir: dir, Listen: "127.0.0.1:0"})
	if err == nil {
		a.Close()
	}
	// 127.0.0.1:0 不是合法的设置值（端口必须在 1-65535），但失败后数据目录必须已经释放
	if errors.Is(err, ErrLocked) {
		t.Fatalf("data dir still locked after failed start: %v", err)
	}
}
