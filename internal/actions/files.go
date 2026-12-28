package actions

import (
	"path"
	"strconv"
	"strings"

	"xxdeploy/internal/model"
	"xxdeploy/internal/render"
)

var (
	stageParam = Param{Key: "stage", Label: "暂存目录", Type: TPath, Default: "{{RemoteStageDir}}", Required: true, Remote: true,
		Accept: OutRemoteDir, Help: "服务器上的暂存目录，选择「解压到暂存目录」产生的 RemoteStageDir"}
	// extractStageParam 解压的目标：服务器上的固定目录（sudoers 中授权的覆盖命令需要固定路径）。
	extractStageParam = Param{Key: "stage", Label: "暂存目录", Type: TPath, Default: "{{RemoteTmpDir}}/stage", Required: true, Remote: true,
		Help: "服务器上的临时目录，每次解压前会清空；保持固定路径，便于为覆盖命令配置 sudo 授权"}
	appDirParam = Param{Key: "appDir", Label: "应用目录", Type: TPath, Required: true, Remote: true, Inherit: true, Placeholder: "如 /var/www/myapp",
		Help: "服务器上应用所在的目录。新建步骤时沿用前面步骤中的应用目录"}
	sudoParam = Param{Key: "sudo", Label: "使用 sudo", Type: TBool, Default: "true", Help: "应用目录属于 root 或其他用户时需要；登录用户为 root 时自动忽略"}
	keepParam = Param{Key: "keep", Label: "保留文件", Type: TTextarea, Placeholder: "每行一个，如 appsettings.Production.json、logs/、wwwroot/uploads",
		Help: "目标机上这些文件或目录不会被覆盖：解压后先从暂存目录中移除。应用目录内的相对路径，支持 * 和 ?；不含 / 时按文件名匹配"}
)

// isWithinRemote 判断 p 是否等于 dir 或位于 dir 之下（远程 POSIX 路径）。
func isWithinRemote(p, dir string) bool {
	p, dir = path.Clean(p), path.Clean(dir)
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// AppDirs 流程中启用的步骤使用的应用目录（预览覆盖、备份、覆盖等步骤的「应用目录」，已解析，按步骤顺序去重）。
// 解压前会清空暂存目录，暂存目录不能与其中任何一个重叠。
func AppDirs(res *render.Resolver) []string {
	return paramValues(res, "appDir")
}

// paramValues 流程中启用的步骤里某个参数的值（已解析，按步骤顺序去重；无法解析或为空的跳过）。
func paramValues(res *render.Resolver, key string) []string {
	var out []string
	seen := map[string]bool{}
	p := res.Pipeline()
	for i := range p.Steps {
		s := &p.Steps[i]
		a := Get(s.Action)
		if !s.Enabled || a == nil || a.Param(key) == nil {
			continue
		}
		tpl, ok := s.Params[key]
		if !ok {
			tpl = a.Param(key).Default
		}
		real, _, err := res.Expand(tpl, render.ModeRaw)
		if real = strings.TrimSpace(real); err == nil && real != "" && !seen[real] {
			seen[real] = true
			out = append(out, real)
		}
	}
	return out
}

// overlapsAppDir 暂存目录与哪个应用目录重叠（相同或互相包含），没有时返回空。
func overlapsAppDir(stage string, res *render.Resolver) string {
	for _, app := range AppDirs(res) {
		if isWithinRemote(app, stage) || isWithinRemote(stage, app) {
			return app
		}
	}
	return ""
}

// checkKeep 保留文件规则必须是应用目录内的相对路径。
func checkKeep(c *Check) {
	for _, k := range c.V.Lines("keep") {
		if strings.HasPrefix(k, "/") || strings.Contains(k, "..") {
			c.Error("params.keep", "的保留文件规则 %q 应为应用目录内的相对路径", k)
		}
	}
}

func countRemoteFiles(x *Env, dir Pair) (int, bool) {
	r := x.Remote(Sh("[ -d %s ] && find %s -type f | wc -l", dir, dir), RunOpts{Silent: true, Capture: true})
	if !r.OK() {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(r.Text()))
	return n, err == nil
}

// ---------- 解压到暂存目录 ----------

var remoteExtract = &Action{
	ID: "remote.extract", Name: "解压到暂存目录", Title: "解压到暂存目录", Kind: model.KindRemote,
	Summary: "在服务器上清空暂存目录并解压安装包，列出解压出的文件",
	Behavior: []string{
		"执行前：检查服务器上的包文件；清空暂存目录（不会触碰应用目录）",
		"执行：tar -xzf 解压到暂存目录",
		"执行后：按本步骤的「保留文件」规则，从暂存目录移除这些文件，保证目标机上的同名文件不被覆盖",
		"执行后：列出暂存目录中的每个文件与大小",
		"产生变量 RemoteStageDir（暂存目录），「预览覆盖」「覆盖到应用目录」可以直接选择",
		"判断：包文件不存在、解压失败或解压后为空时失败",
	},
	Params: []Param{
		{Key: "package", Label: "远程包文件", Type: TPath, Default: "{{RemotePackage}}", Required: true, Remote: true, Accept: OutRemoteFile,
			Help: "选择「上传文件」产生的 RemotePackage"},
		extractStageParam,
		keepParam,
	},
	Output:  &Output{Name: "RemoteStageDir", Label: "服务器上的暂存目录", Kind: OutRemoteDir, Remote: true, Param: "stage"},
	Timeout: 300,
	check: func(c *Check) {
		checkKeep(c)
		stage := c.V.Get("stage")
		if stage == "" {
			return
		}
		if why := unsafeRemoteDir(stage); why != "" {
			c.Error("params.stage", "的暂存目录 %s %s（解压前会被清空）", stage, why)
		}
		if app := overlapsAppDir(stage, c.Res); app != "" {
			c.Error("params.stage", "的暂存目录不能是应用目录，也不能与应用目录 %s 互相包含（解压前会被清空）", app)
		}
	},
	plan: func(p *Plan) {
		stage := p.V.Pair("stage")
		p.Remote(Sh("rm -rf %s && mkdir -p %s", stage, stage), "清空暂存目录")
		p.Remote(Sh("tar -xzf %s -C %s", p.V.Pair("package"), stage), "")
		if keep := p.V.Lines("keep"); len(keep) > 0 {
			p.Remote(pruneCmd(stage, keep), "移除保留文件")
		}
		p.Remote(Sh("cd %s && find . -type f -exec wc -c {} +", stage), "列出文件")
	},
	run: runExtract,
}

// pruneCmd 从暂存目录中删除命中“保留文件”规则的条目。
func pruneCmd(stage Pair, keep []string) Pair {
	var conds []string
	for _, k := range keep {
		k = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(k), "./"), "/")
		if k == "" {
			continue
		}
		if strings.Contains(k, "/") {
			conds = append(conds, "-path "+render.Quote("./"+k))
		} else {
			conds = append(conds, "-name "+render.Quote(k))
		}
	}
	expr := strings.Join(conds, " -o ")
	return Pair{
		"cd " + render.Quote(stage.Real) + " && find . -mindepth 1 \\( " + expr + " \\) -prune -print -exec rm -rf {} +",
		"cd " + render.Quote(stage.Masked) + " && find . -mindepth 1 \\( " + expr + " \\) -prune -print -exec rm -rf {} +",
	}
}

func runExtract(x *Env) Result {
	pkg, stage := x.V.Pair("package"), x.V.Pair("stage")
	if why := unsafeRemoteDir(stage.Real); why != "" {
		return Failed("暂存目录 %s %s，不能清空", stage.Masked, why)
	}
	if app := overlapsAppDir(stage.Real, x.Res); app != "" {
		return Failed("暂存目录 %s 与应用目录 %s 重叠，不能清空", stage.Masked, app)
	}
	x.Info("准备把 %s 解压到暂存目录 %s", pkg.Masked, stage.Masked)
	size := x.Remote(Sh("wc -c < %s", pkg), RunOpts{Silent: true, Capture: true})
	if !size.OK() {
		if size.Err != nil {
			return Failed("%v", size.Err)
		}
		return Failed("服务器上没有包文件 %s：请先执行上传步骤", pkg.Masked)
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(size.Text()), 10, 64); err == nil {
		x.Info("包文件大小 %s", HumanSize(n))
	}
	if r := x.Remote(Sh("rm -rf %s && mkdir -p %s", stage, stage), RunOpts{Capture: true, Note: "清空暂存目录"}); !r.OK() {
		return procFailure("清空暂存目录失败", r)
	}
	x.Info("开始解压……")
	if r := x.Remote(Sh("tar -xzf %s -C %s", pkg, stage), RunOpts{Capture: true}); !r.OK() {
		if strings.Contains(strings.Join(r.ErrOut, "\n"), "not in gzip format") {
			return Failed("解压失败：包文件不是有效的 tar.gz（可能上传不完整）").WithCode(r.Code)
		}
		return procFailure("解压失败", r)
	}
	if keep := x.V.Lines("keep"); len(keep) > 0 {
		r := x.Remote(pruneCmd(stage, keep), RunOpts{Capture: true, Quiet: true, Note: "移除保留文件"})
		if !r.OK() {
			return procFailure("移除保留文件失败", r)
		}
		var removed []string
		for _, l := range r.Out {
			if l = strings.TrimPrefix(strings.TrimSpace(l), "./"); l != "" {
				removed = append(removed, l)
			}
		}
		if len(removed) > 0 {
			x.Info("包中含有 %d 个「保留文件」，已从暂存目录移除，目标机上的同名文件不会被覆盖：%s", len(removed), listPreview(removed, 10))
		} else {
			x.Info("包中没有「保留文件」（%s）", strings.Join(keep, "、"))
		}
	}
	list := x.Remote(Sh("cd %s && find . -type f -exec wc -c {} +", stage), RunOpts{Capture: true, Quiet: true, Note: "列出文件"})
	if !list.OK() {
		return procFailure("列出暂存目录文件失败", list)
	}
	files, total := parseSizes(list.Out)
	if len(files) == 0 {
		return Failed("解压后暂存目录为空：包文件里没有任何文件").WithCode(0)
	}
	x.Info("暂存目录中的文件（%d 个，合计 %s）：", len(files), HumanSize(total))
	for _, f := range files {
		x.Out("  %s  （%s）", f.Path, HumanSize(f.Size))
	}
	return Done("解压完成：暂存目录共 %d 个文件，合计 %s", len(files), HumanSize(total)).WithCode(0)
}

// ---------- 预览覆盖 ----------

var remotePreview = &Action{
	ID: "remote.preview", Name: "预览覆盖", Title: "预览覆盖", Kind: model.KindRemote,
	Summary: "比较暂存目录与应用目录，列出覆盖后会新增、更新的文件（只读，不修改任何文件）",
	Behavior: []string{
		"执行：rsync --dry-run --itemize-changes --checksum 按内容比较；目标机没有 rsync 时逐个比较文件",
		"执行后：汇总新增、内容变化、内容相同的文件数，并列出变化的文件",
		"判断：暂存目录不存在或为空时失败；比较结果本身不影响成功",
	},
	Params:  []Param{stageParam, appDirParam},
	Timeout: 300,
	plan: func(p *Plan) {
		p.Remote(Sh("rsync -a --checksum --dry-run --itemize-changes %s/ %s/", p.V.Pair("stage"), p.V.Pair("appDir")), "没有 rsync 时逐个比较文件")
	},
	run: runPreview,
}

func runPreview(x *Env) Result {
	stage, app := x.V.Pair("stage"), x.V.Pair("appDir")
	x.Info("预览覆盖：比较暂存目录 %s 与应用目录 %s（只读，不会修改任何文件）", stage.Masked, app.Masked)
	if _, err := x.Conn(); err != nil {
		return Failed("%v", err)
	}
	n, ok := countRemoteFiles(x, stage)
	if !ok || n == 0 {
		return Failed("暂存目录 %s 不存在或为空：请先执行「解压到暂存目录」", stage.Masked)
	}
	if !x.Remote(Sh("[ -d %s ]", app), RunOpts{Silent: true}).OK() {
		x.Info("应用目录 %s 还不存在，本次为首次部署：%d 个文件都将新增", app.Masked, n)
	}
	var newFiles, changed []string
	if x.Has("rsync") {
		r := x.Remote(Sh("rsync -a --checksum --dry-run --itemize-changes %s/ %s/", stage, app), RunOpts{Capture: true})
		if r.Err != nil || (r.Code != 0 && r.Code != 23) {
			return procFailure("预览失败", r)
		}
		if r.Code == 23 {
			x.Warn("部分文件没有读取权限，预览结果可能不完整：%s", lastLine(r.ErrOut))
		}
		ch := parseItemize(r.Out)
		newFiles, changed = ch.New, ch.Changed
	} else {
		x.Info("目标机没有 rsync，改为逐个比较文件内容")
		same := `cmp -s "$f" "$t"`
		if !x.Has("cmp") {
			same = `[ "$(cksum < "$f")" = "$(cksum < "$t")" ]`
		}
		script := Sh(`cd %s && find . -type f | while IFS= read -r f; do t=%s/"${f#./}"; `+
			`if [ ! -e "$t" ]; then echo "NEW ${f#./}"; elif `+same+`; then echo "SAME ${f#./}"; else echo "UPD ${f#./}"; fi; done`, stage, app)
		r := x.Remote(script, RunOpts{Capture: true, Quiet: true, Note: "逐个比较文件"})
		if !r.OK() {
			return procFailure("预览失败", r)
		}
		for _, l := range r.Out {
			switch {
			case strings.HasPrefix(l, "NEW "):
				newFiles = append(newFiles, l[4:])
				x.Out("  新增  %s", l[4:])
			case strings.HasPrefix(l, "UPD "):
				changed = append(changed, l[4:])
				x.Out("  更新  %s", l[4:])
			}
		}
	}
	same := n - len(newFiles) - len(changed)
	if same < 0 {
		same = 0
	}
	if len(newFiles)+len(changed) == 0 {
		return Done("预览完成：%d 个文件与应用目录中的完全相同，覆盖不会改变任何文件", n).WithCode(0)
	}
	if len(newFiles) > 0 {
		x.Info("将新增 %d 个文件：%s", len(newFiles), listPreview(newFiles, 10))
	}
	if len(changed) > 0 {
		x.Info("将更新 %d 个文件：%s", len(changed), listPreview(changed, 10))
	}
	return Done("预览完成：新增 %d 个、更新 %d 个、内容不变 %d 个文件", len(newFiles), len(changed), same).WithCode(0)
}

// ---------- 备份 ----------

var remoteBackup = &Action{
	ID: "remote.backup", Name: "备份应用目录", Title: "备份当前版本", Kind: model.KindRemote,
	Summary: "覆盖前把应用目录完整复制一份，出问题时可以人工回滚",
	Behavior: []string{
		"执行前：统计应用目录的文件数与大小；应用目录不存在（首次部署）时跳过备份",
		"执行：cp -a 完整复制（保留权限与时间）",
		"执行后：核对备份的文件数，并给出回滚命令",
		"判断：备份目录已存在或复制失败时失败",
	},
	Params: []Param{
		appDirParam,
		{Key: "backupDir", Label: "备份目录", Type: TPath, Default: "/var/backups/{{AppName}}-{{ExecutionTime}}", Required: true, Remote: true, Help: "建议包含 {{ExecutionTime}}，每次执行生成新的备份目录"},
		sudoParam,
	},
	Timeout: 600,
	check: func(c *Check) {
		if c.V.Get("backupDir") != "" && c.V.Get("appDir") != "" && isWithinRemote(c.V.Get("backupDir"), c.V.Get("appDir")) {
			c.Error("params.backupDir", "的备份目录不能位于应用目录里面")
		}
		// 备份目录应随每次执行变化（引用 {{ExecutionTime}} 或 {{ExecutionId}}，可经由其他变量间接引用）。
		if dir := c.V.Get("backupDir"); dir != "" {
			id, _, _ := c.Res.Lookup("ExecutionId")
			if !strings.Contains(dir, c.Res.ExecTime().Format("20060102-150405")) && (id == "" || !strings.Contains(dir, id)) {
				c.Warn("params.backupDir", "的备份目录没有包含 {{ExecutionTime}}，第二次发布时会因目录已存在而失败")
			}
		}
	},
	plan: func(p *Plan) {
		sudo := ""
		if p.V.Bool("sudo") {
			sudo = p.Sudo()
		}
		p.Remote(Sh(sudo+"cp -a %s %s", p.V.Pair("appDir"), p.V.Pair("backupDir")), "应用目录不存在时跳过")
	},
	run: runBackup,
}

func runBackup(x *Env) Result {
	app, bak := x.V.Pair("appDir"), x.V.Pair("backupDir")
	x.Info("准备备份应用目录：%s → %s", app.Masked, bak.Masked)
	probe := x.Remote(Sh(`if [ -d %s ]; then find %s -type f 2>/dev/null | wc -l; du -sk %s 2>/dev/null | cut -f1; else echo none; fi`, app, app, app),
		RunOpts{Silent: true, Capture: true})
	if probe.Err != nil {
		return Failed("%v", probe.Err)
	}
	if len(probe.Out) == 0 || strings.TrimSpace(probe.Out[0]) == "none" {
		return Done("应用目录 %s 不存在，首次部署无需备份", app.Masked).WithCode(0)
	}
	n, _ := strconv.Atoi(strings.TrimSpace(probe.Out[0]))
	if n == 0 {
		return Done("应用目录 %s 为空，无需备份", app.Masked).WithCode(0)
	}
	var kb int64
	if len(probe.Out) > 1 {
		kb, _ = strconv.ParseInt(strings.TrimSpace(probe.Out[1]), 10, 64)
	}
	x.Info("应用目录共 %d 个文件，约 %s", n, HumanSize(kb*1024))
	if x.Remote(Sh("[ -e %s ]", bak), RunOpts{Silent: true}).OK() {
		return Failed("备份目录 %s 已存在：请在备份目录中包含 {{ExecutionTime}}，保证每次都是新目录", bak.Masked)
	}
	sudo := ""
	if x.V.Bool("sudo") {
		sudo = x.Sudo()
	}
	x.Info("开始备份……")
	if r := x.Remote(Sh(sudo+"cp -a %s %s", app, bak), RunOpts{Capture: true}); !r.OK() {
		if strings.Contains(strings.Join(r.ErrOut, "\n"), "No such file or directory") {
			return Failed("备份失败：备份目录的上级目录不存在（%s）", path.Dir(bak.Masked)).WithCode(r.Code)
		}
		return procFailure("备份失败", r)
	}
	if m, ok := countRemoteFiles(x, bak); ok && m != n {
		x.Warn("备份目录中有 %d 个文件，应用目录中有 %d 个（可能有文件没有读取权限）", m, n)
	}
	x.Info("如需回滚：停止服务后执行 %scp -a %s/. %s/，再启动服务", sudo, bak.Masked, app.Masked)
	return Done("备份完成：%s（%d 个文件，约 %s）", bak.Masked, n, HumanSize(kb*1024)).WithCode(0)
}

// ---------- 覆盖 ----------

var remoteDeploy = &Action{
	ID: "remote.deploy", Name: "覆盖到应用目录", Title: "覆盖并列出变化", Kind: model.KindRemote,
	Summary: "把暂存目录中的文件覆盖到应用目录，逐个列出实际被覆盖的文件",
	Behavior: []string{
		"执行前：确认「检查的服务」已经停止（运行中的 .NET 程序会占用旧文件），确认暂存目录不为空",
		"执行：rsync -a --checksum --itemize-changes 按内容覆盖；没有 rsync 时使用 cp -av",
		"执行后：汇总新增、更新的文件数；不会删除应用目录中多出的文件（如日志、上传文件）",
		"判断：服务仍在运行、暂存目录为空或复制失败时失败",
	},
	Params: []Param{
		stageParam, appDirParam,
		{Key: "mode", Label: "覆盖方式", Type: TSelect, Default: "auto", Options: []Option{
			{"auto", "自动（优先 rsync，没有时使用 cp）"}, {"rsync", "rsync（逐文件列出变化）"}, {"cp", "cp -av"},
		}},
		sudoParam,
		{Key: "requireStopped", Label: "覆盖前检查服务已停止", Type: TBool, Default: "true", Help: "检查下面的服务；服务仍在运行时拒绝覆盖"},
		{Key: "service", Label: "检查的服务", Type: TText, Inherit: true, Placeholder: "如 myapp.service",
			Help: "systemd 服务单元名，一般与「停止服务」步骤相同；留空时不检查。新建步骤时沿用前面步骤中的服务名"},
	},
	Timeout: 600,
	Confirm: true,
	check: func(c *Check) {
		if app := c.V.Get("appDir"); app != "" {
			if why := unsafeRemoteDir(app); why != "" {
				c.Error("params.appDir", "的应用目录 %s %s", app, why)
			}
		}
		if st, app := c.V.Get("stage"), c.V.Get("appDir"); st != "" && app != "" && path.Clean(st) == path.Clean(app) {
			c.Error("params.stage", "的暂存目录与应用目录相同")
		}
		if c.V.Bool("requireStopped") {
			if c.V.Get("service") == "" {
				c.Warn("params.service", "没有填写检查的服务，覆盖前不会确认服务已停止")
			}
			checkServiceName(c)
		}
	},
	plan: func(p *Plan) {
		sudo := ""
		if p.V.Bool("sudo") {
			sudo = p.Sudo()
		}
		stage, app := p.V.Pair("stage"), p.V.Pair("appDir")
		switch p.V.Get("mode") {
		case "cp":
			p.Remote(Sh(sudo+"cp -av %s/. %s", stage, app), "")
		case "rsync":
			p.Remote(Sh(sudo+"rsync -a --checksum --itemize-changes %s/ %s/", stage, app), "")
		default:
			p.Remote(Sh(sudo+"rsync -a --checksum --itemize-changes %s/ %s/", stage, app), "目标机没有 rsync 时："+Sh(sudo+"cp -av %s/. %s", stage, app).Masked)
		}
	},
	run: runDeploy,
}

func runDeploy(x *Env) Result {
	stage, app := x.V.Pair("stage"), x.V.Pair("appDir")
	if why := unsafeRemoteDir(app.Real); why != "" {
		return Failed("应用目录 %s %s", app.Masked, why)
	}
	x.Info("准备覆盖：%s → %s", stage.Masked, app.Masked)
	if _, err := x.Conn(); err != nil {
		return Failed("%v", err)
	}
	n, ok := countRemoteFiles(x, stage)
	if !ok || n == 0 {
		return Failed("暂存目录 %s 不存在或为空：请先执行「解压到暂存目录」", stage.Masked)
	}
	x.Info("暂存目录中有 %d 个文件", n)
	if x.V.Bool("requireStopped") {
		if svc := x.V.Get("service"); svc != "" && x.Has("systemctl") {
			st, r := showUnit(x, P(svc))
			if r.Err != nil {
				return Failed("%v", r.Err)
			}
			if st["LoadState"] != "not-found" {
				if !st.stopped() {
					return Failed("服务 %s 仍在运行（%s）：覆盖前请先停止服务，运行中的 .NET 程序会占用旧文件", svc, st.describe())
				}
				x.Info("已确认服务 %s 处于停止状态（%s）", svc, st["ActiveState"])
			}
		}
	}
	method := x.V.Get("mode")
	if method == "" || method == "auto" {
		method = "cp"
		if x.Has("rsync") {
			method = "rsync"
		}
	}
	if method == "rsync" && !x.Has("rsync") {
		return Failed("目标机没有安装 rsync：请把覆盖方式改为「自动」或「cp」")
	}
	sudo := ""
	if x.V.Bool("sudo") {
		sudo = x.Sudo()
	}
	if method == "rsync" {
		x.Info("使用 rsync 按内容覆盖，逐个列出变化（不会删除应用目录中多出的文件）")
		r := x.Remote(Sh(sudo+"rsync -a --checksum --itemize-changes %s/ %s/", stage, app), RunOpts{Capture: true})
		if !r.OK() {
			return procFailure("覆盖失败", r)
		}
		ch := parseItemize(r.Out)
		same := n - ch.touched()
		if same < 0 {
			same = 0
		}
		if ch.touched() == 0 {
			return Done("覆盖完成：%d 个文件内容都与应用目录相同，没有文件被修改", n).WithCode(0)
		}
		if len(ch.New) > 0 {
			x.Info("新增 %d 个文件：%s", len(ch.New), listPreview(ch.New, 10))
		}
		if len(ch.Changed) > 0 {
			x.Info("更新 %d 个文件：%s", len(ch.Changed), listPreview(ch.Changed, 10))
		}
		return Done("覆盖完成：新增 %d 个、更新 %d 个文件，%d 个内容不变", len(ch.New), len(ch.Changed), same).WithCode(0)
	}
	x.Info("使用 cp 覆盖（目标机没有 rsync，无法区分新增与更新；不会删除应用目录中多出的文件）")
	r := x.Remote(Sh(sudo+"cp -av %s/. %s", stage, app), RunOpts{Capture: true})
	if !r.OK() {
		return procFailure("覆盖失败", r)
	}
	copied := 0
	for _, l := range r.Out {
		if strings.Contains(l, "->") {
			copied++
		}
	}
	return Done("覆盖完成：复制了 %s（含目录）", plural(copied, "项")).WithCode(0)
}

// showUnit 读取 systemd 单元状态。
func showUnit(x *Env, svc Pair) (unitState, Proc) {
	r := x.Remote(Sh("TZ=UTC systemctl show -p LoadState,ActiveState,SubState,MainPID,Result,NRestarts,ActiveEnterTimestamp,MemoryCurrent,ConditionResult %s", svc),
		RunOpts{Silent: true, Capture: true})
	return parseShow(r.Out), r
}
