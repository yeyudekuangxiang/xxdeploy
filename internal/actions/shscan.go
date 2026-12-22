package actions

import (
	"path"
	"strings"
)

// 远程命令的静态分析（预检用）：按 POSIX sh 的规则切分单词（引号、反斜杠、注释、续行、here-document），
// 找出会执行的命令和其中的 sudo 调用，以便执行前检查命令是否存在、sudo 是否已免密授权。
// 只分析文本：不展开变量，也不执行任何内容。执行时才能确定的部分（$变量、命令替换、开头的 ~）只做标记。

// ShellScan 远程命令的分析结果。
type ShellScan struct {
	// Names 会执行的命令名（按出现顺序去重）。不含 if、for 等关键字和脚本里定义的函数，
	// 也不含带路径或含变量的命令名。
	Names []string
	// Sudo 经 sudo 执行的命令。
	Sudo []SudoCall
	// ChangesPath 脚本修改了 PATH，或用 . / source 读取了其他脚本：预检时找不到的命令，执行时可能找得到。
	ChangesPath bool
}

// SudoCall 一次 sudo 调用。
type SudoCall struct {
	RunAs string   // -u 指定的用户；为空表示 root
	Argv  []string // sudo 执行的命令与参数（已去掉引号）
	Text  string   // 原文，展示用（调用方负责脱敏）
	Why   string   // 无法预先检查授权的原因；为空表示可以检查
}

// ScanShell 分析远程命令，找出会执行的命令与 sudo 调用。
func ScanShell(src string) ShellScan {
	var out ShellScan
	cmds, funcs, setsPath := shCommands(shLex(src))
	out.ChangesPath = setsPath
	seen := map[string]bool{}
	addName := func(w shTok) {
		n := w.text
		if w.dynamic || n == "" || n[0] == '-' || strings.ContainsAny(n, "/ \t\r\n") || funcs[n] || seen[n] {
			return
		}
		seen[n] = true
		out.Names = append(out.Names, n)
	}
	for _, words := range cmds {
		words = stripWrappers(words, addName)
		if len(words) == 0 {
			continue
		}
		name := words[0]
		if !name.dynamic {
			switch name.text {
			case ".", "source":
				out.ChangesPath = true
			case "export", "readonly":
				for _, w := range words[1:] {
					if strings.HasPrefix(w.text, "PATH=") {
						out.ChangesPath = true
					}
				}
			}
		}
		addName(name)
		if name.dynamic || path.Base(name.text) != "sudo" {
			continue
		}
		if call, cmd, ok := parseSudo(src, words); ok {
			out.Sudo = append(out.Sudo, call)
			if cmd != nil {
				addName(*cmd)
			}
		}
	}
	return out
}

// stripWrappers 去掉 nohup、nice、env、exec、command、time 这类只是转交执行的前缀，返回真正执行的命令。
// 前缀本身（time 除外）记为用到的命令。command -v / -V 只是查找命令，返回空。
func stripWrappers(words []shTok, addName func(shTok)) []shTok {
	for len(words) > 0 && words[0].plain {
		switch path.Base(words[0].text) {
		case "nohup", "exec", "time":
			if words[0].text != "time" {
				addName(words[0])
			}
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0].text, "-") {
				words = words[1:]
			}
		case "command":
			if len(words) > 1 && (words[1].text == "-v" || words[1].text == "-V") {
				return nil
			}
			words = words[1:]
			for len(words) > 0 && words[0].text == "-p" {
				words = words[1:]
			}
		case "nice":
			addName(words[0])
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0].text, "-") {
				if words[0].text == "-n" && len(words) > 1 {
					words = words[1:]
				}
				words = words[1:]
			}
		case "env":
			addName(words[0])
			words = words[1:]
			for len(words) > 0 && (words[0].assign || strings.HasPrefix(words[0].text, "-")) {
				if (words[0].text == "-u" || words[0].text == "-C" || words[0].text == "-S") && len(words) > 1 {
					words = words[1:]
				}
				words = words[1:]
			}
		default:
			return words
		}
	}
	return words
}

// parseSudo 解析 sudo 的选项，得到以哪个用户执行什么命令。ok 为 false 表示这次调用不执行命令（如 sudo -v、sudo -l）。
func parseSudo(src string, words []shTok) (call SudoCall, cmd *shTok, ok bool) {
	call.Text = strings.TrimSpace(src[words[0].pos:words[len(words)-1].end])
	rest := words[1:]
	i := 0
	// value 取选项的值：写在选项后面（-upostgres、--user=postgres）或下一个单词
	value := func(inline string) string {
		if inline != "" {
			return inline
		}
		if i+1 < len(rest) {
			i++
			if rest[i].dynamic && call.Why == "" {
				call.Why = "sudo 的选项含 shell 变量，执行时才能确定"
			}
			return rest[i].text
		}
		return ""
	}
	for ; i < len(rest); i++ {
		w := rest[i]
		t := w.text
		if w.dynamic {
			if strings.HasPrefix(t, "-") {
				call.Why = "sudo 的选项含 shell 变量，执行时才能确定"
				continue
			}
			break
		}
		if t == "--" {
			i++
			break
		}
		if len(t) < 2 || t[0] != '-' {
			break
		}
		if strings.HasPrefix(t, "--") {
			name, val, has := strings.Cut(t[2:], "=")
			switch name {
			case "user":
				if !has {
					val = value("")
				}
				call.RunAs = val
			case "group", "close-from", "chdir", "chroot", "prompt", "role", "type", "command-timeout", "other-user", "host":
				if !has {
					value("")
				}
			case "login", "shell":
				call.Why = "sudo -i / -s 经 shell 执行命令，无法按命令预先检查"
			case "edit":
				call.Why = "sudo -e（sudoedit）无法预先检查"
			case "list", "validate", "remove-timestamp", "version", "help":
				return call, nil, false
			}
			continue
		}
	short:
		for k := 1; k < len(t); k++ {
			switch o := t[k]; o {
			case 'u', 'g', 'C', 'D', 'R', 'p', 'r', 't', 'T', 'U':
				v := value(t[k+1:])
				if o == 'u' {
					call.RunAs = v
				}
				break short
			case 'i', 's':
				call.Why = "sudo -i / -s 经 shell 执行命令，无法按命令预先检查"
			case 'e':
				call.Why = "sudo -e（sudoedit）无法预先检查"
			case 'l', 'v', 'K', 'V', 'h':
				return call, nil, false
			}
		}
	}
	for i < len(rest) && rest[i].assign { // sudo NAME=value 命令
		i++
	}
	argv := rest[min(i, len(rest)):]
	if len(argv) == 0 {
		return call, nil, false
	}
	for _, w := range argv {
		call.Argv = append(call.Argv, w.text)
		if w.dynamic && call.Why == "" {
			call.Why = "命令中含 shell 变量、命令替换或 ~，执行时才能确定"
		}
	}
	return call, &argv[0], true
}

// ---------- 切分单词 ----------

const (
	tokWord  = iota
	tokOp    // ; & && || | |& ( ) ;; ;& ;;& 换行
	tokRedir // < > >> <& >& <> >| << <<- <<< &> &>>
)

type shTok struct {
	kind     int
	text     string // 单词：去掉引号与转义后的内容；运算符：运算符本身
	dynamic  bool   // 单词含执行时才展开的内容（$变量、命令替换、开头的 ~）
	plain    bool   // 单词不含引号、转义与展开（只有这样才可能是关键字）
	assign   bool   // 单词形如 NAME=…（等号前是未加引号的变量名）
	pos, end int    // 在原文中的位置
}

// 运算符，较长的在前。
var shOps = []string{";;&", "&>>", "<<<", "<<-", "&&", "||", ";;", ";&", "|&", "&>", "<<", ">>", "<&", ">&", "<>", ">|", ";", "&", "|", "(", ")", "<", ">"}

func shLex(s string) []shTok {
	type heredoc struct {
		delim string
		tabs  bool
	}
	var toks []shTok
	var pending []heredoc
	wantDelim, delimTabs := false, false
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case c == '\\' && i+1 < len(s) && s[i+1] == '\n': // 续行
			i += 2
		case c == '\n':
			toks = append(toks, shTok{kind: tokOp, text: "\n", pos: i, end: i + 1})
			i++
			for _, h := range pending {
				i = skipHeredoc(s, i, h.delim, h.tabs)
			}
			pending = nil
		case c == '#': // 注释：只会出现在单词开头
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case strings.IndexByte(";&|()<>", c) >= 0:
			op := string(c)
			for _, o := range shOps {
				if strings.HasPrefix(s[i:], o) {
					op = o
					break
				}
			}
			kind := tokOp
			if op[0] == '<' || op[0] == '>' || strings.HasPrefix(op, "&>") {
				kind = tokRedir
			}
			toks = append(toks, shTok{kind: kind, text: op, pos: i, end: i + len(op)})
			if op == "<<" || op == "<<-" {
				wantDelim, delimTabs = true, op == "<<-"
			}
			i += len(op)
		default:
			w, next := shWord(s, i)
			i = next
			if w.plain && isDigits(w.text) && i < len(s) && (s[i] == '<' || s[i] == '>') {
				continue // 文件描述符编号，如 2>&1 中的 2
			}
			if wantDelim {
				pending = append(pending, heredoc{w.text, delimTabs})
				wantDelim = false
			}
			toks = append(toks, w)
		}
	}
	return toks
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isNameChar(c byte, first bool) bool {
	return c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || !first && c >= '0' && c <= '9'
}

// skipHeredoc 跳过 here-document 的内容（直到只有结束标记的一行），返回其后的位置。
func skipHeredoc(s string, i int, delim string, tabs bool) int {
	for i < len(s) {
		line, next := s[i:], len(s)
		if end := strings.IndexByte(s[i:], '\n'); end >= 0 {
			line, next = s[i:i+end], i+end+1
		}
		if tabs {
			line = strings.TrimLeft(line, "\t")
		}
		if strings.TrimSuffix(line, "\r") == delim {
			return next
		}
		i = next
	}
	return i
}

// shWord 读取一个单词，返回单词和结束位置。
func shWord(s string, i int) (shTok, int) {
	t := shTok{kind: tokWord, plain: true, pos: i}
	var b strings.Builder
	nameLen, nameOK := 0, true // 开头未加引号的变量名（判断 NAME=）
	if s[i] == '~' {
		t.dynamic = true
	}
	for i < len(s) {
		c := s[i]
		if strings.IndexByte(" \t\r\n;&|()<>", c) >= 0 {
			break
		}
		switch c {
		case '\'':
			t.plain, nameOK = false, false
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				b.WriteString(s[i+1:])
				i = len(s)
				continue
			}
			b.WriteString(s[i+1 : i+1+end])
			i += end + 2
		case '"':
			t.plain, nameOK = false, false
			i = shDouble(s, i+1, &b, &t)
		case '\\':
			t.plain, nameOK = false, false
			if i+1 < len(s) {
				if s[i+1] != '\n' {
					b.WriteByte(s[i+1])
				}
				i += 2
			} else {
				i++
			}
		case '$':
			nameOK = false
			if j := shDollar(s, i); j > i+1 {
				t.dynamic, t.plain = true, false
				b.WriteString(s[i:j])
				i = j
			} else {
				b.WriteByte(c)
				i++
			}
		case '`':
			t.dynamic, t.plain, nameOK = true, false, false
			j := shBacktick(s, i)
			b.WriteString(s[i:j])
			i = j
		case '=':
			if nameOK && nameLen > 0 {
				t.assign = true
			}
			nameOK = false
			b.WriteByte(c)
			i++
		default:
			if nameOK {
				if isNameChar(c, nameLen == 0) {
					nameLen++
				} else {
					nameOK = false
				}
			}
			b.WriteByte(c)
			i++
		}
	}
	t.text, t.end = b.String(), i
	return t, i
}

// shDouble 读取双引号中的内容（i 为开头引号之后的位置），返回闭合引号之后的位置。
func shDouble(s string, i int, b *strings.Builder, t *shTok) int {
	for i < len(s) {
		c := s[i]
		switch c {
		case '"':
			return i + 1
		case '\\':
			if i+1 < len(s) && strings.IndexByte("$`\"\\\n", s[i+1]) >= 0 {
				if s[i+1] != '\n' {
					b.WriteByte(s[i+1])
				}
				i += 2
				continue
			}
			b.WriteByte(c)
			i++
		case '$':
			if j := shDollar(s, i); j > i+1 {
				t.dynamic = true
				b.WriteString(s[i:j])
				i = j
				continue
			}
			b.WriteByte(c)
			i++
		case '`':
			t.dynamic = true
			j := shBacktick(s, i)
			b.WriteString(s[i:j])
			i = j
		default:
			b.WriteByte(c)
			i++
		}
	}
	return i
}

// shDollar 返回从 s[i]（$）开始的展开（$name、$1、${…}、$(…)、$((…))、$'…'）之后的位置；不是展开时返回 i+1。
func shDollar(s string, i int) int {
	j := i + 1
	if j >= len(s) {
		return j
	}
	switch c := s[j]; {
	case c == '(':
		return shSkipNested(s, j+1, '(', ')')
	case c == '{':
		return shSkipNested(s, j+1, '{', '}')
	case c == '\'': // $'…'（bash）：按执行时才能确定处理
		for k := j + 1; k < len(s); k++ {
			if s[k] == '\\' {
				k++
				continue
			}
			if s[k] == '\'' {
				return k + 1
			}
		}
		return len(s)
	case strings.IndexByte("@*#?$!-0123456789", c) >= 0:
		return j + 1
	case isNameChar(c, true):
		for j < len(s) && isNameChar(s[j], false) {
			j++
		}
		return j
	}
	return i + 1
}

// shSkipNested 跳过成对的括号（i 为开括号之后的位置），处理其中的引号与转义，返回闭括号之后的位置。
func shSkipNested(s string, i int, open, close byte) int {
	depth := 1
	for i < len(s) {
		switch c := s[i]; c {
		case '\\':
			i += 2
			continue
		case '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return len(s)
			}
			i += end + 2
			continue
		case '"':
			var tmp strings.Builder
			var tt shTok
			i = shDouble(s, i+1, &tmp, &tt)
			continue
		case '`':
			i = shBacktick(s, i)
			continue
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return i + 1
			}
		}
		i++
	}
	return len(s)
}

// shBacktick 跳过反引号命令替换（s[i] 为开头的反引号），返回其后的位置。
func shBacktick(s string, i int) int {
	for k := i + 1; k < len(s); k++ {
		if s[k] == '\\' {
			k++
			continue
		}
		if s[k] == '`' {
			return k + 1
		}
	}
	return len(s)
}

// ---------- 简单命令 ----------

// 在命令开头出现时只是语法结构的关键字。
var shKeywords = map[string]bool{"if": true, "then": true, "else": true, "elif": true, "fi": true,
	"do": true, "done": true, "while": true, "until": true, "!": true, "{": true, "}": true}

// shCommands 把单词切分为简单命令（去掉关键字、变量赋值前缀和重定向），并找出脚本里定义的函数。
func shCommands(toks []shTok) (cmds [][]shTok, funcs map[string]bool, setsPath bool) {
	const (
		normal      = iota
		skipToSep   // for / select 的头部，到 ; 或换行为止
		caseHead    // case 单词 in
		casePattern // case 的模式，到 ) 为止
		dbracket    // [[ … ]]
	)
	funcs = map[string]bool{}
	mode, caseDepth := normal, 0
	var cur []shTok
	skipNext := false // 下一个单词是重定向的目标（文件名、here-document 结束标记）
	funcName := false // 下一个单词是 function 定义的函数名
	flush := func() {
		if len(cur) > 0 {
			cmds = append(cmds, cur)
		}
		cur = nil
	}
	isWord := func(t shTok, w string) bool { return t.kind == tokWord && t.plain && t.text == w }
	for k := 0; k < len(toks); k++ {
		t := toks[k]
		if t.kind == tokRedir {
			skipNext = true
			continue
		}
		if t.kind == tokWord && skipNext {
			skipNext = false
			continue
		}
		skipNext = false
		switch mode {
		case skipToSep:
			if t.kind == tokOp && (t.text == ";" || t.text == "\n") {
				mode = normal
			}
			continue
		case caseHead:
			if isWord(t, "in") {
				mode = casePattern
			}
			continue
		case casePattern:
			if isWord(t, "esac") {
				caseDepth--
				mode = normal
			} else if t.kind == tokOp && t.text == ")" {
				mode = normal
			}
			continue
		case dbracket:
			if isWord(t, "]]") {
				mode = normal
			}
			continue
		}
		if t.kind == tokOp {
			switch {
			case t.text == "(" && len(cur) == 1 && cur[0].plain && k+1 < len(toks) && toks[k+1].kind == tokOp && toks[k+1].text == ")":
				funcs[cur[0].text] = true // name() { … }
				cur = nil
				k++
				continue
			case (t.text == ";;" || t.text == ";&" || t.text == ";;&") && caseDepth > 0:
				flush()
				mode = casePattern
				continue
			}
			flush()
			continue
		}
		if funcName {
			funcs[t.text] = true
			funcName = false
			continue
		}
		if len(cur) == 0 {
			if t.plain {
				switch t.text {
				case "for", "select":
					mode = skipToSep
					continue
				case "case":
					caseDepth++
					mode = caseHead
					continue
				case "[[":
					mode = dbracket
					continue
				case "function":
					funcName = true
					continue
				case "esac":
					if caseDepth > 0 {
						caseDepth--
					}
					continue
				}
				if shKeywords[t.text] {
					continue
				}
			}
			if t.assign {
				if strings.HasPrefix(t.text, "PATH=") {
					setsPath = true
				}
				continue
			}
		}
		cur = append(cur, t)
	}
	flush()
	return cmds, funcs, setsPath
}
