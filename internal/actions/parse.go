package actions

import (
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ---------- SVN ----------

type svnResult struct {
	Revision  string
	Added     []string
	Deleted   []string
	Updated   []string
	Conflicts []string
}

func (r svnResult) changed() int {
	return len(r.Added) + len(r.Deleted) + len(r.Updated) + len(r.Conflicts)
}

var (
	svnLineRe = regexp.MustCompile(`^([ADUCGER ])([UCG ])([B ])([C ]) (\S.*)$`)
	svnRevRe  = regexp.MustCompile(`^(?:Updated to revision|At revision|Checked out revision|更新到版本|版本|取出版本)\s*(\d+)`)
)

func parseSVN(lines []string) svnResult {
	var r svnResult
	for _, l := range lines {
		if m := svnRevRe.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			r.Revision = m[1]
			continue
		}
		m := svnLineRe.FindStringSubmatch(l)
		if m == nil || (m[1] == " " && m[2] == " " && m[4] == " ") {
			continue
		}
		file := strings.TrimSpace(m[5])
		switch {
		case m[1] == "C" || m[2] == "C" || m[4] == "C":
			r.Conflicts = append(r.Conflicts, file)
		case m[1] == "A":
			r.Added = append(r.Added, file)
		case m[1] == "D":
			r.Deleted = append(r.Deleted, file)
		default:
			r.Updated = append(r.Updated, file)
		}
	}
	return r
}

// svnHint 根据 svn 错误输出给出中文说明。
func svnHint(lines []string) string {
	text := strings.Join(lines, "\n")
	has := func(subs ...string) bool {
		for _, s := range subs {
			if strings.Contains(text, s) {
				return true
			}
		}
		return false
	}
	switch {
	case has("E170001", "E215004", "Authentication failed", "authorization failed", "认证失败"):
		return "SVN 认证失败：请检查用户名和密码（或先在本机执行一次 svn 命令缓存凭据）"
	case has("E170013", "E670008", "E000061", "Unable to connect", "Can't connect", "无法连接"):
		return "无法连接 SVN 服务器：请确认网络 / VPN 已连通、仓库地址正确"
	case has("E155004", "E155037", "locked", "previous operation has not finished", "已锁定"):
		return "工作副本被锁定或上次操作未完成：请先在工作副本目录执行 svn cleanup"
	case has("E155007", "is not a working copy", "不是工作副本"):
		return "目录不是 SVN 工作副本"
	case has("E155036", "svn upgrade"):
		return "工作副本格式过旧：请先执行 svn upgrade"
	case has("E160013", "path not found", "路径不存在"):
		return "仓库中不存在该路径或版本"
	case has("E200009"):
		return "指定的版本号不存在"
	}
	return ""
}

// ---------- dotnet ----------

var diagRe = regexp.MustCompile(`(?i)(?:^|[\s:])(error|warning|错误|警告)\s+([A-Z]{2,}\d{3,5})\s*:`)

// parseDiagnostics 提取编译错误与警告（去重）。
func parseDiagnostics(lines []string) (errs, warns []string) {
	seen := map[string]bool{}
	for _, l := range lines {
		m := diagRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		short := shortDiag(l)
		if seen[short] {
			continue
		}
		seen[short] = true
		switch strings.ToLower(m[1]) {
		case "error", "错误":
			errs = append(errs, short)
		default:
			warns = append(warns, short)
		}
	}
	return
}

var (
	diagProjectRe = regexp.MustCompile(`\s+\[[^\]]+\]\s*$`)
	diagPathRe    = regexp.MustCompile(`^\s*(\S*[/\\])([^/\\(]+\(\d+(?:,\d+)*\))`)
)

// shortDiag 去掉诊断信息中的项目路径后缀与源文件目录。
func shortDiag(l string) string {
	l = diagProjectRe.ReplaceAllString(strings.TrimSpace(l), "")
	return diagPathRe.ReplaceAllString(l, "$2")
}

func diagCode(line string) string {
	if m := diagRe.FindStringSubmatch(line); m != nil {
		return strings.ToUpper(m[2])
	}
	return ""
}

// dotnetHint 根据第一个错误给出中文说明。
func dotnetHint(errs []string) string {
	for _, e := range errs {
		code := diagCode(e)
		switch {
		case code == "NETSDK1045":
			return "本机 .NET SDK 版本过低，不支持该项目的目标框架：请安装对应版本的 .NET SDK"
		case code == "NETSDK1083":
			return "目标运行时（-r）无效：请检查运行时参数"
		case code == "NETSDK1047", code == "NETSDK1004":
			return "项目依赖未还原：请检查 NuGet 还原是否成功"
		case code == "NU1101", code == "NU1102", code == "NU1103":
			return "找不到 NuGet 包：请检查包名、版本或 NuGet 源配置"
		case code == "NU1301", code == "NU1100":
			return "无法访问 NuGet 源：请检查网络、代理或 NuGet.Config"
		case code == "MSB1009":
			return "项目文件不存在：请检查项目文件路径"
		case code == "MSB3021", code == "MSB3026", code == "MSB3027":
			return "文件被占用无法复制：可能有程序正在使用输出目录"
		case strings.HasPrefix(code, "CS"), strings.HasPrefix(code, "BC"), strings.HasPrefix(code, "FS"):
			return "代码编译错误：请修复代码后重新提交"
		}
	}
	return ""
}

type testSummary struct {
	Found                          bool
	Total, Passed, Failed, Skipped int
	FailedTests                    []string
}

var (
	testNumRe     = regexp.MustCompile(`(?i)(total|failed|passed|succeeded|skipped|总计|失败|通过|已通过|已跳过)\s*[:：]\s*(\d+)`)
	testFailNameR = regexp.MustCompile(`^\s*(?:Failed|失败)\s+(\S.*?)\s+\[[^\]]*\]\s*$`)
)

// parseTests 汇总 dotnet test 输出（兼容 VSTest 与 .NET 9+ 的汇总格式，可多个测试项目累加）。
func parseTests(lines []string) testSummary {
	var s testSummary
	for _, l := range lines {
		if m := testFailNameR.FindStringSubmatch(l); m != nil {
			s.FailedTests = append(s.FailedTests, m[1])
			continue
		}
		lower := strings.ToLower(l)
		if !(strings.Contains(lower, "total") || strings.Contains(l, "总计")) {
			continue
		}
		ms := testNumRe.FindAllStringSubmatch(l, -1)
		if len(ms) < 2 {
			continue
		}
		s.Found = true
		for _, m := range ms {
			n, _ := strconv.Atoi(m[2])
			switch strings.ToLower(m[1]) {
			case "total", "总计":
				s.Total += n
			case "failed", "失败":
				s.Failed += n
			case "passed", "succeeded", "通过", "已通过":
				s.Passed += n
			case "skipped", "已跳过":
				s.Skipped += n
			}
		}
	}
	return s
}

// ---------- rsync ----------

type changes struct {
	New      []string
	Changed  []string
	AttrOnly []string
	Deleted  []string
	NewDirs  int
}

func (c changes) touched() int { return len(c.New) + len(c.Changed) }

var (
	itemizeRe = regexp.MustCompile(`^([<>ch.])([fdLDS])([.+?a-zA-Z ]{7,9}) (.+)$`)
	deletedRe = regexp.MustCompile(`^\*deleting\s+(.+)$`)
)

// parseItemize 解析 rsync --itemize-changes 输出。
func parseItemize(lines []string) changes {
	var c changes
	for _, l := range lines {
		if m := deletedRe.FindStringSubmatch(l); m != nil {
			c.Deleted = append(c.Deleted, m[1])
			continue
		}
		m := itemizeRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		y, kind, attrs, name := m[1], m[2], strings.TrimSpace(m[3]), m[4]
		isNew := strings.Trim(attrs, "+") == ""
		switch kind {
		case "d":
			if isNew && y == "c" {
				c.NewDirs++
			}
		case "f", "L":
			switch {
			case (y == ">" || y == "<" || y == "c") && isNew:
				c.New = append(c.New, name)
			case y == ">" || y == "<" || y == "c":
				c.Changed = append(c.Changed, name)
			case y == ".":
				c.AttrOnly = append(c.AttrOnly, name)
			}
		}
	}
	return c
}

// ---------- 远程文件清单 ----------

type remoteFile struct {
	Path string
	Size int64
}

var wcLineRe = regexp.MustCompile(`^\s*(\d+)\s+\./(.+)$`)

// parseSizes 解析 `find . -type f -exec wc -c {} +` 的输出（忽略 total 行）。
func parseSizes(lines []string) ([]remoteFile, int64) {
	var out []remoteFile
	var total int64
	for _, l := range lines {
		m := wcLineRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		n, _ := strconv.ParseInt(m[1], 10, 64)
		out = append(out, remoteFile{Path: m[2], Size: n})
		total += n
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, total
}

// ---------- systemd ----------

type unitState map[string]string

func parseShow(lines []string) unitState {
	st := unitState{}
	for _, l := range lines {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), "="); ok {
			st[k] = v
		}
	}
	return st
}

func (u unitState) active() bool { return u["ActiveState"] == "active" }

func (u unitState) stopped() bool {
	s := u["ActiveState"]
	return s == "inactive" || s == "failed"
}

func (u unitState) describe() string {
	s := u["ActiveState"]
	if sub := u["SubState"]; sub != "" && sub != s {
		s += " (" + sub + ")"
	}
	if pid := u["MainPID"]; pid != "" && pid != "0" {
		s += "，主进程 PID " + pid
	}
	return s
}

func basenames(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = path.Base(strings.TrimSuffix(p, "/"))
	}
	return out
}
