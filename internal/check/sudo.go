package check

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// 判断一条命令经 sudo -n 执行时是否需要密码。
//
// sudo -l <命令> 只检查 sudoers 是否允许执行，不管匹配到的规则有没有 NOPASSWD：
// 用户在 sudo 组（%sudo ALL=(ALL:ALL) ALL，需要密码）里又有别的免密规则时，任何命令都显示“允许”，
// 实际执行 sudo -n 却会因为需要密码而失败。所以预检执行 sudo -n -l -l <命令>：
//   - sudo 1.9.15 起会列出匹配到的规则，Options 含 !authenticate 即免密；
//   - 更早的版本只输出命令的完整路径，再对照 sudo -n -l -l 列出的全部规则判断（后面的规则优先，与 sudo 相同）。

// sudoPasswordScript 用标准输入第一行的密码验证 sudo（与执行时相同：sudo -S -v），输出
// __SPB__、sudo 的提示与错误、__SPX__ <退出码>，以及 __SPT__ ok|no（之后的 sudo -n 能否用上这次验证）。
// 同一个 shell 之后直接执行的 sudo -n 可以使用这次验证留下的凭据缓存（见 actions/sudopass.go）。
const sudoPasswordScript = `IFS= read -r __p || __p=
if ! command -v sudo >/dev/null 2>&1; then echo "__SPX__ nosudo"; else
echo "__SPB__"
if sudo -p '' -V >/dev/null 2>&1; then printf '%s\n' "$__p" | LC_ALL=C sudo -S -p '' -v 2>&1; else printf '%s\n' "$__p" | LC_ALL=C sudo -S -v 2>&1; fi
__s=$?; __p=; echo; echo "__SPX__ $__s"
if LC_ALL=C sudo -n -v >/dev/null 2>&1; then echo "__SPT__ ok"; else echo "__SPT__ no"; fi
fi
`

// sudoPWResult sudo 密码的验证结果。
type sudoPWResult struct {
	ok     bool // 密码通过验证，之后的 sudo -n 可以执行
	status string
	detail string
}

// parseSudoPassword 解析 sudoPasswordScript 的输出。
func parseSudoPassword(out, user string) sudoPWResult {
	var msgs []string
	code, cached, in := "", false, false
	for _, l := range strings.Split(out, "\n") {
		t := strings.TrimSpace(l)
		switch {
		case t == "__SPB__":
			in = true
		case strings.HasPrefix(t, "__SPX__"):
			in, code = false, strings.TrimSpace(strings.TrimPrefix(t, "__SPX__"))
		case strings.HasPrefix(t, "__SPT__"):
			cached = strings.TrimSpace(strings.TrimPrefix(t, "__SPT__")) == "ok"
		case in:
			// sudo-rs 0.2 不支持 -p，提示语会和错误输出在同一行
			if t = strings.TrimSpace(strings.TrimPrefix(t, "[sudo: authenticate] Password:")); t != "" {
				msgs = append(msgs, t)
			}
		}
	}
	text := strings.Join(msgs, "\n")
	has := func(subs ...string) bool {
		for _, s := range subs {
			if strings.Contains(text, s) {
				return true
			}
		}
		return false
	}
	switch {
	case code == "nosudo":
		return sudoPWResult{status: "fail", detail: "目标机没有 sudo 命令"}
	case cached:
		return sudoPWResult{ok: true, status: "ok", detail: "sudo 密码正确：sudo 需要密码时由 xxdeploy 自动输入"}
	case has("may not run sudo", "is not in the sudoers file"):
		return sudoPWResult{status: "fail", detail: fmt.Sprintf("用户 %s 没有 sudo 权限，需要管理员在 sudoers 中授权：%s", user, text)}
	case has("incorrect password", "Authentication failed", "incorrect authentication"):
		return sudoPWResult{status: "fail", detail: "sudo 密码不正确，请修改服务器配置中的 sudo 密码（" + msgs[len(msgs)-1] + "）"}
	case code == "0":
		return sudoPWResult{status: "fail", detail: "sudo 密码验证通过，但服务器要求每次 sudo 都输入密码（sudoers 中 timestamp_timeout=0），xxdeploy 无法自动输入"}
	case text == "":
		return sudoPWResult{status: "fail", detail: "sudo 密码验证失败（退出码 " + code + "）"}
	}
	return sudoPWResult{status: "fail", detail: "sudo 密码验证失败：" + text}
}

type sudoState int

const (
	sudoDenied   sudoState = iota // 不允许执行，或者列出权限就需要密码（没有任何免密规则）
	sudoOK                        // 免密
	sudoPassword                  // 允许执行，但匹配到的规则需要密码
	sudoUnknown                   // 允许执行，无法确认是否需要密码
)

// sudoEntry sudo -l -l 输出中的一条规则。
type sudoEntry struct {
	runAs  []string // RunAsUsers
	noAuth bool     // Options 含 !authenticate（NOPASSWD）
	auth   bool     // Options 含 authenticate（PASSWD）
	cmds   []string // Commands，保持 sudoers 中的转义
}

func (e *sudoEntry) String() string {
	cmd := "ALL"
	if len(e.cmds) > 0 {
		cmd = e.cmds[0]
		if len(e.cmds) > 1 {
			cmd += " 等"
		}
	}
	users := "root"
	if len(e.runAs) > 0 {
		users = strings.Join(e.runAs, ", ")
	}
	return "(" + users + ") " + cmd
}

// sudoPolicy sudo -n -l -l 列出的权限。
type sudoPolicy struct {
	entries []*sudoEntry
	noAuth  bool // Defaults 中有 !authenticate
}

func (p *sudoPolicy) free(e *sudoEntry) bool { return e.noAuth || p.noAuth && !e.auth }

// parseSudoList 解析 LC_ALL=C sudo -l -l 的输出（每行已去掉首尾空白）。
func parseSudoList(lines []string) *sudoPolicy {
	p := &sudoPolicy{}
	var cur *sudoEntry
	inCmds, defaults := false, false
	for _, l := range lines {
		switch {
		case l == "":
			continue
		case strings.HasPrefix(l, "Matching Defaults entries"):
			defaults = true
			continue
		case defaults:
			defaults = false
			for _, o := range strings.Split(l, ",") {
				if strings.TrimSpace(o) == "!authenticate" {
					p.noAuth = true
				}
			}
			continue
		case strings.HasPrefix(l, "Sudoers entry"):
			cur = &sudoEntry{}
			p.entries = append(p.entries, cur)
			inCmds = false
			continue
		case cur == nil, strings.HasPrefix(l, "Matched:"):
			continue
		case inCmds:
			cur.cmds = append(cur.cmds, l)
			continue
		}
		key, val, _ := strings.Cut(l, ":")
		val = strings.TrimSpace(val)
		switch key {
		case "RunAsUsers":
			for _, u := range strings.Split(val, ",") {
				cur.runAs = append(cur.runAs, strings.TrimSpace(u))
			}
		case "Options":
			for _, o := range strings.Split(val, ",") {
				switch strings.TrimSpace(o) {
				case "!authenticate":
					cur.noAuth = true
				case "authenticate":
					cur.auth = true
				}
			}
		case "Commands":
			inCmds = true
		}
	}
	return p
}

// sudoVerdict 根据 sudo -n -l -l <命令> 的退出码和输出（每行已去掉首尾空白）判断执行时是否免密。
// rule 为需要密码时匹配到的规则。
func sudoVerdict(code int, out []string, all *sudoPolicy, runAs string) (state sudoState, rule string) {
	if code != 0 {
		return sudoDenied, ""
	}
	if own := parseSudoList(out); len(own.entries) > 0 { // 1.9.15 起：输出就是匹配到的规则
		e := own.entries[len(own.entries)-1]
		if all.free(e) {
			return sudoOK, ""
		}
		return sudoPassword, e.String()
	}
	resolved := ""
	for _, l := range out {
		if l != "" {
			resolved = l
			break
		}
	}
	cmd, args, _ := strings.Cut(resolved, " ")
	if !strings.HasPrefix(cmd, "/") {
		return sudoUnknown, ""
	}
	if runAs == "" {
		runAs = "root"
	}
	last, lastUnknown := -1, -1
	for i, e := range all.entries {
		if !runAsMatch(e.runAs, runAs) {
			continue
		}
		for _, spec := range e.cmds {
			if strings.HasPrefix(spec, "!") {
				continue // 禁止的命令：sudo 已经确认允许执行，这里不会是它
			}
			ok, known := sudoSpecMatch(spec, cmd, args)
			if !known {
				lastUnknown = i
			} else if ok {
				last = i
			}
		}
	}
	if last < 0 || lastUnknown > last {
		return sudoUnknown, ""
	}
	if e := all.entries[last]; !all.free(e) {
		return sudoPassword, e.String()
	}
	return sudoOK, ""
}

func runAsMatch(list []string, user string) bool {
	if len(list) == 0 {
		return user == "root"
	}
	for _, u := range list {
		if u == "ALL" || u == user {
			return true
		}
	}
	return false
}

var sudoDigestRe = regexp.MustCompile(`^sha(224|256|384|512):`)

// sudoSpecMatch 按 sudoers 的规则判断命令是否匹配一条命令规格（sudo -l 输出的写法，保留转义）。
// known 为 false 表示不支持的写法（正则、摘要、sudoedit），无法判断。
func sudoSpecMatch(spec, cmd, args string) (ok, known bool) {
	if spec == "ALL" {
		return true, true
	}
	if strings.HasPrefix(spec, "^") || sudoDigestRe.MatchString(spec) || strings.HasPrefix(spec, "sudoedit") {
		return false, false
	}
	specCmd, specArgs, hasArgs := cutUnescaped(spec, ' ')
	switch {
	case strings.HasSuffix(specCmd, "/"): // 目录：其中的任何命令
		if !samePath(path.Dir(cmd)+"/", specCmd) {
			return false, true
		}
	case strings.ContainsAny(specCmd, "*?["):
		m, err := path.Match(specCmd, cmd)
		if err != nil {
			return false, false
		}
		if !m && !samePathGlob(specCmd, cmd) {
			return false, true
		}
	default:
		if !samePath(unescape(specCmd), cmd) {
			return false, true
		}
	}
	switch {
	case !hasArgs:
		return true, true // 没有写参数：任何参数都可以
	case specArgs == `""`:
		return args == "", true
	}
	re, err := wildcardRegexp(specArgs)
	if err != nil {
		return false, false
	}
	return re.MatchString(args), true
}

// cutUnescaped 在第一个没有被反斜杠转义的 sep 处切开。
func cutUnescaped(s string, sep byte) (before, after string, found bool) {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case sep:
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// samePath 比较命令路径。/bin、/sbin 是 /usr/bin、/usr/sbin 的链接时（目前主流发行版都是），sudo 按文件本身匹配，两种写法等价。
func samePath(a, b string) bool { return usrMerge(a) == usrMerge(b) }

func samePathGlob(pattern, cmd string) bool {
	m, err := path.Match(usrMerge(pattern), usrMerge(cmd))
	return err == nil && m
}

func usrMerge(p string) string {
	for _, d := range []string{"/bin/", "/sbin/", "/lib/"} {
		if strings.HasPrefix(p, d) {
			return "/usr" + p
		}
	}
	return p
}

// wildcardRegexp 把 sudoers 参数中的通配符转为正则：* 匹配任意字符（包括空格和 /），? 匹配一个字符，[…] 为字符集，\x 为字符本身。
func wildcardRegexp(pattern string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '\\':
			if i+1 < len(pattern) {
				i++
				b.WriteString(regexp.QuoteMeta(string(pattern[i])))
			}
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '[':
			end := strings.IndexByte(pattern[i+1:], ']')
			if end < 0 {
				b.WriteString(`\[`)
				continue
			}
			class := pattern[i+1 : i+1+end]
			if strings.HasPrefix(class, "!") {
				class = "^" + class[1:]
			}
			b.WriteString("[" + strings.ReplaceAll(class, `\`, `\\`) + "]")
			i += end + 1
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}
