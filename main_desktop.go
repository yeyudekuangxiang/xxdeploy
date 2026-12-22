//go:build desktop

package main

// 桌面版：Wails v3 窗口加载本机服务的页面。
//
// 服务、页面、数据目录与浏览器版完全相同（见 internal/app），窗口只是代替浏览器打开登录链接；
// 服务每次启动监听随机端口，仍只接受回环地址和访问令牌。网页里做不到的事情（保存文件对话框、
// 打开系统浏览器 / 访达）由 desktop 实现 api.Desktop 接口提供。

import (
	_ "embed"
	"fmt"
	"html"
	"io"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"xxdeploy/internal/app"
	"xxdeploy/internal/shellenv"
)

// edition 版本说明中显示的形态。
const edition = "桌面版"

//go:embed build/appicon.png
var appIcon []byte

// desktop 实现 api.Desktop。
type desktop struct {
	wails  *application.App
	window atomic.Pointer[application.WebviewWindow]
}

func (d *desktop) SaveFile(name string) (string, error) {
	dlg := d.wails.Dialog.SaveFile().SetFilename(name).CanCreateDirectories(true)
	if dir := downloadsDir(); dir != "" {
		dlg.SetDirectory(dir)
	}
	if w := d.window.Load(); w != nil {
		dlg.AttachToWindow(w)
	}
	return dlg.PromptForSingleSelection()
}

func (d *desktop) OpenURL(u string) error { return d.wails.Browser.OpenURL(u) }

func (d *desktop) OpenPath(dir string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", dir)
	case "windows":
		cmd = exec.Command("explorer", dir)
	default:
		cmd = exec.Command("xdg-open", dir)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait() // explorer 成功时也返回非零退出码，不检查
	return nil
}

func downloadsDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	if dir := filepath.Join(home, "Downloads"); isDir(dir) {
		return dir
	}
	return ""
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// setupLog 桌面版没有控制台：日志写入数据目录下的 xxdeploy-desktop.log（超过 5 MB 时轮换），从终端启动时同时输出到终端。
func setupLog(dataDir string) string {
	path := filepath.Join(dataDir, "xxdeploy-desktop.log")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return ""
	}
	if fi, err := os.Stat(path); err == nil && fi.Size() > 5<<20 {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return ""
	}
	log.SetOutput(io.MultiWriter(os.Stderr, f))
	log.SetFlags(log.LstdFlags)
	return path
}

// run 桌面版入口。
func run(o options) {
	logPath := setupLog(o.dataDir)
	log.Printf("xxdeploy %s %s 启动", version, edition)
	if runtime.GOOS == "darwin" {
		// 从访达 / 程序坞启动时 PATH 只有系统目录，先读取登录 shell 的环境（svn、dotnet、凭据环境变量）
		if added, err := shellenv.Import(5 * time.Second); err != nil {
			log.Printf("读取登录 shell 环境失败，改用常见目录：%v", err)
		} else if len(added) > 0 {
			log.Printf("已从登录 shell 补充环境变量：%s", strings.Join(added, "、"))
		}
	}

	d := &desktop{}
	var srv *app.App
	var quitConfirmed atomic.Bool
	wapp := application.New(application.Options{
		Name:        "xxdeploy",
		Description: "xxdeploy 发布编排器",
		Icon:        appIcon,
		// 窗口加载的是本机服务的页面，内置资源只在出错时用不到
		Assets: application.AssetOptions{Handler: http.NotFoundHandler()},
		Logger: slog.New(slog.NewTextHandler(log.Writer(), &slog.HandlerOptions{Level: slog.LevelWarn})),
		Mac:    application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: true},
		// 再次打开时激活已有窗口（第二个进程在这里直接退出，不会碰数据目录）
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: "com.yeyudekuangxiang.xxdeploy",
			OnSecondInstanceLaunch: func(application.SecondInstanceData) {
				if w := d.window.Load(); w != nil {
					w.UnMinimise()
					w.Show()
					w.Focus()
				}
			},
		},
		ShouldQuit: func() bool {
			if quitConfirmed.Load() || srv == nil {
				return true
			}
			if !confirmQuit(d.wails, srv) {
				return false
			}
			quitConfirmed.Store(true)
			return true
		},
		OnShutdown: func() {
			if srv != nil {
				log.Printf("正在退出：终止运行中的执行……")
				srv.Close()
			}
		},
		KeyBindings: reloadKeys(),
		// 信号由 quitOnSignal 处理：不弹退出确认，并且保证进程最终会退出
		DisableDefaultSignalHandler: true,
	})
	d.wails = wapp

	var startErr error
	srv, startErr = app.Start(app.Options{DataDir: o.dataDir, Listen: o.listen, AnyPort: true, Dev: o.dev, Version: version, Desktop: d})
	opts := application.WebviewWindowOptions{
		Name:             "main",
		Title:            "xxdeploy",
		Width:            1360,
		Height:           880,
		MinWidth:         1100,
		MinHeight:        680,
		BackgroundColour: application.NewRGB(245, 247, 250),
	}
	if startErr != nil {
		log.Printf("启动失败：%v", startErr)
		srv = nil
		opts.Width, opts.Height, opts.MinWidth, opts.MinHeight = 720, 420, 560, 360
		opts.HTML = errorPage(startErr, logPath)
	} else {
		log.Printf("服务已启动：%s，数据目录 %s", srv.URL(), srv.Dir) // 不记录带令牌的登录链接
		opts.URL = srv.LoginURL()
	}
	go quitOnSignal(wapp, &quitConfirmed, srv)
	win := wapp.Window.NewWithOptions(opts)
	d.window.Store(win)
	// 关闭窗口即退出：有执行正在进行时先确认（退出会中断正在执行的步骤）
	win.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		if srv == nil || quitConfirmed.Load() {
			return
		}
		if !confirmQuit(wapp, srv) {
			e.Cancel()
			return
		}
		quitConfirmed.Store(true)
	})
	if runtime.GOOS == "darwin" {
		wapp.Menu.Set(macMenu(wapp, d, srv))
	}

	if err := wapp.Run(); err != nil {
		log.Printf("窗口运行出错：%v", err)
	}
	if srv != nil {
		srv.Close()
	}
}

// confirmQuit 有执行正在进行时询问是否退出；没有时直接返回 true。
func confirmQuit(wapp *application.App, srv *app.App) bool {
	n := srv.Server.ActiveExecutions()
	if n == 0 {
		return true
	}
	quit := false
	dlg := wapp.Dialog.Question().
		SetTitle("退出 xxdeploy？").
		SetMessage(fmt.Sprintf("有 %d 个执行正在进行（步骤执行中、等待确认或自动执行倒计时）。\n退出会中断正在执行的步骤；之后重新打开 xxdeploy，可以重试该步骤。", n))
	yes := dlg.AddButton("退出")
	no := dlg.AddButton("取消")
	dlg.SetDefaultButton(no)
	dlg.SetCancelButton(no)
	yes.OnClick(func() { quit = true })
	dlg.Show() // 不附着到窗口：模态对话框，返回时已经知道用户的选择
	return quit
}

// quitOnSignal 从终端按 Ctrl+C 或用 kill 结束时退出，与浏览器版一样不再确认，直接中断运行中的执行。
// 窗口上有保存对话框等模态窗口时 macOS 会拒绝退出请求：10 秒内没有正常退出（或再次收到信号）就关闭服务后直接结束进程。
func quitOnSignal(wapp *application.App, confirmed *atomic.Bool, srv *app.App) {
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	sig := <-ch
	log.Printf("收到信号 %v，正在退出", sig)
	confirmed.Store(true)
	go wapp.Quit()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
	}
	log.Printf("窗口没有正常退出（可能有对话框未关闭），直接结束进程")
	if srv != nil {
		srv.Close() // 只会执行一次：正常退出流程正在关闭服务时，这里等它完成
	}
	os.Exit(1)
}

// reloadKeys Windows 上没有菜单栏，用 F5 / Ctrl+R 重新载入页面（macOS 由菜单提供 ⌘R）。
func reloadKeys() map[string]func(application.Window) {
	if runtime.GOOS == "darwin" {
		return nil
	}
	reload := func(w application.Window) { w.Reload() }
	return map[string]func(application.Window){"F5": reload, "CmdOrCtrl+R": reload}
}

// errorPage 启动失败（例如数据目录正被浏览器版使用）时窗口显示的说明。
func errorPage(err error, logPath string) string {
	logLine := ""
	if logPath != "" {
		logLine = `<p class="muted">日志：` + html.EscapeString(logPath) + `</p>`
	}
	return `<!doctype html><html><head><meta charset="utf-8"><style>
body{margin:0;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif;background:#f5f7fa;color:#1f2328}
main{padding:36px 40px}h1{font-size:18px;margin:0 0 14px;color:#b91c1c}
p{font-size:14px;line-height:1.7;margin:0 0 10px;word-break:break-all}.muted{color:#6b7280;font-size:12px}
</style></head><body><main><h1>xxdeploy 无法启动</h1><p>` + html.EscapeString(err.Error()) + `</p>` + logLine +
		`<p class="muted">处理后关闭此窗口，再重新打开 xxdeploy。</p></main></body></html>`
}
