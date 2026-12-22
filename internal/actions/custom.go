package actions

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strings"

	"xxdeploy/internal/model"
	"xxdeploy/internal/render"
)

var customLocal = &Action{
	ID: model.ActionCustomLocal, Name: "本地命令", Title: "本地命令", Kind: model.KindLocal, Custom: true,
	Summary: "在本机执行任意命令（直接启动进程，不经过 shell）",
	Behavior: []string{
		"执行：按参数模板启动进程，实时显示输出",
		"判断：退出码在「成功退出码」中视为成功（默认 0）",
	},
	Params: []Param{
		{Key: "file", Label: "命令", Type: TPath, Required: true, Placeholder: "如 npm、java，或可执行文件完整路径",
			Help: "需要管道、&& 等 shell 语法时，命令填 sh（Windows 填 cmd），参数填 -c \"…\"（Windows 为 /c …）"},
		{Key: "args", Label: "参数", Type: TTextarea, Placeholder: "如 run build", Help: "按空白切分参数，含空格的参数用引号包起来；先切分再替换变量"},
		{Key: "workDir", Label: "工作目录", Type: TPath, Placeholder: "可选"},
		{Key: "env", Label: "环境变量", Type: TTextarea, Placeholder: "每行一个，如 NODE_ENV=production"},
	},
	Timeout: 0,
	check: func(c *Check) {
		if _, err := splitArgs(c.V.Raw("args"), c.Res); err != nil {
			c.Error("params.args", "的参数格式错误：%v", err)
		}
		for _, l := range c.V.Lines("env") {
			if k, _, ok := strings.Cut(l, "="); !ok || !envNameRe.MatchString(strings.TrimSpace(k)) {
				c.Error("params.env", "的环境变量 %q 格式应为 名称=值", l)
			}
		}
		if c.LookPath {
			if f := c.V.Get("file"); f != "" {
				if _, err := exec.LookPath(f); err != nil {
					c.Error("params.file", "的命令 %s 不存在（PATH 中找不到或文件不存在）", f)
				}
			}
			if d := c.V.Get("workDir"); d != "" && !isDir(d) {
				c.Warn("params.workDir", "的工作目录 %s 不存在", d)
			}
		}
	},
	plan: func(p *Plan) {
		args, _ := splitArgs(p.V.Raw("args"), p.Res)
		p.Local(append([]Pair{p.V.Pair("file")}, args...), dirNote(p.V.Masked("workDir")))
	},
	run: runCustomLocal,
}

var customRemote = &Action{
	ID: model.ActionCustomRemote, Name: "远程命令", Title: "远程命令", Kind: model.KindRemote, Custom: true,
	Summary: "在目标服务器上执行任意 shell 命令（POSIX sh）",
	Behavior: []string{
		"执行：通过 SSH 在服务器上执行，实时显示输出；变量自动按 shell 规则转义",
		"默认用 timeout 包装，超时或连接中断后远程进程也会结束",
		"判断：退出码在「成功退出码」中视为成功（默认 0）",
	},
	Params: []Param{
		{Key: "command", Label: "远程命令", Type: TTextarea, Required: true, Shell: true, Placeholder: "如 df -h /var/www",
			Help: "变量会自动转义；需要原样插入时写 {{Name|raw}}。sudo 写成 sudo -n，需要密码时立即失败而不是等待；服务器设置了 sudo 密码时由 xxdeploy 自动输入。「预检」会检查命令是否存在、sudo 能否执行"},
		{Key: "workDir", Label: "远程工作目录", Type: TPath, Remote: true, Placeholder: "可选，执行前 cd 到该目录"},
		{Key: "remoteTimeout", Label: "远程 timeout 保护", Type: TBool, Default: "true", Advanced: true, Help: "目标机没有 timeout 命令时请关闭"},
	},
	Timeout: 0,
	check: func(c *Check) {
		cmd := c.V.Get("command")
		// 服务器设置了 sudo 密码时，xxdeploy 会给 sudo 加上 -n（见 sudopass.go），不需要提示
		if srv := c.Res.Server(); srv == nil || srv.SudoMode == model.SudoNoPassword {
			for _, m := range sudoRe.FindAllString(cmd, -1) {
				if !sudoHasN(m) {
					c.Warn("params.command", "使用了 sudo 但没有加 -n，需要密码时会失败而不是等待（建议写成 sudo -n）")
					break
				}
			}
		}
		for _, t := range dangerousRm(cmd) {
			c.Error("params.command", "包含危险删除：rm -rf %s", t)
		}
		if svcControlRe.MatchString(cmd) && !c.Step.Confirm {
			c.Warn("confirm", "会停止或启动服务，建议开启「执行前确认」")
		}
		for _, ref := range render.Refs(c.V.Raw("command")) {
			if real, _, err := c.Res.Lookup(ref.Name); err == nil && real == "" && ref.Filter != "raw" {
				c.Error("params.command", "引用的变量 %s 为空。远程命令中引用空变量可能导致误操作（例如把文件覆盖到 /）", ref.Name)
			}
		}
	},
	plan: func(p *Plan) {
		note := ""
		if p.V.step != nil && p.V.step.SharedSession {
			note = "共享 SSH 会话：继承之前共享步骤的目录和环境变量"
		}
		p.Remote(remoteCustomCmd(p.V), note)
	},
	run: runCustomRemote,
}

var (
	envNameRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	sudoRe       = regexp.MustCompile(`(^|[\s;&|(])sudo(\s+[^\s;&|]+)*`)
	svcControlRe = regexp.MustCompile(`systemctl\s+(stop|start|restart)\b`)
)

func dirNote(d string) string {
	if d == "" {
		return ""
	}
	return "工作目录 " + d
}

func sudoHasN(m string) bool {
	fields := strings.Fields(strings.TrimLeft(m, " \t;&|("))
	for _, f := range fields[1:] {
		if !strings.HasPrefix(f, "-") {
			break
		}
		if f == "-n" || f == "--non-interactive" || (len(f) > 1 && f[1] != '-' && strings.Contains(f, "n")) {
			return true
		}
	}
	return false
}

func remoteCustomCmd(v *Values) Pair {
	cmd := v.Pair("command")
	if d := v.Pair("workDir"); d.Real != "" {
		return Pair{"cd " + render.Quote(d.Real) + " && " + cmd.Real, "cd " + render.Quote(d.Masked) + " && " + cmd.Masked}
	}
	return cmd
}

// judge 按成功退出码判断，并在输出中提取版本标识。
func judge(x *Env, r Proc, what string, version func() string) Result {
	if r.Err != nil {
		return Failed("%s失败：%v", what, r.Err)
	}
	if !x.Step.IsOK(r.Code) {
		msg := fmt.Sprintf("%s失败：退出码 %d", what, r.Code)
		if len(x.Step.SuccessCodes) > 0 {
			msg += fmt.Sprintf("（期望 %v）", x.Step.OKCodes())
		}
		if hint := remoteHint(r); hint != "" {
			msg += "；" + hint
		} else if l := lastLine(r.ErrOut); l != "" {
			msg += "；" + l
		}
		return Failed("%s", msg).WithCode(r.Code)
	}
	if v := version(); v != "" {
		x.SetVersion(v)
		return Done("%s成功（退出码 %d），版本标识 %s", what, r.Code, v).WithCode(r.Code)
	}
	return Done("%s成功（退出码 %d）", what, r.Code).WithCode(r.Code)
}

// versionTap 用步骤的版本提取正则扫描输出。
func versionTap(step *model.Step) (func(string, string), func() string) {
	if step.VersionPattern == "" {
		return nil, func() string { return "" }
	}
	re, err := regexp.Compile(step.VersionPattern)
	if err != nil {
		return nil, func() string { return "" }
	}
	found := ""
	return func(stream, line string) {
			if m := re.FindStringSubmatch(line); m != nil {
				if len(m) > 1 {
					found = m[1]
				} else {
					found = m[0]
				}
			}
		}, func() string {
			return found
		}
}

func runCustomLocal(x *Env) Result {
	args, err := splitArgs(x.V.Raw("args"), x.Res)
	if err != nil {
		return Failed("参数格式错误：%v", err)
	}
	var env []string
	for _, l := range x.V.Lines("env") {
		env = append(env, l)
	}
	dir := x.V.Get("workDir")
	if dir != "" {
		if _, err := os.Stat(dir); err != nil {
			return Failed("工作目录不存在：%s", dir)
		}
	}
	tap, version := versionTap(x.Step)
	r := x.Local(append([]Pair{x.V.Pair("file")}, args...), RunOpts{Dir: dir, Env: env, Tap: tap, Capture: true})
	return judge(x, r, "命令执行", version)
}

func runCustomRemote(x *Env) Result {
	tap, version := versionTap(x.Step)
	r := x.Remote(remoteCustomCmd(x.V), RunOpts{Tap: tap, Capture: true, NoTimeout: !x.V.Bool("remoteTimeout")})
	return judge(x, r, "远程命令执行", version)
}

// dangerousRm 找出 rm -r 指向根目录或一级目录的情况。
func dangerousRm(cmd string) []string {
	var out []string
	tokens := shellTokens(cmd)
	for i := 0; i < len(tokens); i++ {
		if tokens[i] != "rm" {
			continue
		}
		recursive := false
		var targets []string
		for j := i + 1; j < len(tokens); j++ {
			t := tokens[j]
			if t == ";" || t == "&&" || t == "||" || t == "|" || t == "&" {
				break
			}
			if strings.HasPrefix(t, "-") && t != "-" {
				if strings.ContainsAny(t, "rR") {
					recursive = true
				}
				continue
			}
			targets = append(targets, t)
		}
		if !recursive {
			continue
		}
		for _, t := range targets {
			if t == "" || strings.Contains(t, "*") && path.Dir(path.Clean(t)) == "/" {
				out = append(out, fmt.Sprintf("%q", t))
				continue
			}
			clean := path.Clean(t)
			if clean == "/" || clean == "." || clean == ".." || clean == "~" ||
				(strings.HasPrefix(clean, "/") && strings.Count(clean, "/") == 1) {
				out = append(out, t)
			}
		}
	}
	return out
}

// shellTokens 粗略切分 shell 命令（处理引号与常见分隔符），仅用于安全检查。
func shellTokens(s string) []string {
	var out []string
	var cur strings.Builder
	inWord := false
	var quote byte
	flush := func() {
		if inWord {
			out = append(out, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			} else {
				cur.WriteByte(ch)
			}
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
			inWord = true
		case ' ', '\t', '\n':
			flush()
		case ';', '|', '&', '(', ')':
			flush()
			op := string(ch)
			if i+1 < len(s) && (s[i+1] == '&' || s[i+1] == '|') && ch != ';' {
				op += string(s[i+1])
				i++
			}
			out = append(out, op)
		default:
			cur.WriteByte(ch)
			inWord = true
		}
	}
	flush()
	return out
}
