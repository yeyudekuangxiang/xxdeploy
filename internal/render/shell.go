package render

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// isSafeShellChar 判断字符在 POSIX shell 中无需引号。
func isSafeShellChar(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	}
	return strings.ContainsRune("_@%+=:,./-", r)
}

// NeedsQuote 判断字符串插入 shell 命令时是否需要引号。
func NeedsQuote(s string) bool {
	if s == "" {
		return true
	}
	for _, r := range s {
		if !isSafeShellChar(r) {
			return true
		}
	}
	return false
}

// Quote 按 POSIX 规则转义：安全字符原样返回，否则用单引号包裹。
func Quote(s string) string {
	if !NeedsQuote(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// SplitWords 把参数模板切分为参数数组。
//
// 规则：空白分隔；单引号或双引号内的内容视为一个参数的一部分（引号本身去掉）；
// 不处理反斜杠转义，Windows 路径可直接书写；{{ ... }} 占位符整体视为普通字符。
func SplitWords(s string) ([]string, error) {
	var words []string
	var cur strings.Builder
	inWord := false
	var quote rune
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		if quote == 0 && r == '{' && i+1 < len(rs) && rs[i+1] == '{' {
			end := -1
			for k := i + 2; k+1 < len(rs); k++ {
				if rs[k] == '}' && rs[k+1] == '}' {
					end = k
					break
				}
			}
			if end >= 0 {
				cur.WriteString(string(rs[i : end+2]))
				i = end + 1
				inWord = true
				continue
			}
		}
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			inWord = true
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("参数中的引号 %c 未闭合", quote)
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words, nil
}

// DisplayArg 生成便于阅读的参数展示形式。
func DisplayArg(s string) string {
	if runtime.GOOS == "windows" {
		if s == "" {
			return `""`
		}
		if strings.ContainsAny(s, " \t\"&|<>^%") {
			return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
		}
		return s
	}
	return Quote(s)
}

// DisplayArgv 把参数数组拼成一行展示用命令。
func DisplayArgv(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		parts[i] = DisplayArg(a)
	}
	return strings.Join(parts, " ")
}

// ExpandHome 展开 ~ 开头的路径。
func ExpandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}
