package actions

import (
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"xxdeploy/internal/model"
)

func xmlUnmarshal(lines []string, v any) error {
	return xml.Unmarshal([]byte(strings.Join(lines, "\n")), v)
}

var sourceOutput = &Output{Name: "WorkProject", Label: "拉取的源码目录", Kind: OutSource, Path: "workproject"}

// ---------- SVN 拉取代码 ----------

var svnPull = &Action{
	ID: "svn.checkout", Name: "拉取代码", Title: "拉取代码", Kind: model.KindLocal,
	Summary: "从 SVN 仓库拉取代码到本次执行的工作目录（目录由 xxdeploy 自动管理，每次执行独立）",
	Behavior: []string{
		"执行前：显示仓库地址；本机缓存不存在时完整检出（只有第一次较慢），之后只更新变化的文件",
		"执行：svn checkout / svn update --non-interactive（密码经标准输入传递，不出现在命令行）",
		"执行后：统计更新、新增、删除的文件，列出本次包含的提交；把代码复制到本次执行的工作目录，并列出其中的 .NET 项目",
		"产生变量 WorkProject（源码目录），「dotnet 发布」等后续步骤可以直接选择；版本号记为本次执行的版本标识",
		"判断：退出码不为 0、仓库地址或密码错误时失败",
	},
	Params: []Param{
		{Key: "repo", Label: "代码仓库", Type: TRepo, RepoType: model.RepoSVN, Required: true, Help: "在左侧「代码仓库」中添加 SVN 仓库后选择"},
		{Key: "revision", Label: "版本", Type: TText, Placeholder: "留空为最新版本（HEAD）", Help: "如 1234，用于发布历史版本"},
	},
	Output:  sourceOutput,
	Timeout: 1800,
	check: func(c *Check) {
		if r := c.V.Get("revision"); r != "" && !strings.EqualFold(r, "HEAD") {
			if _, err := strconv.Atoi(r); err != nil {
				c.Error("params.revision", "的版本号应为数字或 HEAD")
			}
		}
		if c.LookPath && !hasCommand("svn") {
			c.Error("", "：本机找不到 svn 命令，请安装 SVN 命令行客户端（Windows 可安装 TortoiseSVN 并勾选 command line client tools）")
		}
	},
	plan: func(p *Plan) {
		repo := p.Res.Repo(p.V.Get("repo"))
		url := "（未选择仓库）"
		if repo != nil {
			url = repo.URL
		}
		rev := ""
		if r := p.V.Get("revision"); r != "" {
			rev = " -r " + r
		}
		p.Builtin(fmt.Sprintf("svn checkout / update%s %s → 本机缓存，再复制到 %s", rev, url, p.V.Out().Masked))
	},
	run: runSVNPull,
}

func hasCommand(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func runSVNPull(x *Env) Result {
	rt := x.Repo
	if rt == nil || rt.Repo == nil {
		return Failed("没有找到步骤选择的代码仓库")
	}
	repo := rt.Repo
	dest := x.V.Out()
	cache := CacheDir(x.workRoot(), repo.ID)
	x.Info("准备拉取代码：仓库「%s」%s", repo.Name, repo.URL)
	if err := prepareDest(x, dest); err != nil {
		return Failed("%v", err)
	}
	unlock, ok := lockRepo(x, repo.ID)
	if !ok {
		return Failed("已停止")
	}
	defer unlock()
	if _, _, viaArgs := SVNArgs(rt); viaArgs {
		x.Warn("本机 svn 版本低于 1.10，密码只能通过命令行参数传递（同一台电脑上的其他程序可能看到），建议升级 svn")
	}
	svnRun := func(o RunOpts, args ...Pair) Proc {
		argv, base, _ := SVNArgs(rt, args...)
		base.Capture, base.Quiet, base.Silent, base.Note, base.Dir, base.Tap = o.Capture, o.Quiet, o.Silent, o.Note, o.Dir, o.Tap
		return x.Local(argv, base)
	}
	info := func(item string) string {
		r := x.Local([]Pair{P("svn"), P("info"), P("--show-item"), P(item), P(cache)}, RunOpts{Silent: true, Capture: true, Env: svnEnv})
		if r.OK() {
			return r.Text()
		}
		return ""
	}
	rev := x.V.Get("revision")
	revArgs := []Pair{}
	if rev != "" {
		revArgs = []Pair{P("-r"), P(rev)}
	}
	oldRev := ""
	if isDir(filepath.Join(cache, ".svn")) {
		if u := info("url"); u != "" && strings.TrimRight(u, "/") != strings.TrimRight(repo.URL, "/") {
			x.Info("仓库地址已改为 %s，重新检出（原缓存为 %s）", repo.URL, u)
			if err := os.RemoveAll(cache); err != nil {
				return Failed("删除旧缓存失败：%v", err)
			}
		} else {
			oldRev = info("revision")
		}
	}
	var r svnResult
	if oldRev == "" {
		_ = os.RemoveAll(cache)
		if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
			return Failed("创建缓存目录失败：%v", err)
		}
		x.Info("首次拉取：完整检出到本机缓存 %s（之后只更新变化的文件）", cache)
		// 文件清单可能很长，不逐行显示；每 2 秒显示一次已检出的数量
		count, t := 0, &throttle{every: 2 * time.Second, last: time.Now()}
		tap := func(stream, line string) {
			if stream == model.LogOut && strings.HasPrefix(line, "A ") {
				count++
				if t.ready() {
					x.Info("  已检出 %d 个文件和目录……", count)
				}
			}
		}
		res := svnRun(RunOpts{Capture: true, Quiet: true, Tap: tap}, append([]Pair{P("checkout"), P(repo.URL), P(cache)}, revArgs...)...)
		if !res.OK() {
			for _, l := range res.ErrOut {
				x.Log.Emit(model.LogErr, l)
			}
			_ = os.RemoveAll(cache)
			return svnFailure("SVN 检出失败", res)
		}
		r = parseSVN(res.Out)
		x.Info("已检出 %d 个文件和目录（文件清单较长，已省略）", len(r.Added))
	} else {
		x.Info("本机缓存：%s（当前版本 r%s）", cache, oldRev)
		x.Info("开始更新……")
		// 在缓存目录中执行，输出的文件路径是相对仓库的路径
		args := append([]Pair{P("update"), P(".")}, revArgs...)
		res := svnRun(RunOpts{Capture: true, Dir: cache}, args...)
		if !res.OK() && res.Err == nil && svnNeedsCleanup(res) {
			x.Warn("本机缓存处于锁定状态（上次拉取被中断），执行 svn cleanup 后重试")
			if c := svnRun(RunOpts{Capture: true, Dir: cache}, P("cleanup"), P(".")); !c.OK() {
				return svnFailure("SVN 清理缓存失败", c)
			}
			res = svnRun(RunOpts{Capture: true, Dir: cache}, args...)
		}
		if !res.OK() {
			return svnFailure("SVN 更新失败", res)
		}
		r = parseSVN(res.Out)
		if len(r.Conflicts) > 0 {
			_ = os.RemoveAll(cache)
			return Failed("本机缓存出现 %d 个冲突文件（%s），已删除缓存，请重试（重试时会重新检出）",
				len(r.Conflicts), listPreview(basenames(r.Conflicts), 5)).WithCode(0)
		}
	}
	if r.Revision == "" {
		r.Revision = info("revision")
	}
	if r.Revision != "" {
		x.SetVersion("r" + r.Revision)
	}
	if oldRev != "" && r.Revision != "" && oldRev != r.Revision {
		svnLogWith(x, P(cache), oldRev, r.Revision, func(args ...Pair) ([]Pair, RunOpts) {
			argv, o, _ := SVNArgs(rt, args...)
			return argv, o
		})
	}
	n, fail, ok := copyToDest(x, cache, dest)
	if !ok {
		return fail
	}
	reportProjects(x, dest.Real)
	change := ""
	switch {
	case oldRev == "":
		change = "首次检出"
	case oldRev == r.Revision:
		change = "上次拉取后没有新的提交"
	default:
		change = fmt.Sprintf("r%s → r%s，更新 %d 个、新增 %d 个、删除 %d 个文件", oldRev, r.Revision, len(r.Updated), len(r.Added), len(r.Deleted))
	}
	return Done("拉取完成：版本 r%s（%s），%d 个文件已复制到本次执行的工作目录", r.Revision, change, n).WithCode(0)
}

func svnNeedsCleanup(p Proc) bool {
	text := strings.Join(append(append([]string{}, p.ErrOut...), p.Out...), "\n")
	return strings.Contains(text, "E155004") || strings.Contains(text, "E155037") || strings.Contains(text, "run 'svn cleanup'") || strings.Contains(text, "locked")
}

// ---------- Git 拉取代码 ----------

var gitPull = &Action{
	ID: "git.checkout", Name: "拉取代码", Title: "拉取代码", Kind: model.KindLocal,
	Summary: "从 Git 仓库拉取指定分支、标签或提交到本次执行的工作目录（目录由 xxdeploy 自动管理，每次执行独立）",
	Behavior: []string{
		"执行前：显示仓库地址；本机缓存不存在时克隆（只有第一次较慢），之后只获取新的提交",
		"执行：git fetch，切换到指定的分支 / 标签 / 提交（缓存中的改动会被丢弃）；按需更新子模块",
		"执行后：列出本次包含的提交；把代码复制到本次执行的工作目录（不含 .git），并列出其中的 .NET 项目",
		"产生变量 WorkProject（源码目录），「dotnet 发布」等后续步骤可以直接选择；「分支@提交」记为本次执行的版本标识",
		"判断：仓库无法访问、找不到分支或提交时失败",
	},
	Params: []Param{
		{Key: "repo", Label: "代码仓库", Type: TRepo, RepoType: model.RepoGit, Required: true, Help: "在左侧「代码仓库」中添加 Git 仓库后选择"},
		{Key: "ref", Label: "分支 / 标签 / 提交", Type: TText, Placeholder: "留空使用仓库配置的默认分支", Help: "如 main、release/1.2、v1.2.0 或提交哈希"},
		{Key: "submodules", Label: "更新子模块", Type: TBool, Default: "true", Advanced: true, Help: "仓库包含 .gitmodules 时执行 git submodule update --init --recursive"},
	},
	Output:  sourceOutput,
	Timeout: 1800,
	check: func(c *Check) {
		if ref := c.V.Get("ref"); ref != "" && (strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, " \t\n~^:?*[\\")) {
			c.Error("params.ref", "的分支 / 标签名 %q 不合法", ref)
		}
		if c.LookPath && !hasCommand("git") {
			c.Error("", "：本机找不到 git 命令，请安装 Git")
		}
	},
	plan: func(p *Plan) {
		repo := p.Res.Repo(p.V.Get("repo"))
		url, ref := "（未选择仓库）", p.V.Get("ref")
		if repo != nil {
			url = repo.URL
			if ref == "" {
				ref = repo.Branch
			}
		}
		if ref == "" {
			ref = "默认分支"
		}
		p.Builtin(fmt.Sprintf("git fetch %s → 本机缓存，切换到 %s，再复制到 %s", url, ref, p.V.Out().Masked))
	},
	run: runGitPull,
}

var hashRe = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)

func runGitPull(x *Env) Result {
	rt := x.Repo
	if rt == nil || rt.Repo == nil {
		return Failed("没有找到步骤选择的代码仓库")
	}
	repo := rt.Repo
	dest := x.V.Out()
	cache := CacheDir(x.workRoot(), repo.ID)
	x.Info("准备拉取代码：仓库「%s」%s", repo.Name, repo.URL)
	if err := prepareDest(x, dest); err != nil {
		return Failed("%v", err)
	}
	unlock, ok := lockRepo(x, repo.ID)
	if !ok {
		return Failed("已停止")
	}
	defer unlock()
	var setupErr error
	git := func(o RunOpts, args ...Pair) Proc {
		argv, base, err := GitArgs(rt, args...)
		if err != nil {
			setupErr = err
			return Proc{Code: -1, Err: err}
		}
		base.Capture, base.Quiet, base.Silent, base.Note, base.Dir, base.Tap = o.Capture, o.Quiet, o.Silent, o.Note, o.Dir, o.Tap
		res := x.Local(argv, base)
		if !res.OK() && res.Err == nil && o.Quiet && o.Tap == nil {
			// 静默执行的命令失败时补充显示错误输出
			for _, l := range res.ErrOut {
				x.Log.Emit(model.LogErr, l)
			}
		}
		return res
	}
	// 克隆、获取、子模块可能很慢：显示整理后的进度
	progress := RunOpts{Capture: true, Quiet: true, Tap: gitTap(x)}
	in := func(args ...Pair) Proc { // 在缓存中执行、不显示命令的查询
		return git(RunOpts{Silent: true, Capture: true}, append([]Pair{P("-C"), P(cache)}, args...)...)
	}
	valid := false
	if isDir(filepath.Join(cache, ".git")) {
		if u := in(P("config"), P("--get"), P("remote.origin.url")); u.OK() && u.Text() == repo.URL {
			valid = true
		} else {
			x.Info("仓库地址已变更，重新克隆")
		}
	}
	oldHead := ""
	if !valid {
		_ = os.RemoveAll(cache)
		if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
			return Failed("创建缓存目录失败：%v", err)
		}
		x.Info("首次拉取：克隆到本机缓存 %s（之后只获取新的提交）", cache)
		res := git(progress, P("clone"), P("--no-checkout"), P("--progress"), P("--"), P(repo.URL), P(cache))
		if !res.OK() {
			_ = os.RemoveAll(cache)
			if setupErr != nil {
				return Failed("%v", setupErr)
			}
			return gitFailure("Git 克隆失败", res)
		}
	} else {
		_ = os.Remove(filepath.Join(cache, ".git", "index.lock")) // 上次被中断时留下的锁
		if h := in(P("rev-parse"), P("--verify"), P("--quiet"), P("HEAD")); h.OK() {
			oldHead = h.Text()
		}
		x.Info("本机缓存：%s（当前提交 %s）", cache, short(oldHead))
		res := git(progress, P("-C"), P(cache), P("fetch"), P("--prune"), P("--tags"), P("--force"), P("--progress"), P("origin"))
		if !res.OK() {
			return gitFailure("Git 获取更新失败", res)
		}
	}
	ref := x.V.Get("ref")
	if ref == "" {
		ref = repo.Branch
	}
	if ref == "" {
		ref = defaultBranch(in)
	}
	if ref == "" {
		return Failed("无法确定默认分支：请在代码仓库或本步骤中填写分支名")
	}
	commit, kind := "", ""
	for _, c := range []struct{ ref, kind string }{
		{"refs/remotes/origin/" + ref, "分支"}, {"refs/tags/" + ref, "标签"}, {ref, "提交"},
	} {
		if c.kind == "提交" && !hashRe.MatchString(ref) {
			continue
		}
		if r := in(P("rev-parse"), P("--verify"), P("--quiet"), P(c.ref+"^{commit}")); r.OK() {
			commit, kind = r.Text(), c.kind
			break
		}
	}
	if commit == "" {
		branches := []string{}
		if r := in(P("for-each-ref"), P("--format=%(refname:lstrip=3)"), P("refs/remotes/origin/")); r.OK() {
			for _, b := range r.Out {
				if b != "HEAD" {
					branches = append(branches, b)
				}
			}
		}
		return Failed("仓库中找不到分支、标签或提交 %s（现有分支：%s）", ref, listPreview(branches, 8))
	}
	x.Info("切换到%s %s（提交 %s）", kind, ref, short(commit))
	if r := git(RunOpts{Capture: true, Quiet: true}, P("-C"), P(cache), P("checkout"), P("--force"), P("--detach"), P(commit)); !r.OK() {
		return gitFailure("Git 切换版本失败", r)
	}
	if r := git(RunOpts{Capture: true, Quiet: true}, P("-C"), P(cache), P("clean"), P("-ffdxq")); !r.OK() {
		return gitFailure("清理缓存中的多余文件失败", r)
	}
	if x.V.Bool("submodules") {
		if _, err := os.Stat(filepath.Join(cache, ".gitmodules")); err == nil {
			x.Info("更新子模块……")
			if r := git(progress, P("-C"), P(cache), P("submodule"), P("update"), P("--init"), P("--recursive"), P("--force"), P("--progress")); !r.OK() {
				return gitFailure("更新子模块失败", r)
			}
		}
	}
	commits := 0
	switch {
	case oldHead == "":
		if r := in(P("log"), P("-1"), P("--format=%h  %an  %ad  %s"), P("--date=format:%Y-%m-%d %H:%M"), P(commit)); r.OK() {
			x.Info("最新提交：%s", r.Text())
		}
	case oldHead != commit:
		if r := in(P("log"), P("--format=%h  %an  %ad  %s"), P("--date=format:%Y-%m-%d %H:%M"), P(oldHead+".."+commit)); r.OK() && len(r.Out) > 0 {
			commits = len(r.Out)
			x.Info("与上次拉取相比，新增 %d 次提交：", commits)
			for i, l := range r.Out {
				if i == 20 {
					x.Out("  ……还有 %d 次提交", len(r.Out)-20)
					break
				}
				x.Out("  %s", l)
			}
		}
		if r := in(P("diff"), P("--shortstat"), P(oldHead), P(commit)); r.OK() && r.Text() != "" {
			x.Info("文件变化：%s", r.Text())
		}
	}
	label := short(commit)
	if kind != "提交" {
		label = ref + "@" + short(commit)
	}
	x.SetVersion(label)
	n, fail, ok := copyToDest(x, cache, dest)
	if !ok {
		return fail
	}
	reportProjects(x, dest.Real)
	change := ""
	switch {
	case oldHead == "":
		change = "首次克隆"
	case oldHead == commit:
		change = "与上次拉取相同"
	case commits > 0:
		change = fmt.Sprintf("新增 %d 次提交", commits)
	default:
		change = "从 " + short(oldHead) + " 切换"
	}
	return Done("拉取完成：%s %s（%s），%d 个文件已复制到本次执行的工作目录", kind, label, change, n).WithCode(0)
}

func short(h string) string {
	if len(h) > 8 {
		return h[:8]
	}
	if h == "" {
		return "无"
	}
	return h
}

// defaultBranch 远程仓库的默认分支（clone 时记录的 origin/HEAD），没有时尝试 main / master。
func defaultBranch(in func(args ...Pair) Proc) string {
	if r := in(P("symbolic-ref"), P("--quiet"), P("--short"), P("refs/remotes/origin/HEAD")); r.OK() {
		return strings.TrimPrefix(r.Text(), "origin/")
	}
	for _, b := range []string{"main", "master"} {
		if r := in(P("rev-parse"), P("--verify"), P("--quiet"), P("refs/remotes/origin/"+b)); r.OK() {
			return b
		}
	}
	return ""
}

// svnLogWith 列出本次更新包含的提交记录（失败时只提示，不影响结果）。
func svnLogWith(x *Env, wc Pair, oldRev, newRev string, build func(args ...Pair) ([]Pair, RunOpts)) {
	o, err1 := strconv.Atoi(oldRev)
	n, err2 := strconv.Atoi(newRev)
	if err1 != nil || err2 != nil || n <= o {
		return
	}
	argv, opts := build(P("log"), P("--xml"), P("-r"), P(strconv.Itoa(o+1)+":"+newRev), wc)
	opts.Silent, opts.Capture = true, true
	res := x.Local(argv, opts)
	if !res.OK() {
		return
	}
	var lx svnLogXML
	if xmlUnmarshal(res.Out, &lx) != nil || len(lx.Entries) == 0 {
		return
	}
	x.Info("本次更新包含 %d 次提交：", len(lx.Entries))
	for i, e := range lx.Entries {
		if i == 20 {
			x.Out("  ……还有 %d 次提交", len(lx.Entries)-20)
			break
		}
		when := e.Date
		if t, err := time.Parse(time.RFC3339Nano, e.Date); err == nil {
			when = t.Local().Format("2006-01-02 15:04")
		}
		msg := strings.Join(strings.Fields(strings.ReplaceAll(e.Msg, "\n", " ")), " ")
		x.Out("  r%s  %s  %s  %s", e.Revision, e.Author, when, msg)
	}
}
