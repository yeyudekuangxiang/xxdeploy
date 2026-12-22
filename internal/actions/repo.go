package actions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"xxdeploy/internal/model"
	"xxdeploy/internal/proc"
	"xxdeploy/internal/render"
)

// RepoTarget 步骤使用的代码仓库：地址取自执行快照，密码取自代码仓库管理中的最新配置。
type RepoTarget struct {
	Repo    *model.Repository
	Secrets model.RepoSecrets
}

// CacheDir 代码仓库在本机的缓存目录：每个仓库一份，多次执行共用；每次执行再复制一份到自己的工作目录。
func CacheDir(workRoot, repoID string) string {
	return filepath.Join(workRoot, ".repos", repoID)
}

// workRoot 返回工作根目录（设置为空时为空字符串）。
func (x *Env) workRoot() string { return x.Res.Settings().WorkRoot }

// ---------- 仓库缓存锁 ----------

// 同一个仓库缓存同一时间只允许一个执行更新，其他执行排队等待。
var repoLocks sync.Map

func lockRepo(x *Env, id string) (func(), bool) {
	v, _ := repoLocks.LoadOrStore(id, make(chan struct{}, 1))
	ch := v.(chan struct{})
	select {
	case ch <- struct{}{}:
	default:
		x.Info("该仓库的本地缓存正被另一个执行使用，等待它完成……")
		select {
		case ch <- struct{}{}:
		case <-x.Ctx.Done():
			return nil, false
		}
	}
	return func() { <-ch }, true
}

// ---------- SVN 命令 ----------

var (
	svnVerOnce  sync.Once
	svnVerStdin bool // svn 1.10+ 支持 --password-from-stdin
)

func svnSupportsStdin() bool {
	svnVerOnce.Do(func() {
		c := exec.Command("svn", "--version", "--quiet")
		proc.Hide(c)
		out, err := c.Output()
		if err != nil {
			return
		}
		m := regexp.MustCompile(`^(\d+)\.(\d+)`).FindStringSubmatch(strings.TrimSpace(string(out)))
		if m == nil {
			return
		}
		major, _ := strconv.Atoi(m[1])
		minor, _ := strconv.Atoi(m[2])
		svnVerStdin = major > 1 || major == 1 && minor >= 10
	})
	return svnVerStdin
}

// SVNArgs 构造访问仓库的 svn 命令：非交互、不缓存凭据；密码经标准输入传递（svn 1.10 以下改用命令行参数）。
func SVNArgs(rt *RepoTarget, args ...Pair) ([]Pair, RunOpts, bool) {
	argv := append([]Pair{P("svn")}, args...)
	argv = append(argv, P("--non-interactive"), P("--no-auth-cache"))
	opts := RunOpts{Env: svnEnv}
	viaArgs := false
	r := rt.Repo
	if r.InsecureTLS {
		argv = append(argv, P("--trust-server-cert-failures=unknown-ca,cn-mismatch,expired,not-yet-valid,other"))
	}
	if r.AuthType == model.AuthPassword {
		if r.Username != "" {
			argv = append(argv, P("--username"), P(r.Username))
		}
		if rt.Secrets.Password != "" {
			if svnSupportsStdin() {
				argv = append(argv, P("--password-from-stdin"))
				opts.Stdin = strings.NewReader(rt.Secrets.Password + "\n")
			} else {
				argv = append(argv, P("--password"), Pair{rt.Secrets.Password, "***"})
				viaArgs = true
			}
		}
	}
	return argv, opts, viaArgs
}

// ---------- Git 命令 ----------

// git 作为 GIT_ASKPASS 调用 xxdeploy 时使用的环境变量（只传给 git 进程）。
const (
	askpassFlag = "XXDEPLOY_ASKPASS"
	askpassUser = "XXDEPLOY_ASKPASS_USERNAME"
	askpassPass = "XXDEPLOY_ASKPASS_PASSWORD"
)

// HandleAskpass 被 git 作为 GIT_ASKPASS 调用时输出用户名或密码并返回 true（在 main 函数开头调用）。
func HandleAskpass() bool {
	if os.Getenv(askpassFlag) != "1" {
		return false
	}
	prompt := strings.ToLower(strings.Join(os.Args[1:], " "))
	if strings.Contains(prompt, "username") {
		fmt.Println(os.Getenv(askpassUser))
	} else {
		fmt.Println(os.Getenv(askpassPass))
	}
	return true
}

// askpassExe 返回作为 GIT_ASKPASS 的程序（测试时可替换）。
var askpassExe = os.Executable

// GitArgs 构造访问仓库的 git 命令：禁止交互提示，按仓库配置提供账号密码或私钥。
func GitArgs(rt *RepoTarget, args ...Pair) ([]Pair, RunOpts, error) {
	argv := append([]Pair{P("git")}, args...)
	env := []string{"GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never", "LANGUAGE=C", "LC_MESSAGES=C"}
	cfg := [][2]string{{"core.quotePath", "false"}, {"advice.detachedHead", "false"}}
	if rt == nil {
		return argv, RunOpts{Env: append(env, gitConfigEnv(cfg)...)}, nil
	}
	r := rt.Repo
	if r.InsecureTLS {
		env = append(env, "GIT_SSL_NO_VERIFY=1")
	}
	switch r.AuthType {
	case model.AuthPassword:
		exe, err := askpassExe()
		if err != nil {
			return nil, RunOpts{}, fmt.Errorf("无法定位 xxdeploy 程序（用于向 git 提供密码）：%v", err)
		}
		// 清空 credential.helper：不读取、也不把密码保存到本机的 git 凭据管理器
		cfg = append(cfg, [2]string{"credential.helper", ""})
		env = append(env, "GIT_ASKPASS="+exe, askpassFlag+"=1", askpassUser+"="+r.Username, askpassPass+"="+rt.Secrets.Password)
	case model.AuthKey:
		env = append(env, "GIT_SSH_COMMAND=ssh -i "+render.Quote(filepath.ToSlash(render.ExpandHome(r.KeyPath)))+" -o IdentitiesOnly=yes -o BatchMode=yes")
	default:
		if os.Getenv("GIT_SSH_COMMAND") == "" && os.Getenv("GIT_SSH") == "" {
			env = append(env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
		}
	}
	return argv, RunOpts{Env: append(env, gitConfigEnv(cfg)...), ErrAsOut: true}, nil
}

// gitConfigEnv 通过环境变量传递 git 配置（git 2.31+），不出现在命令行中。
func gitConfigEnv(cfg [][2]string) []string {
	out := []string{"GIT_CONFIG_COUNT=" + strconv.Itoa(len(cfg))}
	for i, kv := range cfg {
		out = append(out, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, kv[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, kv[1]))
	}
	return out
}

// gitHint 根据 git 的错误输出给出中文说明。
func gitHint(lines []string) string {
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
	case has("Authentication failed", "terminal prompts disabled", "could not read Username", "could not read Password", "HTTP Basic: Access denied", "Invalid username or password"):
		return "Git 认证失败：请检查用户名和密码 / 访问令牌"
	case has("Permission denied (publickey", "Permission denied, please try again"):
		return "SSH 认证失败：私钥不正确或没有访问权限（带口令的私钥请先加入 ssh-agent，再选择「本机凭据」）"
	case has("Host key verification failed"):
		return "Git 服务器的主机密钥未确认：请先在终端执行一次 ssh -T git@主机 确认指纹"
	case has("Could not resolve host", "Could not resolve hostname"):
		return "无法解析 Git 服务器地址：请确认网络 / VPN 已连通"
	case has("Connection refused", "Connection timed out", "Failed to connect", "Operation timed out"):
		return "无法连接 Git 服务器：请确认网络 / VPN 已连通、地址与端口正确"
	case has("SSL certificate problem", "server certificate verification failed", "unable to get local issuer certificate"):
		return "HTTPS 证书校验失败：内网自签名证书可在代码仓库中开启「忽略证书错误」"
	case has("Repository not found", "does not appear to be a git repository", "not found"):
		return "仓库不存在或没有访问权限：请检查仓库地址"
	case has("No space left on device"):
		return "本机磁盘空间不足"
	}
	return ""
}

func gitFailure(what string, p Proc) Result {
	if p.Err != nil {
		return Failed("%s：%v", what, p.Err)
	}
	hint := gitHint(append(append([]string{}, p.ErrOut...), p.Out...))
	if hint == "" {
		hint = lastLine(p.ErrOut)
	}
	return Failed("%s（退出码 %d）：%s", what, p.Code, hint).WithCode(p.Code)
}

func svnFailure(what string, p Proc) Result {
	if p.Err != nil {
		return Failed("%s：%v", what, p.Err)
	}
	hint := svnHint(append(append([]string{}, p.ErrOut...), p.Out...))
	if hint == "" {
		hint = lastLine(p.ErrOut)
	}
	return Failed("%s（退出码 %d）：%s", what, p.Code, hint).WithCode(p.Code)
}

// ---------- 复制到本次执行目录 ----------

// throttle 长时间运行的操作每隔一段时间输出一次进度，让日志持续有动静。
type throttle struct {
	every time.Duration
	last  time.Time
}

func (t *throttle) ready() bool {
	if time.Since(t.last) < t.every {
		return false
	}
	t.last = time.Now()
	return true
}

// git 进度行，如 “Receiving objects:  45% (450/1000), 1.20 MiB | 2.00 MiB/s”。
var gitProgRe = regexp.MustCompile(`^(?:remote: )?(Enumerating objects|Counting objects|Compressing objects|Receiving objects|Resolving deltas|Updating files|Checking out files|Filtering content):\s+(\d+)%\s*(.*)$`)

var gitPhases = map[string]string{
	"Enumerating objects": "枚举对象", "Counting objects": "统计对象", "Compressing objects": "压缩对象",
	"Receiving objects": "接收对象", "Resolving deltas": "处理差异", "Updating files": "检出文件",
	"Checking out files": "检出文件", "Filtering content": "处理大文件",
}

// gitTap 整理 git 的 --progress 输出：每个阶段的开始与结束都显示，中间最多每 2 秒显示一次；其他行照常输出。
func gitTap(x *Env) func(stream, line string) {
	t := &throttle{every: 2 * time.Second}
	phase := ""
	return func(stream, line string) {
		line = strings.TrimSpace(line)
		if line == "" {
			return
		}
		m := gitProgRe.FindStringSubmatch(line)
		if m == nil {
			x.Log.Emit(model.LogOut, line)
			return
		}
		done := strings.Contains(m[3], "done")
		changed := m[1] != phase
		if !done && !changed && !t.ready() {
			return
		}
		if changed {
			phase, t.last = m[1], time.Now()
		}
		// “(450/1000), 1.20 MiB | 2.00 MiB/s, done.” → “（450/1000）1.20 MiB | 2.00 MiB/s”
		detail := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(m[3]), ", done."), ", done")
		if strings.HasPrefix(detail, "(") {
			if i := strings.Index(detail, ")"); i > 0 {
				detail = "（" + detail[1:i] + "）" + strings.TrimSpace(strings.TrimPrefix(detail[i+1:], ","))
			}
		}
		suffix := ""
		if done {
			suffix = "，完成"
		}
		x.Info("  %s %s%%%s%s", gitPhases[m[1]], m[2], detail, suffix)
	}
}

// copyTree 把仓库缓存复制到本次执行的目录：跳过 .svn / .git，保留权限与符号链接。
// progress 不为空时每复制一个文件调用一次。
func copyTree(ctx context.Context, src, dst string, progress ...func(files int, size int64)) (files int, size int64, err error) {
	err = filepath.WalkDir(src, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dst, 0o755)
		}
		if name := d.Name(); name == ".svn" || name == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case d.IsDir():
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		case !d.Type().IsRegular():
			return nil
		}
		if err := copyFile(p, target, info.Mode().Perm()|0o600); err != nil {
			return err
		}
		files++
		size += info.Size()
		for _, fn := range progress {
			fn(files, size)
		}
		return nil
	})
	return files, size, err
}

func copyFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// prepareDest 检查并清空本次执行的代码目录（重试时会有上次留下的内容）。
func prepareDest(x *Env, dest Pair) error {
	wd, _, err := x.Res.Lookup("WorkDir")
	switch {
	case err != nil || strings.TrimSpace(wd) == "":
		return errors.New("本次执行没有工作目录：请在设置中检查「工作目录」")
	case !filepath.IsAbs(dest.Real):
		return fmt.Errorf("代码目录 %s 不是绝对路径", dest.Masked)
	case !isWithin(dest.Real, wd) || filepath.Clean(dest.Real) == filepath.Clean(wd):
		return fmt.Errorf("代码目录 %s 必须位于本次执行的工作目录 %s 之下", dest.Masked, wd)
	}
	if _, err := os.Lstat(dest.Real); err == nil {
		x.Info("清空上次尝试留下的代码目录：%s", dest.Masked)
		if err := os.RemoveAll(dest.Real); err != nil {
			return fmt.Errorf("清空代码目录失败：%v", err)
		}
	}
	return os.MkdirAll(filepath.Dir(dest.Real), 0o755)
}

func copyToDest(x *Env, cache string, dest Pair) (int, Result, bool) {
	x.Info("复制代码到本次执行的目录：%s", dest.Masked)
	start := time.Now()
	t := &throttle{every: 2 * time.Second, last: start}
	n, size, err := copyTree(x.Ctx, cache, dest.Real, func(files int, size int64) {
		if t.ready() {
			x.Info("  已复制 %d 个文件（%s）……", files, HumanSize(size))
		}
	})
	if err != nil {
		if x.Cancelled() {
			return 0, Failed("已停止"), false
		}
		return 0, Failed("复制代码失败：%v", err), false
	}
	x.Info("已复制 %d 个文件（%s，不含 .svn / .git），耗时 %s", n, HumanSize(size), HumanDuration(time.Since(start)))
	return n, Result{}, true
}

// reportProjects 列出代码中的 .NET 项目，方便在「dotnet 发布」中确认要发布的项目。
func reportProjects(x *Env, root string) {
	list := FindProjects(root)
	if len(list) == 0 {
		return
	}
	x.Info("发现 %d 个 .NET 项目或解决方案：", len(list))
	for i, p := range list {
		if i == 15 {
			x.Out("  ……还有 %d 个", len(list)-15)
			break
		}
		x.Out("  %s", p.Describe())
	}
}

// ---------- 仓库连接测试与浏览（代码仓库页面使用） ----------

// RepoInfo 测试连接的结果。
type RepoInfo struct {
	OK      bool     `json:"ok"`
	Message string   `json:"message"`
	Details []string `json:"details"`
	// Git：分支与标签；SVN：空。
	Branches      []string `json:"branches"`
	Tags          []string `json:"tags"`
	DefaultBranch string   `json:"defaultBranch"`
}

func runQuiet(ctx context.Context, argv []Pair, o RunOpts) Proc {
	var res Proc
	args := make([]string, len(argv)-1)
	for i, a := range argv[1:] {
		args[i] = a.Real
	}
	c := exec.CommandContext(ctx, argv[0].Real, args...)
	c.Env = append(os.Environ(), o.Env...)
	c.Stdin = o.Stdin
	c.Dir = o.Dir
	proc.Hide(c)
	var out, errOut strings.Builder
	c.Stdout, c.Stderr = &out, &errOut
	err := c.Run()
	res.Code = -1
	if c.ProcessState != nil {
		res.Code = c.ProcessState.ExitCode()
	}
	switch {
	case ctx.Err() != nil:
		res.Err = errors.New("超时")
	case c.ProcessState == nil:
		if errors.Is(err, exec.ErrNotFound) {
			res.Err = fmt.Errorf("本机找不到 %s 命令，请先安装", argv[0].Real)
		} else {
			res.Err = err
		}
	}
	res.Out = splitNonEmpty(out.String())
	res.ErrOut = splitNonEmpty(errOut.String())
	return res
}

func splitNonEmpty(s string) []string {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, decodeLine([]byte(l)))
		}
	}
	return out
}

// TestRepo 测试能否访问代码仓库：SVN 读取最新版本，Git 列出分支与标签。
func TestRepo(ctx context.Context, rt *RepoTarget) *RepoInfo {
	info := &RepoInfo{Details: []string{}, Branches: []string{}, Tags: []string{}}
	if rt.Repo.Type == model.RepoGit {
		return testGit(ctx, rt, info)
	}
	argv, o, _ := SVNArgs(rt, P("info"), P("--xml"), P(rt.Repo.URL))
	r := runQuiet(ctx, argv, o)
	if !r.OK() {
		info.Message = svnFailure("无法访问 SVN 仓库", r).Error
		return info
	}
	var doc struct {
		Entry struct {
			Revision string `xml:"revision,attr"`
			URL      string `xml:"url"`
			Root     string `xml:"repository>root"`
			Commit   struct {
				Revision string `xml:"revision,attr"`
				Author   string `xml:"author"`
				Date     string `xml:"date"`
			} `xml:"commit"`
		} `xml:"entry"`
	}
	if err := xmlUnmarshal(r.Out, &doc); err != nil {
		info.Message = "无法解析 svn info 输出：" + err.Error()
		return info
	}
	e := doc.Entry
	info.OK = true
	info.Message = fmt.Sprintf("连接成功：最新版本 r%s", e.Revision)
	when := e.Commit.Date
	if t, err := time.Parse(time.RFC3339Nano, when); err == nil {
		when = t.Local().Format("2006-01-02 15:04")
	}
	info.Details = append(info.Details,
		"仓库根目录："+e.Root,
		fmt.Sprintf("该路径最后一次提交：r%s，%s，%s", e.Commit.Revision, e.Commit.Author, when))
	return info
}

func testGit(ctx context.Context, rt *RepoTarget, info *RepoInfo) *RepoInfo {
	argv, o, err := GitArgs(rt, P("ls-remote"), P("--symref"), P(rt.Repo.URL))
	if err != nil {
		info.Message = err.Error()
		return info
	}
	r := runQuiet(ctx, argv, o)
	if !r.OK() {
		info.Message = gitFailure("无法访问 Git 仓库", r).Error
		return info
	}
	for _, l := range r.Out {
		f := strings.Fields(l)
		switch {
		case len(f) == 3 && f[0] == "ref:" && f[2] == "HEAD":
			info.DefaultBranch = strings.TrimPrefix(f[1], "refs/heads/")
		case len(f) == 2 && strings.HasPrefix(f[1], "refs/heads/"):
			info.Branches = append(info.Branches, strings.TrimPrefix(f[1], "refs/heads/"))
		case len(f) == 2 && strings.HasPrefix(f[1], "refs/tags/") && !strings.HasSuffix(f[1], "^{}"):
			info.Tags = append(info.Tags, strings.TrimPrefix(f[1], "refs/tags/"))
		}
	}
	info.OK = true
	if len(info.Branches) == 0 {
		info.Message = "连接成功：仓库还没有任何分支（空仓库）"
		return info
	}
	info.Message = fmt.Sprintf("连接成功：%d 个分支、%d 个标签", len(info.Branches), len(info.Tags))
	if info.DefaultBranch != "" {
		info.Details = append(info.Details, "默认分支："+info.DefaultBranch)
	}
	info.Details = append(info.Details, "分支："+listPreview(info.Branches, 10))
	if len(info.Tags) > 0 {
		info.Details = append(info.Details, "标签："+listPreview(info.Tags, 10))
	}
	if b := rt.Repo.Branch; b != "" && !contains(info.Branches, b) {
		info.OK = false
		info.Message = fmt.Sprintf("仓库可以访问，但没有分支 %s", b)
	}
	return info
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// RepoProjects 列出仓库本地缓存中的 .NET 项目（执行过一次拉取代码后可用）。
func RepoProjects(workRoot, repoID string) ([]ProjectFile, bool) {
	cache := CacheDir(workRoot, repoID)
	if !isDir(cache) {
		return nil, false
	}
	return FindProjects(cache), true
}
