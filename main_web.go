//go:build !desktop

package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"

	"xxdeploy/internal/app"
	"xxdeploy/web"
)

// edition 版本说明中显示的形态。
const edition = "浏览器版"

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		log.Printf("自动打开浏览器失败，请手动访问上面的地址: %v", err)
		return
	}
	go cmd.Wait()
}

// run 浏览器版：启动本机服务，打印登录链接并打开浏览器，Ctrl+C 退出。
func run(o options) {
	log.SetFlags(log.LstdFlags)
	a, err := app.Start(app.Options{DataDir: o.dataDir, Listen: o.listen, Dev: o.dev, Version: version})
	if err != nil {
		log.Fatal(err)
	}
	loginURL := a.LoginURL()
	fmt.Printf("xxdeploy %s 已启动\n  数据目录: %s\n  访问地址: %s\n  （链接含访问令牌，请勿分享；按 Ctrl+C 退出）\n", version, a.Dir, loginURL)
	if web.FS() == nil {
		fmt.Println("  注意：前端尚未构建，页面不可用。请执行 make web 后重新编译。")
	}
	if !o.noBrowser {
		openBrowser(loginURL)
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	fmt.Println("正在退出：终止运行中的执行……")
	a.Close()
}
