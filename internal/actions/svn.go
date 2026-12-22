package actions

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"xxdeploy/internal/model"
)

// svnUpdate 旧版操作：更新用户自己检出的工作副本（新建步骤请使用「拉取代码」，目录由 xxdeploy 管理）。
var svnUpdate = &Action{
	ID: "svn.update", Name: "更新指定工作副本（旧版）", Title: "SVN 更新", Kind: model.KindLocal, Hidden: true,
	Summary: "把本机已检出的 SVN 工作副本更新到最新（或指定）版本。新建步骤建议改用「SVN · 拉取代码」，不用再关心目录",
	Behavior: []string{
		"执行前：检查工作副本，显示当前版本与仓库地址",
		"执行：svn update --non-interactive（不会弹出任何交互提示）",
		"执行后：统计更新、新增、删除的文件，列出本次包含的提交记录；版本号记为本次执行的版本标识",
		"判断：退出码不为 0，或更新后存在冲突文件，视为失败",
	},
	Params: []Param{
		{Key: "path", Label: "工作副本目录", Type: TPath, Default: "{{SvnWorkDir}}", Required: true, Help: "本机上已检出的 SVN 工作副本目录"},
		{Key: "revision", Label: "更新到版本", Type: TText, Placeholder: "留空为最新版本（HEAD）", Help: "例如 1234；用于回退发布到指定版本"},
		{Key: "username", Label: "SVN 用户名", Type: TText, Placeholder: "留空使用 svn 已缓存的凭据"},
		{Key: "password", Label: "SVN 密码", Type: TSecret, Placeholder: "{{SvnPassword}}", Help: "只能引用敏感变量；留空使用 svn 已缓存的凭据"},
		{Key: "url", Label: "仓库地址", Type: TText, Advanced: true, Placeholder: "svn://host/repo/trunk", Help: "填写后，工作副本不存在时自动检出（svn checkout）"},
	},
	Timeout: 600,
	check: func(c *Check) {
		if c.V.Get("revision") != "" {
			if _, err := strconv.Atoi(c.V.Get("revision")); err != nil && !strings.EqualFold(c.V.Get("revision"), "HEAD") {
				c.Error("params.revision", "的版本号应为数字或 HEAD")
			}
		}
		if c.V.Get("password") != "" && c.V.Get("username") == "" {
			c.Warn("params.username", "填写了 SVN 密码但未填写用户名")
		}
		if c.LookPath {
			if _, err := exec.LookPath("svn"); err != nil {
				c.Error("", "：本机找不到 svn 命令，请安装 SVN 命令行客户端")
			}
			if p := c.V.Get("path"); p != "" && !isDir(filepath.Join(p, ".svn")) && c.V.Get("url") == "" {
				c.Warn("params.path", "：目录 %s 不是 SVN 工作副本，请先检出代码或在高级参数中填写仓库地址", c.V.Masked("path"))
			}
		}
	},
	plan: func(p *Plan) {
		args := append([]Pair{P("svn"), P("update"), p.V.Pair("path"), P("--non-interactive")}, svnExtra(p.V)...)
		p.Local(args, "")
	},
	run: runSVNUpdate,
}

func svnAuth(v *Values) []Pair {
	var a []Pair
	if v.Get("username") != "" {
		a = append(a, P("--username"), v.Pair("username"))
	}
	if v.Get("password") != "" {
		a = append(a, P("--password"), v.Pair("password"), P("--no-auth-cache"))
	}
	return a
}

func svnExtra(v *Values) []Pair {
	var a []Pair
	if v.Get("revision") != "" {
		a = append(a, P("-r"), v.Pair("revision"))
	}
	return append(a, svnAuth(v)...)
}

// 让 svn 输出英文提示（便于解析），文件名编码保持不变。
var svnEnv = []string{"LC_MESSAGES=C"}

func runSVNUpdate(x *Env) Result {
	wc := x.V.Pair("path")
	x.Info("准备更新 SVN 工作副本：%s", wc.Masked)
	if !isDir(filepath.Join(wc.Real, ".svn")) {
		if x.V.Get("url") == "" {
			if !isDir(wc.Real) {
				return Failed("目录 %s 不存在：请先检出代码，或在高级参数中填写仓库地址以自动检出", wc.Masked)
			}
			return Failed("目录 %s 不是 SVN 工作副本（缺少 .svn）：请先检出代码，或在高级参数中填写仓库地址以自动检出", wc.Masked)
		}
		return svnCheckout(x, wc)
	}
	info := func(item string) string {
		r := x.Local([]Pair{P("svn"), P("info"), P("--show-item"), P(item), wc}, RunOpts{Silent: true, Capture: true, Env: svnEnv})
		if r.OK() {
			return r.Text()
		}
		return ""
	}
	oldRev := info("revision")
	if oldRev != "" {
		repo := info("url")
		if repo != "" {
			x.Info("当前版本 r%s，仓库 %s", oldRev, repo)
		} else {
			x.Info("当前版本 r%s", oldRev)
		}
	}
	x.Info("开始更新……")
	args := append([]Pair{P("svn"), P("update"), wc, P("--non-interactive")}, svnExtra(x.V)...)
	res := x.Local(args, RunOpts{Capture: true, Env: svnEnv})
	if res.Err != nil {
		return Failed("SVN 更新失败：%v", res.Err)
	}
	if res.Code != 0 {
		hint := svnHint(append(res.ErrOut, res.Out...))
		if hint == "" {
			hint = lastLine(res.ErrOut)
		}
		return Failed("SVN 更新失败（退出码 %d）：%s", res.Code, hint).WithCode(res.Code)
	}
	r := parseSVN(res.Out)
	if len(r.Conflicts) > 0 {
		return Failed("SVN 更新后存在 %d 个冲突文件：%s。请在工作副本中解决冲突（svn resolve）后重试",
			len(r.Conflicts), listPreview(basenames(r.Conflicts), 5)).WithCode(0)
	}
	if r.Revision == "" {
		r.Revision = info("revision")
	}
	if r.Revision != "" {
		x.SetVersion("r" + r.Revision)
	}
	if oldRev != "" && r.Revision != "" && oldRev != r.Revision {
		svnLog(x, wc, oldRev, r.Revision)
	}
	switch {
	case r.changed() == 0 && r.Revision != "":
		return Done("已是最新版本 r%s，没有文件变化", r.Revision).WithCode(0)
	case oldRev != "" && r.Revision != "" && oldRev != r.Revision:
		return Done("SVN 更新完成：r%s → r%s，更新 %d 个、新增 %d 个、删除 %d 个文件",
			oldRev, r.Revision, len(r.Updated), len(r.Added), len(r.Deleted)).WithCode(0)
	default:
		return Done("SVN 更新完成：版本 r%s，更新 %d 个、新增 %d 个、删除 %d 个文件",
			r.Revision, len(r.Updated), len(r.Added), len(r.Deleted)).WithCode(0)
	}
}

func svnCheckout(x *Env, wc Pair) Result {
	url := x.V.Pair("url")
	x.Info("工作副本不存在，开始检出：%s → %s", url.Masked, wc.Masked)
	args := append([]Pair{P("svn"), P("checkout"), url, wc, P("--non-interactive")}, svnExtra(x.V)...)
	res := x.Local(args, RunOpts{Capture: true, Quiet: true, Env: svnEnv})
	if res.Err != nil {
		return Failed("SVN 检出失败：%v", res.Err)
	}
	if res.Code != 0 {
		for _, l := range res.ErrOut {
			x.Log.Emit(model.LogErr, l)
		}
		hint := svnHint(res.ErrOut)
		if hint == "" {
			hint = lastLine(res.ErrOut)
		}
		return Failed("SVN 检出失败（退出码 %d）：%s", res.Code, hint).WithCode(res.Code)
	}
	r := parseSVN(res.Out)
	x.Info("已检出 %d 个文件和目录（文件清单较长，已省略）", len(r.Added))
	if r.Revision != "" {
		x.SetVersion("r" + r.Revision)
	}
	return Done("SVN 检出完成：版本 r%s，共 %d 个文件和目录", r.Revision, len(r.Added)).WithCode(0)
}

type svnLogXML struct {
	Entries []struct {
		Revision string `xml:"revision,attr"`
		Author   string `xml:"author"`
		Date     string `xml:"date"`
		Msg      string `xml:"msg"`
	} `xml:"logentry"`
}

// svnLog 列出本次更新包含的提交记录（旧版工作副本更新使用步骤参数中的凭据）。
func svnLog(x *Env, wc Pair, oldRev, newRev string) {
	svnLogWith(x, wc, oldRev, newRev, func(args ...Pair) ([]Pair, RunOpts) {
		argv := append(append([]Pair{P("svn")}, args...), P("--non-interactive"))
		return append(argv, svnAuth(x.V)...), RunOpts{Env: svnEnv}
	})
}
