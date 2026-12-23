package actions

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"xxdeploy/internal/model"
	"xxdeploy/internal/render"
	"xxdeploy/internal/sshx"
)

// Session 一次执行（发布）中共享的 SSH 会话。没有勾选「独立 SSH 会话」的远程步骤（model.Step.UsesSharedSSH）使用同一个连接；
// 其中的远程命令之间还传递当前目录和环境变量（SharesState）：
//   - 复用同一个 SSH 连接（空闲 sessionIdle 后断开，下次使用时自动重新连接，目录和环境变量不受影响）；
//   - 在这些步骤之间传递当前目录和 export 的环境变量，就像在同一个终端窗口里接着执行。
//
// 做法：每一步仍是单独的远程进程（照常有 timeout 保护、可以停止，exit、set -e 只结束当前步骤）。
// 命令前面先记下登录时的环境变量，再从标准输入读入并执行上一步留下的 cd / export / unset；
// 结束时（EXIT trap）输出当前目录和环境变量，xxdeploy 记下与登录时不同的部分，交给下一步。
// 状态只保存在 xxdeploy 进程内存中（可能含有命令 export 的密码），不写入数据库，也不在服务器上留文件；
// 经标准输入传入，不出现在命令行（ps 看不到）和日志里。
// 不传递：没有 export 的 shell 变量、函数、别名、后台任务、shell 选项（set -e 等）。
type Session struct {
	mu     sync.Mutex
	client *sshx.Client
	caps   map[string]bool
	root   bool
	idle   *time.Timer
	closed bool

	cwd   string            // 为空表示还没有共享步骤记下目录
	env   map[string]string // 与登录时不同（新增或修改）的环境变量
	unset []string          // 登录时有、之后被 unset 的环境变量
}

// sessionIdle 共享连接空闲多久后断开。
var sessionIdle = 10 * time.Minute

// SharesState 步骤是否在共享会话中传递当前目录和环境变量：只有共享会话的远程命令。
// 预置的远程步骤（上传、停止服务、覆盖等）使用共享连接时，每条命令也都从登录时的环境开始：
// 它们只用绝对路径，结果要按工具的输出判断，继承之前步骤 export 的 LANG、PATH 等可能改变输出或执行的程序。
func SharesState(s *model.Step) bool {
	return s != nil && s.Action == model.ActionCustomRemote && s.UsesSharedSSH()
}

// NewSession 创建一次执行的共享会话。
func NewSession() *Session { return &Session{env: map[string]string{}} }

// Close 断开共享连接、丢弃状态（执行结束时调用）。
func (s *Session) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	if s.client != nil {
		s.client.Close()
		s.client = nil
	}
}

// acquire 返回共享连接：还能用就复用，否则重新连接。步骤结束时调用 release。
func (s *Session) acquire(x *Env) (*sshx.Client, map[string]bool, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	if s.client != nil {
		if err := s.client.Ping(5 * time.Second); err == nil {
			x.Info("使用本次发布的共享 SSH 连接：%s", x.Target.Server.Label())
			return s.client, s.caps, s.root, nil
		}
		x.Info("共享 SSH 连接已断开，重新连接（目录和环境变量照常继承）")
		s.client.Close()
		s.client = nil
	}
	c, err := x.dial()
	if err != nil {
		return nil, nil, false, err
	}
	s.client, s.caps, s.root = c, map[string]bool{}, false
	s.root = probe(x, c, s.caps)
	x.Info("这个连接在本次发布中共享：之后的远程步骤都使用它（勾选了「独立 SSH 会话」的步骤除外）")
	return c, s.caps, s.root, nil
}

// release 步骤用完共享连接；空闲 sessionIdle 后断开。
func (s *Session) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.client == nil {
		return
	}
	if s.idle != nil {
		s.idle.Stop()
	}
	c := s.client
	s.idle = time.AfterFunc(sessionIdle, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.client == c {
			c.Close()
			s.client = nil
		}
	})
}

// restoreScript 恢复上一步留下的目录和环境变量的 shell 代码。
func (s *Session) restoreScript() (script string, summary string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b strings.Builder
	var parts []string
	if s.cwd != "" {
		fmt.Fprintf(&b, "cd %s 2>/dev/null || printf '%%s\\n' %s >&2\n", render.Quote(s.cwd),
			render.Quote("xxdeploy: 共享会话中的目录 "+s.cwd+" 已不存在，改在登录目录执行"))
		parts = append(parts, "当前目录 "+s.cwd)
	}
	names := make([]string, 0, len(s.env))
	for k := range s.env {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		fmt.Fprintf(&b, "export %s=%s\n", k, render.Quote(s.env[k]))
	}
	for _, k := range s.unset {
		fmt.Fprintf(&b, "unset %s\n", k)
	}
	if len(names) > 0 {
		parts = append(parts, "环境变量 "+nameList(names))
	}
	if len(s.unset) > 0 {
		parts = append(parts, "已删除的环境变量 "+nameList(s.unset))
	}
	return b.String(), strings.Join(parts, "，")
}

func nameList(names []string) string {
	if len(names) > 12 {
		return strings.Join(names[:12], "、") + fmt.Sprintf(" 等 %d 个", len(names))
	}
	return strings.Join(names, "、")
}

// 不在步骤之间传递的环境变量：由 shell 维护，或每次登录都不同。
var sessionSkipEnv = map[string]bool{"_": true, "PWD": true, "OLDPWD": true, "SHLVL": true}

var envNameOK = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// sessionStep 一个共享步骤的一次远程命令。
type sessionStep struct {
	s    *Session
	mark string
	got  map[string]string // base / cwd / env：结束时输出的十六进制内容
}

func (s *Session) begin() *sessionStep {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return &sessionStep{s: s, mark: "__XXDEPLOY_" + strings.ToUpper(hex.EncodeToString(b)) + "__", got: map[string]string{}}
}

// wrap 在命令前加上恢复与记录状态的代码（POSIX sh），恢复内容经标准输入传入。
func (st *sessionStep) wrap(cmd string, stdin io.Reader) (string, io.Reader, string) {
	restore, summary := st.s.restoreScript()
	m := st.mark
	prelude := `__xxdeploy_env() { LC_ALL=C awk 'BEGIN { for (k in ENVIRON) printf "%s=%s\001", k, ENVIRON[k] }' | od -An -v -tx1 | tr -d ' \n'; }
__xxdeploy_base=$(__xxdeploy_env)
__xxdeploy_s=; while IFS= read -r __xxdeploy_l; do [ "$__xxdeploy_l" = ` + m + ` ] && break; __xxdeploy_s="$__xxdeploy_s$__xxdeploy_l
"; done; eval "$__xxdeploy_s"; unset __xxdeploy_s __xxdeploy_l
trap '__xxdeploy_rc=$?; printf "\n%s base %s\n%s cwd %s\n%s env %s\n" ` + m + ` "$__xxdeploy_base" ` + m + ` "$(pwd | od -An -v -tx1 | tr -d " \n")" ` + m + ` "$(__xxdeploy_env)"; exit $__xxdeploy_rc' EXIT
`
	in := io.Reader(strings.NewReader(restore + m + "\n"))
	if stdin != nil {
		in = io.MultiReader(in, stdin)
	}
	return prelude + cmd, in, summary
}

// filter 从标准输出中取出状态行（不写入日志）。命令输出最后没有换行时，状态前补的换行会多出一个空行，一并去掉。
func (st *sessionStep) filter(next func(string)) func(string) {
	held := 0
	prefix := st.mark + " "
	return func(line string) {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			held = 0
			if k, v, ok := strings.Cut(rest, " "); ok {
				st.got[k] = v
			} else {
				st.got[rest] = ""
			}
			return
		}
		for ; held > 0; held-- {
			next("")
		}
		if line == "" {
			held++ // 空行等下一行到来再显示，紧跟着状态行时丢弃
			return
		}
		next(line)
	}
}

// finish 用命令结束时输出的状态更新共享会话，返回要写入日志的说明。
func (st *sessionStep) finish() (info, warn string) {
	base, okB := decodeEnv(st.got["base"])
	end, okE := decodeEnv(st.got["env"])
	cwdHex, okC := st.got["cwd"]
	if !okC {
		return "", "没有取到这一步结束时的目录和环境变量（命令被停止、超时，或用 exec、trap EXIT 替换了 shell），共享会话保持之前的状态"
	}
	cwd, _ := hex.DecodeString(cwdHex)
	s := st.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := strings.TrimRight(string(cwd), "\n"); strings.HasPrefix(p, "/") {
		s.cwd = p
	}
	if !okB || !okE {
		return "", "目标机缺少 awk 或 od，共享会话只传递当前目录，不传递环境变量"
	}
	env := map[string]string{}
	var unset []string
	for k, v := range end {
		if sessionSkipEnv[k] || !envNameOK.MatchString(k) {
			continue
		}
		if old, ok := base[k]; !ok || old != v {
			env[k] = v
		}
	}
	for k := range base {
		if _, ok := end[k]; !ok && !sessionSkipEnv[k] && envNameOK.MatchString(k) {
			unset = append(unset, k)
		}
	}
	sort.Strings(unset)
	s.env, s.unset = env, unset
	names := make([]string, 0, len(env))
	for k := range env {
		names = append(names, k)
	}
	sort.Strings(names)
	info = "共享会话：之后的共享步骤从目录 " + s.cwd + " 开始"
	if len(names) > 0 {
		info += "，继承环境变量 " + nameList(names)
	}
	if len(unset) > 0 {
		info += "，不再有环境变量 " + nameList(unset)
	}
	return info, ""
}

// decodeEnv 解析 awk 输出的 “名称=值\001…”（十六进制）。环境变量至少会有 PATH、HOME，取不到任何变量视为失败。
func decodeEnv(h string) (map[string]string, bool) {
	raw, err := hex.DecodeString(h)
	if err != nil || len(raw) == 0 {
		return nil, false
	}
	m := map[string]string{}
	for _, kv := range bytes.Split(raw, []byte{1}) {
		if k, v, ok := strings.Cut(string(kv), "="); ok && k != "" {
			m[k] = v
		}
	}
	return m, len(m) > 0
}
