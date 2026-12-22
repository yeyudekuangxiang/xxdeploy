package actions

// 工具分组的顺序即“添加步骤”时第一级菜单的顺序，与发布流程的先后一致。
func init() {
	addTool("svn", "SVN", svnPull, svnUpdate)
	addTool("git", "Git", gitPull)
	addTool("dotnet", "dotnet", dotnetPublish, dotnetBuild, dotnetTest)
	addTool("package", "打包", packageTarGz)
	addTool("upload", "上传", uploadFile)
	addTool("files", "远程文件", remoteExtract, remotePreview, remoteBackup, remoteDeploy)
	addTool("service", "服务（systemd）", serviceStop, serviceStart, serviceStatus, serviceLogs)
	addTool("health", "健康检查", healthHTTP)
	addTool("custom", "自定义命令", customLocal, customRemote)
}

// Run 执行操作。
func (a *Action) Run(x *Env) Result { return a.run(x) }

// SudoCommands 返回步骤需要 sudo 授权的命令（用于预检 sudoers 与生成建议配置）。
// has 用于判断目标机是否有某个命令（决定覆盖使用 rsync 还是 cp）。
func SudoCommands(a *Action, v *Values, has func(string) bool) []Pair {
	sudo := "sudo -n "
	switch a.ID {
	case "remote.backup":
		if v.Bool("sudo") {
			return []Pair{Sh(sudo+"cp -a %s %s", v.Pair("appDir"), v.Pair("backupDir"))}
		}
	case "service.stop":
		return []Pair{Sh(sudo+"systemctl stop %s", v.Pair("service"))}
	case "service.start":
		return []Pair{Sh(sudo+"systemctl start %s", v.Pair("service"))}
	case "remote.deploy":
		if !v.Bool("sudo") {
			return nil
		}
		mode := v.Get("mode")
		if mode == "rsync" || ((mode == "" || mode == "auto") && has("rsync")) {
			return []Pair{Sh(sudo+"rsync -a --checksum --itemize-changes %s/ %s/", v.Pair("stage"), v.Pair("appDir"))}
		}
		return []Pair{Sh(sudo+"cp -av %s/. %s", v.Pair("stage"), v.Pair("appDir"))}
	}
	return nil
}
