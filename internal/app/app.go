// Package app 启动 xxdeploy 服务：打开数据目录、数据库与执行引擎，在回环地址上提供页面与接口。
//
// 浏览器版（用浏览器打开页面）和桌面版（Wails 窗口里打开同一个页面）共用这里的启动流程，
// 两者的数据目录、页面和接口完全相同。
package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"xxdeploy/internal/api"
	"xxdeploy/internal/secret"
	"xxdeploy/internal/store"
	"xxdeploy/web"
)

// Options 启动参数。
type Options struct {
	DataDir string
	// Listen 监听地址；为空时使用设置中的地址。
	Listen string
	// AnyPort 没有指定 Listen 时由系统选择空闲端口（桌面版），不使用设置中的监听地址。
	AnyPort bool
	Dev     bool
	Version string
	// Desktop 桌面版提供的本机能力；浏览器版为 nil。
	Desktop api.Desktop
}

// App 运行中的服务。
type App struct {
	Dir    string
	Server *api.Server

	store     *store.Store
	lock      *dirLock
	http      *http.Server
	closeOnce sync.Once
}

// Start 打开数据目录并开始监听。失败时已打开的资源都会释放。
func Start(o Options) (*App, error) {
	dir, err := filepath.Abs(o.DataDir)
	if err != nil {
		return nil, fmt.Errorf("数据目录无效: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建数据目录失败: %w", err)
	}
	lock, err := lockDir(dir)
	if err != nil {
		if errors.Is(err, ErrLocked) {
			return nil, fmt.Errorf("%w：%s。浏览器版和桌面版不能同时打开同一个数据目录，请先退出正在运行的 xxdeploy", err, dir)
		}
		return nil, fmt.Errorf("锁定数据目录失败: %w", err)
	}
	a := &App{Dir: dir, lock: lock}
	started := false
	defer func() {
		if !started {
			a.release()
		}
	}()

	box, err := secret.Open(filepath.Join(dir, "secret.key"))
	if err != nil {
		return nil, fmt.Errorf("初始化加密密钥失败: %w", err)
	}
	a.store, err = store.Open(filepath.Join(dir, "xxdeploy.db"), box)
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败: %w", err)
	}
	settings, err := a.store.GetSettings()
	if err != nil {
		return nil, fmt.Errorf("读取设置失败: %w", err)
	}
	addr := o.Listen
	switch {
	case addr == "" && o.AnyPort:
		addr = "127.0.0.1:0"
	case addr == "":
		addr = settings.ListenAddr
		fallthrough
	default:
		if err := api.CheckLoopback(addr); err != nil {
			return nil, err
		}
	}

	a.Server, err = api.New(api.Config{Store: a.store, DataDir: dir, Dev: o.Dev, Static: web.FS(), Version: o.Version, Desktop: o.Desktop})
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		a.Server.Close()
		return nil, fmt.Errorf("监听 %s 失败（端口可能已被占用，可用 -listen 指定其他端口）: %w", addr, err)
	}
	a.Server.SetAddr(ln.Addr().String())
	handler := a.Server.Handler()
	if os.Getenv("XXDEPLOY_HTTP_LOG") != "" {
		handler = accessLog(handler)
	}
	a.http = &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := a.http.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("HTTP 服务异常退出: %v", err)
		}
	}()
	started = true
	return a, nil
}

// LoginURL 带访问令牌的登录链接。
func (a *App) LoginURL() string { return a.Server.LoginURL() }

// URL 服务地址（不含令牌，可以写入日志）。
func (a *App) URL() string { return "http://" + a.Server.Addr() }

// Close 中断运行中的执行、关闭 HTTP 服务与数据库，释放数据目录。可以重复调用。
func (a *App) Close() {
	a.closeOnce.Do(func() {
		if a.Server != nil {
			a.Server.Close()
		}
		if a.http != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = a.http.Shutdown(ctx)
			cancel()
		}
		a.release()
	})
}

// accessLog 排查问题用的请求日志（设置环境变量 XXDEPLOY_HTTP_LOG=1 开启）。只记录路径，不记录查询参数（登录链接里有令牌）。
func accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		ua := r.UserAgent()
		if len(ua) > 60 {
			ua = ua[:60] + "…"
		}
		log.Printf("HTTP %s %s %d %s %q", r.Method, r.URL.Path, sw.status, time.Since(start).Round(time.Millisecond), ua)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// Flush 实时推送（SSE）需要。
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (a *App) release() {
	if a.store != nil {
		a.store.Close()
		a.store = nil
	}
	a.lock.release()
}
