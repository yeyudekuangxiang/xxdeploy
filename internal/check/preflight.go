package check

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"xxdeploy/internal/actions"
	"xxdeploy/internal/model"
	"xxdeploy/internal/proc"
	"xxdeploy/internal/render"
	"xxdeploy/internal/sshx"
)

// ---------- 试运行 ----------

// DryRunItem 试运行结果：步骤将执行的命令（已脱敏），不执行。
type DryRunItem struct {
	StepID      string        `json:"stepId"`
	Name        string        `json:"name"`
	Action      string        `json:"action"`
	ActionLabel string        `json:"actionLabel"`
	Kind        string        `json:"kind"`
	Location    string        `json:"location"`
	Enabled     bool          `json:"enabled"`
	Confirm     bool          `json:"confirm"`
	Commands    []actions.Cmd `json:"commands"`
	TimeoutSec  int           `json:"timeoutSec"`
	Error       string        `json:"error"`
}

// DryRun 解析所有步骤的命令（使用占位的执行 ID）。
func DryRun(p *model.Pipeline, s model.Settings, lookupEnv func(string) (string, bool), srv *model.Server) []DryRunItem {
	now := time.Now()
	return DryRunFor(p, s, lookupEnv, srv, now.Format("20060102-150405")+"-dryrun", now)
}

// DryRunFor 按指定执行 ID 与时间解析命令，结果与实际执行时一致。
func DryRunFor(p *model.Pipeline, s model.Settings, lookupEnv func(string) (string, bool), srv *model.Server, execID string, execTime time.Time) []DryRunItem {
	return DryRunIn(p, s, lookupEnv, srv, execID, execTime, "")
}

// DryRunIn 与 DryRunFor 相同，并指定本次执行的工作目录（执行详情页使用执行记录中的目录）。
func DryRunIn(p *model.Pipeline, s model.Settings, lookupEnv func(string) (string, bool), srv *model.Server, execID string, execTime time.Time, workDir string) []DryRunItem {
	r := actions.NewResolver(p, render.Env{Settings: s, ExecutionID: execID, ExecTime: execTime, LookupEnv: lookupEnv, Server: srv, WorkDir: workDir})
	location := "（未选择服务器）"
	if srv != nil {
		location = srv.Label()
	}
	out := make([]DryRunItem, 0, len(p.Steps))
	for i := range p.Steps {
		st := &p.Steps[i]
		item := DryRunItem{StepID: st.ID, Name: st.Name, Action: st.Action, ActionLabel: actions.Label(st.Action),
			Enabled: st.Enabled, Confirm: st.Confirm, Commands: []actions.Cmd{}}
		a := actions.Get(st.Action)
		if a == nil {
			item.Error = fmt.Sprintf("操作 %q 不存在", st.Action)
			out = append(out, item)
			continue
		}
		item.Kind = a.Kind
		item.Location = "本机"
		if a.Remote() {
			item.Location = location
		}
		item.TimeoutSec = r.StepTimeout(st, a.Timeout)
		v, err := actions.Resolve(a, st, r)
		if err != nil {
			item.Error = err.Error()
		}
		item.Commands = actions.Commands(a, v, st, r)
		out = append(out, item)
	}
	return out
}

// ---------- 服务器连接 ----------

// Remote 连接服务器所需的信息。
type Remote struct {
	Server     *model.Server
	Secrets    model.ServerSecrets
	KnownHosts []string
	Timeout    time.Duration
}

func (r *Remote) config() sshx.Config {
	s := r.Server
	return sshx.Config{
		Host: s.Host, Port: s.Port, User: s.User,
		Auth:       sshx.Auth{Type: s.AuthType, Password: r.Secrets.Password, KeyPath: s.KeyPath, KeyContent: r.Secrets.KeyContent, Passphrase: r.Secrets.Passphrase},
		TrustedKey: s.HostKey,
		KnownHosts: r.KnownHosts,
		Timeout:    r.Timeout,
	}
}

// HostKeyInfo 主机密钥校验结果。
type HostKeyInfo struct {
	Status      string `json:"status"` // trusted | unknown | mismatch
	Fingerprint string `json:"fingerprint"`
	KeyType     string `json:"keyType"`
	Key         string `json:"key"`
	Expected    string `json:"expected,omitempty"`
	Source      string `json:"source,omitempty"`
}

func hostKeyInfo(err error) *HostKeyInfo {
	var he *sshx.HostKeyError
	if !errors.As(err, &he) {
		return nil
	}
	info := &HostKeyInfo{Status: "mismatch", Fingerprint: he.Fingerprint, KeyType: he.KeyType, Key: he.Key, Expected: he.Expected, Source: he.Source}
	if he.Unknown {
		info.Status = "unknown"
	}
	return info
}

func runRemote(ctx context.Context, c *sshx.Client, cmd string) (string, string, int, error) {
	return runRemoteInput(ctx, c, cmd, "")
}

// runRemoteInput 与 runRemote 相同，并把 stdin 作为远程命令的标准输入。
func runRemoteInput(ctx context.Context, c *sshx.Client, cmd, stdin string) (string, string, int, error) {
	var out, errb bytes.Buffer
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	o := sshx.RunOptions{Stdout: &out, Stderr: &errb}
	if stdin != "" {
		o.Stdin = strings.NewReader(stdin)
	}
	code, err := c.Run(ctx, cmd, o)
	return out.String(), errb.String(), code, err
}

// markers 解析 “__KEY__ value” 形式的输出行。
func markers(out string) map[string][]string {
	m := map[string][]string{}
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "__") {
			continue
		}
		end := strings.Index(l[2:], "__")
		if end < 0 {
			continue
		}
		key := l[2 : 2+end]
		m[key] = append(m[key], strings.TrimSpace(l[2+end+2:]))
	}
	return m
}

func first(m map[string][]string, k string) string {
	if v := m[k]; len(v) > 0 {
		return v[0]
	}
	return ""
}

func authText(t string) string {
	switch t {
	case model.AuthPassword:
		return "密码登录"
	case model.AuthKey:
		return "私钥登录"
	}
	return "本机 SSH 密钥登录"
}

// ServerTest 服务器连接测试结果。
type ServerTest struct {
	OK      bool                `json:"ok"`
	Message string              `json:"message"`
	HostKey *HostKeyInfo        `json:"hostKey,omitempty"`
	Results []model.CheckResult `json:"results"`
}

// TestServer 测试连接：主机密钥、登录、系统信息、sudo 与常用命令。
func TestServer(ctx context.Context, rem *Remote) *ServerTest {
	t := &ServerTest{Results: []model.CheckResult{}}
	start := time.Now()
	c, err := sshx.Dial(ctx, rem.config())
	if err != nil {
		t.HostKey = hostKeyInfo(err)
		t.Message = err.Error()
		return t
	}
	defer c.Close()
	fp, kt, key := c.HostKey()
	t.HostKey = &HostKeyInfo{Status: "trusted", Fingerprint: fp, KeyType: kt, Key: key}
	add := func(name, status, format string, a ...any) {
		t.Results = append(t.Results, model.CheckResult{Name: name, Status: status, Detail: fmt.Sprintf(format, a...)})
	}
	add("SSH 登录", "ok", "%s 登录成功（%s），耗时 %dms", rem.Server.Address(), authText(rem.Server.AuthType), time.Since(start).Milliseconds())
	out, _, _, err := runRemote(ctx, c, `echo "__OS__ $(. /etc/os-release 2>/dev/null; echo "$PRETTY_NAME") $(uname -srm)"; `+
		`echo "__ID__ $(id)"; if sudo -n true 2>/dev/null; then echo "__SUDO__ all"; else echo "__SUDO__ no"; fi; `+
		`sudo -n -l 2>/dev/null | sed -n 's/^ *(.*) *NOPASSWD: */__SUDOL__ /p' | head -n 20; `+
		`for c in rsync timeout tar sha256sum systemctl journalctl curl dotnet; do command -v "$c" >/dev/null 2>&1 && echo "__CMD__ $c"; done; `+
		`dotnet --list-runtimes 2>/dev/null | sed 's/^/__RT__ /'`)
	if err != nil {
		add("系统信息", "fail", "执行检查命令失败：%v", err)
		t.Message = "已连接，但执行检查命令失败"
		return t
	}
	m := markers(out)
	add("目标系统", "ok", "%s", first(m, "OS"))
	add("登录用户", "ok", "%s", first(m, "ID"))
	sudoPW := rem.Server.SudoPassword(rem.Secrets)
	switch {
	case strings.HasPrefix(first(m, "ID"), "uid=0("):
		add("sudo", "ok", "登录用户为 root，不需要 sudo")
	case sudoPW != "":
		// 与执行时相同的方式验证一次 sudo 密码（密码错误时只尝试一次）
		if sout, _, _, err := runRemoteInput(ctx, c, "sh -c "+render.Quote(sudoPasswordScript), sudoPW+"\n"); err != nil {
			add("sudo 密码", "fail", "验证 sudo 密码失败：%v", err)
		} else {
			r := parseSudoPassword(sout, rem.Server.User)
			add("sudo 密码", r.status, "%s", r.detail)
		}
	case first(m, "SUDO") == "all":
		add("sudo", "ok", "sudo -n 免密可用（不限命令）")
	case len(m["SUDOL"]) > 0:
		add("sudo", "ok", "已免密授权的命令：\n%s", strings.Join(m["SUDOL"], "\n"))
	default:
		add("sudo", "warn", "sudo -n 不可用：停止 / 启动服务、覆盖应用目录等步骤需要 sudo。请在下面的「sudo」中选择使用登录密码或填写 sudo 密码，"+
			"或在目标机 sudoers 中为登录用户免密授权（在流程编辑页点「预检」可查看建议的 sudoers 配置）")
	}
	have := map[string]bool{}
	for _, c := range m["CMD"] {
		have[c] = true
	}
	var missing []string
	for _, c := range []string{"rsync", "timeout", "tar", "sha256sum", "systemctl", "journalctl"} {
		if !have[c] {
			missing = append(missing, c)
		}
	}
	if len(missing) == 0 {
		add("常用命令", "ok", "rsync、timeout、tar、sha256sum、systemctl、journalctl 均可用")
	} else {
		add("常用命令", "warn", "缺少：%s（缺少 rsync 时覆盖改用 cp，缺少 timeout 时远程命令没有超时保护）", strings.Join(missing, "、"))
	}
	if rts := m["RT"]; len(rts) > 0 {
		add(".NET 运行时", "ok", "%s", strings.Join(rts, "\n"))
	} else {
		add(".NET 运行时", "warn", "没有安装 .NET 运行时（框架依赖部署需要；自包含部署不需要）")
	}
	t.OK = true
	t.Message = "连接成功"
	return t
}

// ---------- 预检 ----------

func localVersion(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	var out bytes.Buffer
	c.Stdout = &out
	proc.Prepare(c)
	if err := c.Run(); err != nil {
		return "", err
	}
	return strings.TrimSpace(strings.SplitN(out.String(), "\n", 2)[0]), nil
}

type stepVals struct {
	step *model.Step
	act  *actions.Action
	v    *actions.Values
}

// sudoersEscape 按 sudoers 语法转义参数中的特殊字符。
func sudoersEscape(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `,`, `\,`, `:`, `\:`, `=`, `\=`, ` `, `\ `)
	return r.Replace(s)
}

// Preflight 执行前预检：配置、本机命令、服务器连接、远程命令与目录、sudo 授权、.NET 运行时。
func Preflight(ctx context.Context, p *model.Pipeline, s model.Settings, lookupEnv func(string) (string, bool), rem *Remote,
	repoSec func(id string) (model.RepoSecrets, error)) []model.CheckResult {
	s = s.WithDefaults()
	var out []model.CheckResult
	add := func(name, status, format string, args ...any) {
		out = append(out, model.CheckResult{Name: name, Status: status, Detail: fmt.Sprintf(format, args...)})
	}
	var srv *model.Server
	if rem != nil {
		srv = rem.Server
	}

	// 1. 配置校验
	issues := Validate(p, s, Options{LookupEnv: lookupEnv, LookPath: true, Server: srv})
	errs := Errors(issues)
	switch {
	case len(errs) > 0:
		var msgs []string
		for i, e := range errs {
			if i == 6 {
				msgs = append(msgs, fmt.Sprintf("……共 %d 个错误", len(errs)))
				break
			}
			msgs = append(msgs, e.Message)
		}
		add("配置与变量", "fail", "%s", strings.Join(msgs, "\n"))
	case len(issues) > 0:
		add("配置与变量", "warn", "%d 条警告，点击「校验」查看", len(issues))
	default:
		add("配置与变量", "ok", "变量完整，参数无误")
	}

	execTime := time.Now()
	execID := execTime.Format("20060102-150405") + "-pre"
	r := actions.NewResolver(p, render.Env{Settings: s, ExecutionID: execID, ExecTime: execTime, LookupEnv: lookupEnv, Server: srv})
	var steps []stepVals
	scans := map[*model.Step]actions.ShellScan{} // 自定义远程命令中执行的命令与 sudo 调用
	tools := map[string]bool{}
	usesWork := false
	for i := range p.Steps {
		st := &p.Steps[i]
		a := actions.Get(st.Action)
		if !st.Enabled || a == nil {
			continue
		}
		v, _ := actions.Resolve(a, st, r)
		steps = append(steps, stepVals{st, a, v})
		if a.ID == model.ActionCustomRemote {
			scans[st] = actions.ScanShell(v.Get("command"))
		}
		if a.Output != nil && !a.Output.Remote {
			usesWork = true
		}
		switch {
		case st.Action == "svn.update", st.Action == "svn.checkout":
			tools["svn"] = true
		case st.Action == "git.checkout":
			tools["git"] = true
		case strings.HasPrefix(st.Action, "dotnet."):
			tools["dotnet"] = true
		case st.Action == model.ActionCustomLocal && v.Get("file") != "":
			tools[v.Get("file")] = true
		}
	}

	// 2. 本机命令
	names := make([]string, 0, len(tools))
	for t := range tools {
		names = append(names, t)
	}
	sort.Strings(names)
	for _, t := range names {
		path, err := exec.LookPath(t)
		if err != nil {
			add("本机命令 "+t, "fail", "找不到 %s，请安装或检查 PATH", t)
			continue
		}
		switch t {
		case "svn":
			if ver, err := localVersion(ctx, "svn", "--version", "--quiet"); err == nil {
				add("本机 svn", "ok", "%s（版本 %s）", path, ver)
				continue
			}
		case "dotnet":
			if ver, err := localVersion(ctx, "dotnet", "--version"); err == nil {
				add("本机 .NET SDK", "ok", "%s（版本 %s）", path, ver)
				continue
			}
		case "git":
			if ver, err := localVersion(ctx, "git", "--version"); err == nil {
				add("本机 git", "ok", "%s（%s）", path, ver)
				continue
			}
		}
		add("本机命令 "+t, "ok", "%s", path)
	}

	// 3. 工作目录与代码仓库
	if usesWork {
		if err := checkWorkRoot(s.WorkRoot); err != nil {
			add("工作目录", "fail", "%v（请在设置中修改「工作目录」）", err)
		} else {
			add("工作目录", "ok", "%s（每次执行在其下建立独立目录）", s.WorkRoot)
		}
	}
	checked := map[string]bool{}
	for _, sv := range steps {
		id := actions.RepoID(sv.act, sv.step)
		if id == "" || checked[id] {
			continue
		}
		checked[id] = true
		repo := p.Repo(id)
		if repo == nil {
			add("代码仓库", "fail", "步骤「%s」选择的代码仓库已被删除", sv.step.Name)
			continue
		}
		var sec model.RepoSecrets
		if repoSec != nil {
			var err error
			if sec, err = repoSec(id); err != nil {
				add("代码仓库「"+repo.Name+"」", "fail", "读取仓库密码失败：%v", err)
				continue
			}
		}
		tctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		info := actions.TestRepo(tctx, &actions.RepoTarget{Repo: repo, Secrets: sec})
		cancel()
		st := "ok"
		if !info.OK {
			st = "fail"
		}
		detail := info.Message
		if cache := actions.CacheDir(s.WorkRoot, id); s.WorkRoot != "" {
			if _, err := os.Stat(cache); err == nil {
				detail += "；本机已有缓存，拉取时只更新变化的部分"
			} else {
				detail += "；第一次拉取需要完整下载"
			}
		}
		add("代码仓库「"+repo.Name+"」", st, "%s", detail)
	}

	if !UsesRemote(p) {
		add("服务器", "skip", "流程没有在服务器上执行的步骤")
		return out
	}
	if srv == nil {
		add("服务器", "fail", "流程没有选择目标服务器")
		return out
	}

	// 3. 连接
	start := time.Now()
	c, err := sshx.Dial(ctx, rem.config())
	if err != nil {
		if hk := hostKeyInfo(err); hk != nil && hk.Status == "unknown" {
			add("SSH 连接 "+srv.Label(), "fail", "首次连接，主机指纹尚未确认（%s %s）：请到「服务器」页面点击「测试连接」，核对指纹后信任", hk.KeyType, hk.Fingerprint)
		} else {
			add("SSH 连接 "+srv.Label(), "fail", "%v", err)
		}
		return out
	}
	defer c.Close()
	fp, _, _ := c.HostKey()
	add("SSH 连接 "+srv.Label(), "ok", "%s，耗时 %dms，主机指纹 %s", authText(srv.AuthType), time.Since(start).Milliseconds(), fp)

	// 4. 一次性探测远程环境。应用目录、服务名取自各步骤的参数，可能不止一个
	appDirs := actions.AppDirs(r)
	var svcs []string // 停止、启动、检查状态的服务，以及覆盖前要确认已停止的服务
	seenSvc := map[string]bool{}
	for _, sv := range steps {
		switch sv.act.ID {
		case "service.stop", "service.start", "service.status":
		case "remote.deploy":
			if !sv.v.Bool("requireStopped") {
				continue
			}
		default:
			continue
		}
		if n := sv.v.Get("service"); n != "" && !seenSvc[n] {
			seenSvc[n] = true
			svcs = append(svcs, n)
		}
	}
	tmpDir := "/tmp"
	for _, sv := range steps {
		if sv.act.ID == model.ActionUpload && strings.HasPrefix(sv.v.Get("remote"), "/") {
			tmpDir = sv.v.Get("remote")[:strings.LastIndex(sv.v.Get("remote"), "/")+1]
		}
	}
	var sb strings.Builder
	sb.WriteString(`existing() { d=$1; while [ ! -e "$d" ] && [ "$d" != "/" ]; do d=$(dirname "$d"); done; echo "$d"; }; `)
	sb.WriteString(`echo "__OS__ $(. /etc/os-release 2>/dev/null; echo "$PRETTY_NAME") $(uname -m)"; echo "__UID__ $(id -u)"; echo "__USER__ $(id -un)"; echo "__GROUPS__ $(id -nG)"; `)
	sb.WriteString(`for c in rsync timeout tar sha256sum systemctl journalctl cmp curl dotnet cp sudo awk od; do p=$(command -v "$c" 2>/dev/null) && echo "__CMD__ $c $p"; done; `)
	// 自定义远程命令用到的命令（另外查找全小写的写法，用于提示大小写写错）；sudo 执行的命令可能只在 sbin 目录里
	var userCmds []string
	seenCmd := map[string]bool{}
	for _, sv := range steps {
		for _, n := range scans[sv.step].Names {
			for _, c := range []string{n, strings.ToLower(n)} {
				if !seenCmd[c] {
					seenCmd[c] = true
					userCmds = append(userCmds, render.Quote(c))
				}
			}
		}
	}
	if len(userCmds) > 0 {
		sb.WriteString(`for c in ` + strings.Join(userCmds, " ") + `; do p=$(command -v "$c" 2>/dev/null) || ` +
			`p=$(for d in /usr/local/sbin /usr/sbin /sbin; do [ -x "$d/$c" ] && echo "$d/$c" && break; done); [ -n "$p" ] && echo "__UCMD__ $c $p"; done; `)
	}
	for i, sv := range steps {
		if _, ok := scans[sv.step]; ok && sv.v.Get("workDir") != "" {
			fmt.Fprintf(&sb, `[ -d %s ] && echo "__UWD__ %d yes" || echo "__UWD__ %d no"; `, render.Quote(sv.v.Get("workDir")), i, i)
		}
	}
	for i, d := range appDirs {
		fmt.Fprintf(&sb, `[ -d %s ] && echo "__APPDIR__ %d yes" || echo "__APPDIR__ %d no"; `, render.Quote(d), i, i)
		fmt.Fprintf(&sb, `echo "__DFAPP__ %d $(df -Pk "$(existing %s)" 2>/dev/null | tail -n 1)"; `, i, render.Quote(d))
	}
	sb.WriteString(`echo "__DFTMP__ $(df -Pk "$(existing ` + render.Quote(tmpDir) + `)" 2>/dev/null | tail -n 1)"; `)
	for i, n := range svcs {
		fmt.Fprintf(&sb, `echo "__UNIT__ %d $(systemctl show -p LoadState --value %s 2>/dev/null)"; `, i, render.Quote(n))
	}
	sb.WriteString(`dotnet --list-runtimes 2>/dev/null | sed 's/^/__RT__ /'`)
	probeOut, probeErr, _, err := runRemote(ctx, c, sb.String())
	if err != nil {
		add("远程环境", "fail", "执行检查命令失败：%v %s", err, strings.TrimSpace(probeErr))
		return out
	}
	m := markers(probeOut)
	root := first(m, "UID") == "0"
	has := map[string]string{}
	for _, l := range m["CMD"] {
		if name, p, ok := strings.Cut(l, " "); ok {
			has[name] = p
		}
	}
	add("目标系统", "ok", "%s", first(m, "OS"))

	uses := map[string]bool{}
	for _, sv := range steps {
		uses[sv.act.ID] = true
	}
	need := func(cmd, why string, fatal bool) {
		if has[cmd] != "" {
			add("远程 "+cmd, "ok", "%s", has[cmd])
			return
		}
		status := "warn"
		if fatal {
			status = "fail"
		}
		add("远程 "+cmd, status, "目标机没有 %s：%s", cmd, why)
	}
	if uses["remote.extract"] {
		need("tar", "无法解压安装包", true)
	}
	if uses["remote.preview"] || uses["remote.deploy"] {
		fatal := false
		for _, sv := range steps {
			if sv.act.ID == "remote.deploy" && sv.v.Get("mode") == "rsync" {
				fatal = true
			}
		}
		need("rsync", "预览与覆盖将改用逐个比较和 cp -av（无法区分新增与更新）", fatal)
	}
	if uses[model.ActionUpload] {
		need("sha256sum", "上传后只能核对文件大小", false)
	}
	if uses["service.stop"] || uses["service.start"] || uses["service.status"] || uses["service.logs"] {
		need("systemctl", "无法管理服务", true)
	}
	if uses["service.logs"] {
		need("journalctl", "无法查看服务日志", true)
		groups := " " + first(m, "GROUPS") + " "
		if !root && !strings.Contains(groups, " systemd-journal ") && !strings.Contains(groups, " adm ") && !strings.Contains(groups, " wheel ") {
			add("日志权限", "warn", "用户 %s 不在 systemd-journal 组，可能看不到服务日志（usermod -aG systemd-journal %s）", first(m, "USER"), first(m, "USER"))
		}
	}
	if has["timeout"] == "" {
		add("远程 timeout", "warn", "目标机没有 timeout 命令：远程命令没有超时保护，取消后可能继续运行")
	}

	// 自定义远程命令：用到的命令、工作目录
	userPath := map[string]string{}
	for _, l := range m["UCMD"] {
		if name, p, ok := strings.Cut(l, " "); ok {
			userPath[name] = p
		}
	}
	workDirOK := map[int]bool{}
	for _, l := range m["UWD"] {
		if f := strings.Fields(l); len(f) == 2 {
			n, _ := strconv.Atoi(f[0])
			workDirOK[n] = f[1] == "yes"
		}
	}
	usesShared, sharedPath := false, false // sharedPath：之前的共享步骤修改过 PATH 或读取过其他脚本
	for _, sv := range steps {
		if actions.SharesState(sv.step) {
			usesShared = true
		}
	}
	if usesShared && (has["awk"] == "" || has["od"] == "") {
		add("共享 SSH 会话", "warn", "目标机没有 awk 或 od：共享 SSH 会话的步骤照常执行，但无法把目录和环境变量传给下一步")
	}
	for i, sv := range steps {
		sc, ok := scans[sv.step]
		if !ok {
			continue
		}
		if actions.SharesState(sv.step) {
			sc.ChangesPath = sc.ChangesPath || sharedPath
			sharedPath = sc.ChangesPath
		}
		status := "ok"
		var problems, found []string
		if d := sv.v.Masked("workDir"); d != "" && !workDirOK[i] {
			status = "fail"
			problems = append(problems, fmt.Sprintf("远程工作目录 %s 不存在（执行前会先 cd 到这个目录）", d))
		}
		var missing []string
		for _, n := range sc.Names {
			switch p := userPath[n]; {
			case p == "":
				if lower := strings.ToLower(n); lower != n && userPath[lower] != "" {
					n += fmt.Sprintf("（命令区分大小写，应为 %s）", lower)
				}
				missing = append(missing, n)
			case strings.Contains(p, "/"):
				found = append(found, n+"（"+p+"）")
			default:
				found = append(found, n) // shell 内置命令
			}
		}
		if len(missing) > 0 {
			msg := "目标机上找不到命令 " + strings.Join(missing, "、") + "，执行时会报 command not found"
			if sc.ChangesPath {
				msg = "目标机上找不到命令 " + strings.Join(missing, "、") + "（这一步或之前的共享步骤修改了 PATH、读取了其他脚本，执行时也许能找到）"
				if status == "ok" {
					status = "warn"
				}
			} else {
				status = "fail"
			}
			problems = append(problems, msg)
		}
		switch {
		case len(problems) > 0:
			add("远程命令："+sv.step.Name, status, "%s", strings.Join(problems, "\n"))
		case len(found) > 0:
			detail := "用到的命令都在：" + strings.Join(found, "、")
			if d := sv.v.Masked("workDir"); d != "" {
				detail = "工作目录 " + d + " 存在；" + detail
			}
			add("远程命令："+sv.step.Name, "ok", "%s", detail)
		}
	}

	// 应用目录、服务、磁盘。只有一个时用原来的名称，多个时在名称后注明是哪一个
	byIndex := func(key string) map[int]string {
		out := map[int]string{}
		for _, l := range m[key] {
			n, rest, _ := strings.Cut(l, " ")
			if i, err := strconv.Atoi(n); err == nil {
				out[i] = strings.TrimSpace(rest)
			}
		}
		return out
	}
	named := func(base string, count int, which string) string {
		if count > 1 {
			return base + "：" + which
		}
		return base
	}
	// subject 名称里已经写明是哪一个时，说明中不再重复
	subject := func(count int, which string) string {
		if count > 1 {
			return ""
		}
		return which + " "
	}
	appState, appDisk, units := byIndex("APPDIR"), byIndex("DFAPP"), byIndex("UNIT")
	for i, d := range appDirs {
		name, who := named("应用目录", len(appDirs), d), subject(len(appDirs), d)
		if appState[i] == "yes" {
			add(name, "ok", "%s已存在", who)
		} else {
			add(name, "warn", "%s还不存在：首次部署时由覆盖步骤创建（上级目录需要存在）", who)
		}
	}
	for i, n := range svcs {
		name, who := named("服务单元", len(svcs), n), subject(len(svcs), n)
		switch st := units[i]; st {
		case "loaded":
			add(name, "ok", "%s已注册", who)
		case "":
			add(name, "warn", "无法读取 %s 的状态", n)
		default:
			add(name, "fail", "systemd 中没有 %s（%s）：请先在目标机上创建服务单元", n, st)
		}
	}
	disk := func(name, line string) {
		f := strings.Fields(line)
		if len(f) >= 6 {
			if avail, err := strconv.ParseInt(f[3], 10, 64); err == nil {
				free := avail * 1024
				st := "ok"
				if free < 500<<20 {
					st = "warn"
				}
				add(name, st, "%s 剩余 %s（%s 已用）", f[5], actions.HumanSize(free), f[4])
			}
		}
	}
	seenMount := map[string]bool{}
	for i, d := range appDirs {
		// 多个应用目录在同一块磁盘上时只列一次
		if f := strings.Fields(appDisk[i]); len(f) >= 6 && !seenMount[f[5]] {
			seenMount[f[5]] = true
			disk(named("应用目录所在磁盘", len(appDirs), d), appDisk[i])
		}
	}
	disk("临时目录所在磁盘", first(m, "DFTMP"))

	// .NET 运行时
	for _, sv := range steps {
		if sv.act.ID != "dotnet.publish" || sv.v.Get("selfContained") == "true" {
			continue
		}
		projPath := sv.v.Get("project")
		if src := sv.v.Raw("source"); strings.TrimSpace(src) != "" {
			// 源码来自「拉取代码」：用本机的仓库缓存读取项目文件
			projPath = ""
			if cache := sourceCache(p, src, s.WorkRoot); cache != "" {
				if rel := sv.v.Get("project"); rel != "" {
					projPath = filepath.Join(cache, filepath.FromSlash(rel))
				} else if pf, err := actions.PickProject("publish", actions.FindProjects(cache)); err == nil {
					projPath = filepath.Join(cache, filepath.FromSlash(pf.Path))
				}
			}
			if projPath == "" {
				have := strings.Join(m["RT"], "；")
				if have == "" {
					have = "无"
				}
				add(".NET 运行时", "skip", "执行过一次「拉取代码」后才能读取项目需要的 .NET 运行时（目标机已安装：%s）", have)
				break
			}
		}
		info, err := actions.ReadProject(projPath)
		if err != nil {
			break
		}
		name, ver, ok := info.RuntimeNeed()
		if !ok {
			break
		}
		var found []string
		for _, l := range m["RT"] {
			if strings.HasPrefix(l, name+" "+ver+".") {
				found = append(found, strings.Fields(l)[1])
			}
		}
		if len(found) > 0 {
			add(".NET 运行时", "ok", "项目需要 %s %s，目标机已安装 %s", name, ver, strings.Join(found, "、"))
		} else if has["dotnet"] == "" {
			add(".NET 运行时", "fail", "项目需要 %s %s（框架依赖部署），目标机没有安装 .NET：请安装对应运行时，或在「dotnet 发布」中改为自包含部署", name, ver)
		} else {
			add(".NET 运行时", "fail", "项目需要 %s %s，目标机只有：%s。请安装对应版本，或改为自包含部署", name, ver, strings.Join(m["RT"], "；"))
		}
		break
	}

	// 健康检查能否经 SSH 隧道
	for _, sv := range steps {
		if sv.act.ID != "health.http" {
			continue
		}
		if u, err := url.Parse(sv.v.Get("url")); err == nil && u.Host != "" {
			host := u.Host
			if u.Port() == "" {
				port := "80"
				if u.Scheme == "https" {
					port = "443"
				}
				host = net.JoinHostPort(u.Hostname(), port)
			}
			if c.CheckForward(ctx, host) == sshx.ErrForwardingProhibited {
				if has["curl"] != "" {
					add("健康检查", "warn", "服务器禁止 SSH 端口转发，健康检查将使用目标机上的 curl")
				} else {
					add("健康检查", "fail", "服务器禁止 SSH 端口转发，且目标机没有 curl：无法进行健康检查")
				}
			} else {
				add("健康检查", "ok", "可以经 SSH 连接从服务器本机请求 %s", sv.v.Masked("url"))
			}
		}
		break
	}

	// 5. sudo 授权：预置操作需要 sudo 的命令，以及自定义远程命令中的 sudo
	if root {
		add("sudo 授权", "ok", "登录用户为 root，不需要 sudo")
		return out
	}
	hasCmd := func(c string) bool { return has[c] != "" }
	masker := render.NewMasker(r.Secrets())
	type sudoCheck struct {
		step  string
		runAs string   // 为空表示 root
		argv  []string // 命令与参数
		shown string   // 展示用（已脱敏）
	}
	var checks []sudoCheck
	seen := map[string]bool{}
	addCheck := func(ck sudoCheck) {
		if key := ck.runAs + "\x00" + strings.Join(ck.argv, "\x00"); !seen[key] {
			seen[key] = true
			checks = append(checks, ck)
		}
	}
	for _, sv := range steps {
		for _, cmd := range actions.SudoCommands(sv.act, sv.v, hasCmd) {
			if argv, err := render.SplitWords(strings.TrimPrefix(cmd.Real, "sudo -n ")); err == nil && len(argv) > 0 {
				addCheck(sudoCheck{sv.step.Name, "", argv, cmd.Masked})
			}
		}
		for _, call := range scans[sv.step].Sudo {
			shown := masker.Mask(call.Text)
			if call.Why != "" {
				add("sudo 授权："+sv.step.Name, "warn", "%s：%s。请确认已免密授权，否则执行时会因为需要密码而失败", call.Why, shown)
				continue
			}
			addCheck(sudoCheck{sv.step.Name, call.RunAs, call.Argv, shown})
		}
	}
	if len(checks) == 0 {
		return out
	}
	if has["sudo"] == "" {
		add("sudo 授权", "fail", "目标机没有 sudo 命令，「%s」等步骤需要用 sudo 执行", checks[0].step)
		return out
	}
	// sudo -l 只说明是否允许执行，-l -l 才能看出匹配的规则是否免密（见 sudo.go）；最后列出全部权限供较早的 sudo 版本对照
	var script strings.Builder
	// 服务器配置了 sudo 密码时，先与执行时一样验证一次密码；之后同一个 shell 里的 sudo -n -l 可以用上这次验证，
	// 只需要确认 sudoers 允许执行。密码验证失败时按免密方式判断（免密规则的命令照常能执行）。
	sudoPW := rem.Server.SudoPassword(rem.Secrets)
	if sudoPW != "" {
		script.WriteString(sudoPasswordScript)
	}
	for i, ck := range checks {
		args := make([]string, len(ck.argv))
		for j, a := range ck.argv {
			args[j] = render.Quote(a)
		}
		if ck.runAs != "" {
			args = append([]string{"-u", render.Quote(ck.runAs)}, args...)
		}
		if sudoPW != "" {
			fmt.Fprintf(&script, `LC_ALL=C sudo -n -l %s >/dev/null 2>&1; echo "__SUDOT__ %d $?"; `, strings.Join(args, " "), i)
		}
		fmt.Fprintf(&script, `o=$(LC_ALL=C sudo -n -l -l %s 2>&1); echo "__SUDO__ %d $?"; printf '%%s\n' "$o" | sed 's/^/__SUDO%dO__ /'; `, strings.Join(args, " "), i, i)
	}
	script.WriteString(`LC_ALL=C sudo -n -l -l 2>/dev/null | sed 's/^/__SUDOL__ /'`)
	wire, stdin := script.String(), ""
	if sudoPW != "" {
		wire, stdin = "sh -c "+render.Quote(wire), sudoPW+"\n"
	}
	sout, _, _, err := runRemoteInput(ctx, c, wire, stdin)
	if err != nil {
		add("sudo 授权", "fail", "检查 sudo 授权失败：%v", err)
		return out
	}
	sm := markers(sout)
	codes, withPW := map[int]int{}, map[int]int{}
	for key, dst := range map[string]map[int]int{"SUDO": codes, "SUDOT": withPW} {
		for _, l := range sm[key] {
			if f := strings.Fields(l); len(f) == 2 {
				n, _ := strconv.Atoi(f[0])
				dst[n], _ = strconv.Atoi(f[1])
			}
		}
	}
	user := first(m, "USER")
	pwOK := false
	if sudoPW != "" {
		r := parseSudoPassword(sout, user)
		add("sudo 密码", r.status, "%s", r.detail)
		pwOK = r.ok
	}
	policy := parseSudoList(sm["SUDOL"])
	timeStr := execTime.Format("20060102-150405")
	var suggest []string
	for i, ck := range checks {
		name := "sudo 授权：" + ck.step
		code, ok := codes[i]
		if !ok {
			add(name, "fail", "检查 sudo 授权失败：%s", ck.shown)
			continue
		}
		if pwOK {
			if c, ok := withPW[i]; ok && c == 0 {
				add(name, "ok", "允许执行，sudo 需要密码时自动输入：%s", ck.shown)
				continue
			}
			add(name, "fail", "sudoers 不允许执行该命令，需要管理员授权：%s", ck.shown)
		} else {
			state, rule := sudoVerdict(code, sm[fmt.Sprintf("SUDO%dO", i)], policy, ck.runAs)
			if state == sudoOK {
				add(name, "ok", "已免密授权：%s", ck.shown)
				continue
			}
			switch {
			case state == sudoUnknown:
				add(name, "warn", "sudoers 允许执行，但无法确认是否免密（规则写法预检无法判断）：%s", ck.shown)
				continue
			case state == sudoPassword && sudoPW != "":
				add(name, "fail", "需要密码，但 sudo 密码没有通过验证（见上面的「sudo 密码」）：%s", ck.shown)
			case state == sudoPassword:
				add(name, "fail", "sudoers 允许执行，但匹配到的规则 %s 需要密码：%s。可以在「服务器」页面设置 sudo 密码，由 xxdeploy 自动输入", rule, ck.shown)
			case sudoPW != "":
				add(name, "fail", "sudo 密码没有通过验证，该命令也没有免密授权：%s", ck.shown)
			default:
				add(name, "fail", "未授权（执行时会因为需要密码而失败）：%s。可以在「服务器」页面设置 sudo 密码，或按下面的建议配置免密", ck.shown)
			}
		}
		bin := ck.argv[0]
		if !strings.HasPrefix(bin, "/") {
			bin = has[bin]
			if bin == "" {
				bin = userPath[ck.argv[0]]
			}
			if !strings.HasPrefix(bin, "/") {
				bin = "/usr/bin/" + ck.argv[0]
			}
		}
		parts := []string{bin}
		for _, w := range ck.argv[1:] {
			w = strings.ReplaceAll(strings.ReplaceAll(w, timeStr, "*"), execID, "*")
			parts = append(parts, sudoersEscape(w))
		}
		runAs := ck.runAs
		if runAs == "" {
			runAs = "root"
		}
		tag := "NOPASSWD: "
		if pwOK {
			tag = "" // 已经能自动输入密码，只缺授权
		}
		suggest = append(suggest, masker.Mask(fmt.Sprintf("%s ALL=(%s) %s%s", user, runAs, tag, strings.Join(parts, " "))))
	}
	if len(suggest) > 0 {
		note := "（这个文件排在 sudoers 的最后，其中的免密规则优先于 %sudo ALL=(ALL:ALL) ALL 这类需要密码的规则）"
		if pwOK {
			note = "（登录用户的 sudo 密码已经设置，这些规则不需要 NOPASSWD）"
		}
		add("建议的 sudoers 配置", "warn", "请管理员在目标机上执行 sudo visudo -f /etc/sudoers.d/xxdeploy，添加：\n%s\n%s", strings.Join(suggest, "\n"), note)
	}
	return out
}
