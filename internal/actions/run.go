package actions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"

	"xxdeploy/internal/model"
	"xxdeploy/internal/proc"
	"xxdeploy/internal/render"
	"xxdeploy/internal/sshx"
)

// Logger 步骤日志（由执行引擎实现：脱敏、落盘、实时推送）。
type Logger interface {
	Emit(stream, text string)
	Mask(s string) string
}

// Target 步骤使用的目标服务器。
type Target struct {
	Server     *model.Server
	Secrets    model.ServerSecrets
	HostKey    string // 当前信任的主机公钥（取自服务器管理中的最新配置）
	KnownHosts []string
	Timeout    time.Duration
}

// Env 一次步骤执行的上下文。
type Env struct {
	Ctx        context.Context
	Step       *model.Step
	Action     *Action
	V          *Values
	Res        *render.Resolver
	Log        Logger
	Target     *Target
	Repo       *RepoTarget // 选择了代码仓库的步骤（拉取代码）
	Keep       []string
	ExecID     string
	ExecTime   time.Time
	SetVersion func(string)
	// Shared 本次执行的共享 SSH 会话；只给没有勾选「独立 SSH 会话」的远程命令步骤设置。
	Shared *Session

	client     *sshx.Client
	sharedConn bool // client 来自 Shared，步骤结束时不关闭
	caps       map[string]bool
	root       bool
	connErr    error
}

// Close 关闭本步骤建立的 SSH 连接（共享连接留给之后的步骤）。
func (x *Env) Close() {
	if x.client != nil {
		if x.sharedConn {
			x.Shared.release()
		} else {
			x.client.Close()
		}
		x.client = nil
	}
}

func (x *Env) emit(kind, text string) {
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		x.Log.Emit(kind, line)
	}
}

// Info 步骤说明（准备、开始、进度）。
func (x *Env) Info(format string, a ...any) { x.emit(model.LogInfo, fmt.Sprintf(format, a...)) }

// OK 成功结论。
func (x *Env) OK(format string, a ...any) { x.emit(model.LogOK, fmt.Sprintf(format, a...)) }

// Warn 警告。
func (x *Env) Warn(format string, a ...any) { x.emit(model.LogWarn, fmt.Sprintf(format, a...)) }

// FailLine 失败细节。
func (x *Env) FailLine(format string, a ...any) { x.emit(model.LogFail, fmt.Sprintf(format, a...)) }

// Sys 执行的命令。
func (x *Env) Sys(format string, a ...any) { x.emit(model.LogSys, fmt.Sprintf(format, a...)) }

// Out 输出数据行（例如文件清单）。
func (x *Env) Out(format string, a ...any) { x.emit(model.LogOut, fmt.Sprintf(format, a...)) }

// Cancelled 用户取消或超时。
func (x *Env) Cancelled() bool { return x.Ctx.Err() != nil }

// TimeoutLeft 距步骤超时的剩余秒数。
func (x *Env) TimeoutLeft() int {
	if dl, ok := x.Ctx.Deadline(); ok {
		if n := int(time.Until(dl).Seconds()) + 1; n > 0 {
			return n
		}
		return 1
	}
	return 3600
}

// Sleep 可被取消的等待。
func (x *Env) Sleep(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-x.Ctx.Done():
		return false
	}
}

// ---------- 输出按行切分 ----------

// decodeLine 优先按 UTF-8 解析；非法 UTF-8 时回退 GBK（中文 Windows 命令行输出）。
func decodeLine(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	if s, err := simplifiedchinese.GBK.NewDecoder().Bytes(b); err == nil && utf8.Valid(s) {
		return string(s)
	}
	return strings.ToValidUTF8(string(b), "\uFFFD")
}

const maxLineBytes = 32 * 1024

// lineWriter 把字节流切分为行；\n、\r\n、\r 都视为换行。
type lineWriter struct {
	mu        sync.Mutex
	fn        func(string)
	buf       []byte
	pendingCR bool
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	if w.pendingCR {
		w.pendingCR = false
		if len(p) > 0 && p[0] == '\n' {
			p = p[1:]
		}
	}
	for len(p) > 0 {
		i := bytes.IndexAny(p, "\r\n")
		if i < 0 {
			w.buf = append(w.buf, p...)
			for len(w.buf) >= maxLineBytes {
				cut := maxLineBytes
				for cut > maxLineBytes-4 && !utf8.RuneStart(w.buf[cut]) {
					cut--
				}
				w.fn(decodeLine(w.buf[:cut]))
				w.buf = append(w.buf[:0], w.buf[cut:]...)
			}
			break
		}
		w.buf = append(w.buf, p[:i]...)
		w.fn(decodeLine(w.buf))
		w.buf = w.buf[:0]
		if p[i] == '\r' {
			if i+1 < len(p) {
				if p[i+1] == '\n' {
					i++
				}
			} else {
				w.pendingCR = true
			}
		}
		p = p[i+1:]
	}
	return n, nil
}

func (w *lineWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.fn(decodeLine(w.buf))
		w.buf = w.buf[:0]
	}
}

// ---------- 进程结果 ----------

// Proc 命令执行结果。
type Proc struct {
	Code   int
	Err    error // 无法启动、连接中断、超时或取消
	Out    []string
	ErrOut []string
	// SudoAuto 远程命令中的 sudo 由 xxdeploy 自动输入密码（服务器配置了 sudo 密码）。
	SudoAuto bool
}

// OK 退出码为 0。
func (p Proc) OK() bool { return p.Err == nil && p.Code == 0 }

// Text 合并的标准输出。
func (p Proc) Text() string { return strings.TrimSpace(strings.Join(p.Out, "\n")) }

// ErrText 合并的标准错误（最多最后 n 行）。
func (p Proc) ErrText(n int) string {
	lines := p.ErrOut
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// RunOpts 命令执行选项。
type RunOpts struct {
	Dir     string
	Env     []string
	Stdin   io.Reader
	Capture bool   // 捕获输出用于解析
	Quiet   bool   // 显示命令，但输出不写入日志
	Silent  bool   // 不显示命令，输出也不写入日志
	Note    string // 显示在命令后的说明
	// NoTimeout 远程命令不使用 timeout 包装。
	NoTimeout bool
	// Tap 逐行查看输出（已脱敏），不额外缓存。
	Tap func(stream, line string)
	// ErrAsOut 标准错误按普通输出显示（git 把进度和提示写到标准错误），仍单独捕获用于判断错误原因。
	ErrAsOut bool
}

func (x *Env) sinks(o RunOpts, res *Proc, mu *sync.Mutex) (*lineWriter, *lineWriter) {
	mk := func(stream string, dst *[]string) *lineWriter {
		shown := stream
		if o.ErrAsOut {
			shown = model.LogOut
		}
		return &lineWriter{fn: func(line string) {
			if !o.Quiet && !o.Silent {
				x.Log.Emit(shown, line)
			}
			if o.Capture || o.Tap != nil {
				masked := x.Log.Mask(line)
				mu.Lock()
				if o.Capture {
					*dst = append(*dst, masked)
				}
				if o.Tap != nil {
					o.Tap(stream, masked)
				}
				mu.Unlock()
			}
		}}
	}
	return mk(model.LogOut, &res.Out), mk(model.LogErr, &res.ErrOut)
}

func displayArgv(argv []Pair, masked bool) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		s := a.Real
		if masked {
			s = a.Masked
		}
		parts[i] = render.DisplayArg(s)
	}
	return strings.Join(parts, " ")
}

// Local 在本机执行命令（不经过 shell），输出实时写入日志。
func (x *Env) Local(argv []Pair, o RunOpts) Proc {
	var res Proc
	if !o.Silent {
		line := "[本机] $ " + displayArgv(argv, true)
		if o.Dir != "" {
			line += "    （工作目录 " + o.Dir + "）"
		}
		if o.Note != "" {
			line += "    # " + o.Note
		}
		x.Sys("%s", line)
	}
	if x.Cancelled() {
		res.Code, res.Err = -1, x.Ctx.Err()
		return res
	}
	args := make([]string, len(argv)-1)
	for i, a := range argv[1:] {
		args[i] = a.Real
	}
	c := exec.CommandContext(x.Ctx, argv[0].Real, args...)
	c.Dir = o.Dir
	c.Env = append(os.Environ(), o.Env...)
	if o.Dir != "" {
		// 与工作目录保持一致：部分脚本与工具读取 $PWD 而不是实际的当前目录
		c.Env = append(c.Env, "PWD="+o.Dir)
	}
	c.Stdin = o.Stdin
	var mu sync.Mutex
	stdout, stderr := x.sinks(o, &res, &mu)
	c.Stdout, c.Stderr = stdout, stderr
	proc.Prepare(c)
	err := c.Run()
	stdout.Flush()
	stderr.Flush()
	res.Code = -1
	if c.ProcessState != nil {
		res.Code = c.ProcessState.ExitCode()
	}
	switch {
	case x.Cancelled():
		res.Err = x.Ctx.Err()
	case c.ProcessState == nil:
		if errors.Is(err, exec.ErrNotFound) {
			res.Err = fmt.Errorf("本机找不到命令 %s，请确认已安装并在 PATH 中", argv[0].Real)
		} else {
			res.Err = fmt.Errorf("无法启动 %s：%v", argv[0].Real, err)
		}
	case res.Code < 0:
		res.Err = errors.New("进程被信号终止")
	}
	return res
}

// ---------- 远程 ----------

// TargetLabel 目标服务器的展示名称。
func (x *Env) TargetLabel() string {
	if x.Target == nil || x.Target.Server == nil {
		return "（未选择服务器）"
	}
	return x.Target.Server.Label()
}

func authLabel(t string) string {
	switch t {
	case model.AuthPassword:
		return "密码登录"
	case model.AuthKey:
		return "私钥登录"
	default:
		return "本机 SSH 密钥登录"
	}
}

// Conn 建立（或复用本步骤内的）SSH 连接。
func (x *Env) Conn() (*sshx.Client, error) {
	if x.client != nil {
		return x.client, nil
	}
	if x.connErr != nil {
		return nil, x.connErr
	}
	if x.Target == nil || x.Target.Server == nil {
		x.connErr = errors.New("流程未选择目标服务器")
		return nil, x.connErr
	}
	if x.Shared != nil {
		c, caps, root, err := x.Shared.acquire(x)
		if err != nil {
			x.connErr = err
			return nil, err
		}
		x.client, x.caps, x.root, x.sharedConn = c, caps, root, true
		return c, nil
	}
	c, err := x.dial()
	if err != nil {
		x.connErr = err
		return nil, err
	}
	x.client, x.caps = c, map[string]bool{}
	x.root = probe(x, c, x.caps)
	return c, nil
}

// dial 建立一个新的 SSH 连接。
func (x *Env) dial() (*sshx.Client, error) {
	s := x.Target.Server
	x.Info("连接服务器 %s，%s……", s.Label(), authLabel(s.AuthType))
	start := time.Now()
	c, err := sshx.Dial(x.Ctx, sshx.Config{
		Host: s.Host, Port: s.Port, User: s.User,
		Auth: sshx.Auth{
			Type: s.AuthType, Password: x.Target.Secrets.Password, KeyPath: s.KeyPath,
			KeyContent: x.Target.Secrets.KeyContent, Passphrase: x.Target.Secrets.Passphrase,
		},
		TrustedKey: x.Target.HostKey,
		KnownHosts: x.Target.KnownHosts,
		Timeout:    x.Target.Timeout,
	})
	if err != nil {
		return nil, err
	}
	fp, _, _ := c.HostKey()
	x.Info("已连接，耗时 %dms（主机指纹 %s 已校验）", time.Since(start).Milliseconds(), fp)
	return c, nil
}

// probe 一次性探测目标机上可用的命令，返回登录用户是否为 root。
func probe(x *Env, c *sshx.Client, caps map[string]bool) bool {
	var out bytes.Buffer
	_, _ = c.Run(x.Ctx, `for c in timeout rsync sha256sum cmp tar systemctl journalctl curl; do command -v "$c" >/dev/null 2>&1 && echo "$c"; done; echo "uid=$(id -u)"`,
		sshx.RunOptions{Stdout: &out})
	root := false
	for _, l := range strings.Split(out.String(), "\n") {
		l = strings.TrimSpace(l)
		if l == "uid=0" {
			root = true
		} else if l != "" {
			caps[l] = true
		}
	}
	return root
}

// Has 目标机是否有该命令（需先建立连接）。
func (x *Env) Has(cmd string) bool {
	if _, err := x.Conn(); err != nil {
		return false
	}
	return x.caps[cmd]
}

// Sudo 需要 root 权限的命令前缀（登录用户为 root 时为空）。
func (x *Env) Sudo() string {
	if _, err := x.Conn(); err == nil && x.root {
		return ""
	}
	return "sudo -n "
}

// Remote 在目标服务器执行命令（POSIX sh），输出实时写入日志。
func (x *Env) Remote(cmd Pair, o RunOpts) Proc {
	var res Proc
	c, err := x.Conn()
	if err != nil {
		res.Code, res.Err = -1, err
		return res
	}
	wire, stdin, note := cmd.Real, o.Stdin, o.Note
	var shared *sessionStep
	if x.Shared != nil && SharesState(x.Step) {
		// 共享 SSH 会话：恢复上一个共享步骤留下的目录和环境变量，结束时记下新的状态（见 session.go）
		shared = x.Shared.begin()
		var carried string
		wire, stdin, carried = shared.wrap(wire, stdin)
		if carried != "" {
			x.Info("继承共享会话：%s", carried)
		}
		if note != "" {
			note += "；"
		}
		note += "共享 SSH 会话"
	}
	if pw := x.Target.SudoPassword(); pw != "" && !x.root && usesSudo(cmd.Real) {
		// 服务器配置了 sudo 密码：sudo 需要密码时自动输入（见 sudopass.go）
		wire, stdin = withSudoPassword(wire, pw, stdin)
		res.SudoAuto = true
		if note != "" {
			note += "；"
		}
		note += "sudo 需要密码时自动输入"
	}
	if !o.Silent {
		line := "[" + x.Target.Server.Name + "] $ " + cmd.Masked
		if note != "" {
			line += "    # " + note
		}
		x.Sys("%s", line)
	}
	switch {
	case !o.NoTimeout && x.caps["timeout"]:
		wire = fmt.Sprintf("timeout -k 10 %d sh -c %s", x.TimeoutLeft(), render.Quote(wire))
	case res.SudoAuto || shared != nil:
		wire = "sh -c " + render.Quote(wire) // 加上的代码是 POSIX sh 语法，不交给登录 shell（可能是 fish 等）
	}
	var mu sync.Mutex
	stdout, stderr := x.sinks(o, &res, &mu)
	if shared != nil {
		stdout.fn = shared.filter(stdout.fn)
	}
	code, err := c.Run(x.Ctx, wire, sshx.RunOptions{Stdin: stdin, Stdout: stdout, Stderr: stderr})
	stdout.Flush()
	stderr.Flush()
	res.Code, res.Err = code, err
	if shared != nil {
		if info, warn := shared.finish(); warn != "" {
			x.Warn("%s", warn)
		} else if info != "" {
			x.Info("%s", info)
		}
	}
	if err == nil && code == 124 && !o.NoTimeout && x.caps["timeout"] {
		res.Err = errors.New("远程命令超时，已被 timeout 终止")
	}
	return res
}

// Sh 用 Pair 参数构造 shell 命令：每个参数都按 POSIX 规则转义。
// format 中的字面 % 需写成 %%。
func Sh(format string, args ...Pair) Pair {
	ra := make([]any, len(args))
	ma := make([]any, len(args))
	for i, a := range args {
		ra[i] = render.Quote(a.Real)
		ma[i] = render.Quote(a.Masked)
	}
	return Pair{fmt.Sprintf(format, ra...), fmt.Sprintf(format, ma...)}
}

// procFailure 统一描述命令失败（含超时、取消、连接问题）。
func procFailure(what string, p Proc) Result {
	if p.Err != nil {
		return Failed("%s：%v", what, p.Err)
	}
	msg := fmt.Sprintf("%s（退出码 %d）", what, p.Code)
	if hint := remoteHint(p); hint != "" {
		msg += "：" + hint
	} else if e := lastLine(p.ErrOut); e != "" {
		msg += "：" + e
	}
	return Failed("%s", msg).WithCode(p.Code)
}

func lastLine(lines []string) string {
	for i := len(lines) - 1; i >= 0; i-- {
		if s := strings.TrimSpace(lines[i]); s != "" {
			return s
		}
	}
	return ""
}

// remoteHint 根据常见错误输出给出中文说明。
func remoteHint(p Proc) string {
	text := strings.Join(p.ErrOut, "\n") + "\n" + strings.Join(p.Out, "\n")
	has := func(subs ...string) bool {
		for _, s := range subs {
			if strings.Contains(text, s) {
				return true
			}
		}
		return false
	}
	switch {
	case has("is not in the sudoers file", "may not run sudo"):
		return "登录用户没有 sudo 权限，需要管理员在目标机 sudoers 中授权（可点击「预检」查看建议配置）"
	case has("is not allowed to execute"):
		return "sudoers 中没有授权该命令（命令和参数必须与授权完全一致，可点击「预检」查看建议配置）"
	case has("incorrect password attempt", "Authentication failed, try again", sudoAutoFailed):
		return "sudo 密码不正确：请在「服务器」页面修改 sudo 密码（每个步骤只尝试一次，避免账号被锁定）"
	case p.SudoAuto && has("a password is required", "a terminal is required", "no tty present", "interaction required"):
		return "已自动输入 sudo 密码，但 sudo 仍要求输入：只有步骤命令里直接写的 sudo 能自动输入密码（脚本、sh -c、xargs 中调用的不行），" +
			"或者服务器设置了每次 sudo 都要输入密码（timestamp_timeout=0）"
	case has("a password is required", "a terminal is required", "no tty present", "interaction required"):
		return "sudo 需要输入密码。请在「服务器」页面设置 sudo 密码，由 xxdeploy 自动输入；" +
			"或在目标机 sudoers 中为登录用户免密授权该命令（可在流程编辑页点击「预检」查看建议的 sudoers 配置）"
	case has("No space left on device"):
		return "目标机磁盘空间不足"
	case has("Permission denied"):
		return "权限不足：" + lastLine(p.ErrOut)
	case has("command not found", ": not found"):
		return "目标机缺少命令：" + lastLine(p.ErrOut)
	case has("Interactive authentication required", "Access denied"):
		return "当前用户无权执行该操作（需要 sudo 授权）"
	}
	return ""
}
