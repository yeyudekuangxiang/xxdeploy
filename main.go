// xxdeploy：本地发布编排器。Go 服务只监听回环地址，页面在浏览器中打开（浏览器版），
// 或在 Wails 桌面窗口中打开（桌面版，构建标签 desktop）。两者共用同一套服务、页面和数据目录。
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"xxdeploy/internal/actions"
)

// version 构建时通过 -ldflags "-X main.version=..." 注入。
var version = "dev"

func defaultDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".xxdeploy"
	}
	return filepath.Join(home, ".xxdeploy")
}

// options 命令行参数。
type options struct {
	dataDir   string
	listen    string
	noBrowser bool
	dev       bool
}

func main() {
	// git 拉取代码时以 GIT_ASKPASS 方式调用本程序获取仓库密码：输出后立即退出。
	if actions.HandleAskpass() {
		return
	}
	var o options
	flag.StringVar(&o.dataDir, "data", defaultDataDir(), "数据目录（数据库、令牌、加密密钥、日志、工作目录）")
	flag.StringVar(&o.listen, "listen", "", "监听地址，覆盖设置页配置；只允许回环地址，例如 127.0.0.1:5080")
	flag.BoolVar(&o.noBrowser, "no-browser", false, "启动后不自动打开浏览器（浏览器版）")
	flag.BoolVar(&o.dev, "dev", false, "开发模式：允许 Vite 开发服务器（其他回环端口）访问接口")
	showVersion := flag.Bool("version", false, "显示版本后退出")
	_ = flag.CommandLine.Parse(launchArgs(os.Args[1:]))
	if *showVersion {
		fmt.Println("xxdeploy", version, edition)
		return
	}
	run(o)
}

// launchArgs 去掉 macOS 从访达启动应用时可能附带的 -psn_ 进程序列号参数。
func launchArgs(args []string) []string {
	out := args[:0:0]
	for _, a := range args {
		if !strings.HasPrefix(a, "-psn_") {
			out = append(out, a)
		}
	}
	return out
}
