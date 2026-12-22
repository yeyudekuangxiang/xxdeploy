//go:build desktop

package main

import (
	"log"

	"github.com/wailsapp/wails/v3/pkg/application"

	"xxdeploy/internal/app"
)

// macMenu macOS 的应用菜单（中文）。编辑菜单必须存在，否则输入框里的 ⌘C / ⌘V / ⌘A 不起作用。
func macMenu(wapp *application.App, d *desktop, srv *app.App) *application.Menu {
	menu := application.NewMenu()

	// 第一个菜单是应用菜单，系统以应用名显示
	appm := menu.AddSubmenu("xxdeploy")
	addRole(appm, application.About, "关于 xxdeploy")
	appm.AddSeparator()
	addRole(appm, application.Hide, "隐藏 xxdeploy")
	addRole(appm, application.HideOthers, "隐藏其他")
	addRole(appm, application.ShowAll, "全部显示")
	appm.AddSeparator()
	addRole(appm, application.Quit, "退出 xxdeploy")

	file := menu.AddSubmenu("文件")
	if srv != nil {
		file.Add("在浏览器中打开").OnClick(func(*application.Context) {
			if err := d.OpenURL(srv.LoginURL()); err != nil {
				log.Printf("打开浏览器失败：%v", err)
			}
		})
		file.Add("打开数据目录").OnClick(func(*application.Context) {
			if err := d.OpenPath(srv.Dir); err != nil {
				log.Printf("打开数据目录失败：%v", err)
			}
		})
		file.AddSeparator()
	}
	addRole(file, application.CloseWindow, "关闭窗口")

	edit := menu.AddSubmenu("编辑")
	addRole(edit, application.Undo, "撤销")
	addRole(edit, application.Redo, "重做")
	edit.AddSeparator()
	addRole(edit, application.Cut, "剪切")
	addRole(edit, application.Copy, "拷贝")
	addRole(edit, application.Paste, "粘贴")
	addRole(edit, application.SelectAll, "全选")

	view := menu.AddSubmenu("显示")
	view.Add("重新载入").SetAccelerator("CmdOrCtrl+R").OnClick(func(*application.Context) {
		if w := d.window.Load(); w != nil {
			w.Reload()
		}
	})
	view.AddSeparator()
	addRole(view, application.ResetZoom, "实际大小")
	addRole(view, application.ZoomIn, "放大")
	addRole(view, application.ZoomOut, "缩小")
	view.AddSeparator()
	addRole(view, application.ToggleFullscreen, "进入全屏幕")

	win := menu.AddSubmenu("窗口")
	addRole(win, application.Minimise, "最小化")
	addRole(win, application.Zoom, "缩放")
	win.AddSeparator()
	addRole(win, application.Front, "前置全部窗口")
	return menu
}

// addRole 添加系统角色菜单项（行为由系统提供），只换成中文名称。
func addRole(m *application.Menu, role application.Role, label string) {
	m.AddRole(role)
	if item := m.FindByRole(role); item != nil {
		item.SetLabel(label)
	}
}
