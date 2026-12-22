package actions

import (
	"context"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"xxdeploy/internal/model"
	"xxdeploy/internal/render"
)

// TestMain 测试二进制同时充当 GIT_ASKPASS（与 xxdeploy 主程序的行为一致）。
func TestMain(m *testing.M) {
	if HandleAskpass() {
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func gitOrSkip(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("本机没有 git")
	}
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command(args[0], args[1:]...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=dev", "GIT_AUTHOR_EMAIL=dev@example.com",
		"GIT_COMMITTER_NAME=dev", "GIT_COMMITTER_EMAIL=dev@example.com", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newOrigin 创建一个包含 Web 项目与测试项目的 Git 仓库。
func newOrigin(t *testing.T) string {
	dir := filepath.Join(t.TempDir(), "origin")
	run(t, t.TempDir(), "git", "init", "-q", "-b", "main", dir)
	writeFile(t, filepath.Join(dir, "src/MyApp/MyApp.csproj"), `<Project Sdk="Microsoft.NET.Sdk.Web"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	writeFile(t, filepath.Join(dir, "src/MyApp/Program.cs"), "// v1\n")
	writeFile(t, filepath.Join(dir, "tests/MyApp.Tests/MyApp.Tests.csproj"),
		`<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Microsoft.NET.Test.Sdk" Version="17.0.0" /></ItemGroup></Project>`)
	run(t, dir, "git", "add", "-A")
	run(t, dir, "git", "commit", "-q", "-m", "v1")
	run(t, dir, "git", "tag", "v1.0")
	return dir
}

type pullRun struct {
	r       Result
	log     string
	version string
	dir     string
}

func pullOnce(t *testing.T, root string, repo *model.Repository, sec model.RepoSecrets, ref string) pullRun {
	t.Helper()
	id := model.NewExecutionID(time.Now())
	a := Get("git.checkout")
	step := NewStep(a.ID)
	step.Params["repo"], step.Params["ref"] = repo.ID, ref
	p := &model.Pipeline{Name: "t", Steps: []model.Step{step}, Repos: []model.Repository{*repo}}
	res := NewResolver(p, render.Env{Settings: model.Settings{WorkRoot: root}, ExecutionID: id})
	v, err := Resolve(a, &p.Steps[0], res)
	if err != nil {
		t.Fatal(err)
	}
	lg := &memLog{}
	out := pullRun{dir: v.Out().Real}
	x := &Env{Ctx: context.Background(), Step: &p.Steps[0], Action: a, V: v, Res: res, Log: lg,
		Repo: &RepoTarget{Repo: repo, Secrets: sec}, SetVersion: func(s string) { out.version = s }}
	out.r = a.Run(x)
	out.log = lg.text()
	return out
}

func TestGitPull(t *testing.T) {
	gitOrSkip(t)
	origin := newOrigin(t)
	root := t.TempDir()
	repo := &model.Repository{ID: "repo_t", Name: "myapp", Type: model.RepoGit, URL: origin, AuthType: model.RepoAuthNone}

	first := pullOnce(t, root, repo, model.RepoSecrets{}, "")
	if !first.r.OK || !strings.Contains(first.log, "首次拉取") || !strings.Contains(first.log, "发现 2 个 .NET 项目") ||
		!strings.Contains(first.log, "src/MyApp/MyApp.csproj（Web 应用，net8.0）") {
		t.Fatalf("%+v\n%s", first.r, first.log)
	}
	if !strings.HasPrefix(first.version, "main@") || !strings.HasSuffix(first.dir, "/workproject") {
		t.Fatalf("version %q dir %q", first.version, first.dir)
	}
	if _, err := os.Stat(filepath.Join(first.dir, "src/MyApp/MyApp.csproj")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(first.dir, ".git")); err == nil {
		t.Fatal(".git copied")
	}
	pf, err := PickProject("publish", FindProjects(first.dir))
	if err != nil || pf.Path != "src/MyApp/MyApp.csproj" {
		t.Fatalf("pick: %+v %v", pf, err)
	}

	// 新的提交：第二次执行只获取增量，每次执行的目录互不影响
	writeFile(t, filepath.Join(origin, "src/MyApp/Program.cs"), "// v2\n")
	run(t, origin, "git", "commit", "-q", "-am", "v2 修改首页")
	second := pullOnce(t, root, repo, model.RepoSecrets{}, "main")
	if !second.r.OK || !strings.Contains(second.log, "新增 1 次提交") || !strings.Contains(second.log, "v2 修改首页") || first.dir == second.dir {
		t.Fatalf("%+v\n%s", second.r, second.log)
	}
	if testing.Verbose() {
		t.Logf("首次拉取：\n%s\n✔ %s\n\n第二次拉取：\n%s\n✔ %s", first.log, first.r.Summary, second.log, second.r.Summary)
	}
	if b, _ := os.ReadFile(filepath.Join(first.dir, "src/MyApp/Program.cs")); string(b) != "// v1\n" {
		t.Fatalf("first execution changed: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(second.dir, "src/MyApp/Program.cs")); string(b) != "// v2\n" {
		t.Fatalf("second execution: %q", b)
	}

	// 标签与不存在的分支
	tag := pullOnce(t, root, repo, model.RepoSecrets{}, "v1.0")
	if !tag.r.OK || !strings.HasPrefix(tag.version, "v1.0@") || !strings.Contains(tag.r.Summary, "标签") {
		t.Fatalf("%+v %s\n%s", tag.r, tag.version, tag.log)
	}
	if b, _ := os.ReadFile(filepath.Join(tag.dir, "src/MyApp/Program.cs")); string(b) != "// v1\n" {
		t.Fatalf("tag content: %q", b)
	}
	missing := pullOnce(t, root, repo, model.RepoSecrets{}, "release/9")
	if missing.r.OK || !strings.Contains(missing.r.Error, "找不到分支、标签或提交 release/9") || !strings.Contains(missing.r.Error, "main") {
		t.Fatalf("%+v", missing.r)
	}
}

// TestGitPullWithPassword 经 HTTP（git http-backend）访问需要账号密码的仓库：密码由 GIT_ASKPASS 提供，不出现在命令行与日志中。
func TestGitPullWithPassword(t *testing.T) {
	gitOrSkip(t)
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skip(err)
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skip("没有 git-http-backend")
	}
	origin := newOrigin(t)
	projects := t.TempDir()
	run(t, projects, "git", "clone", "-q", "--bare", origin, filepath.Join(projects, "myapp.git"))
	cg := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + projects, "GIT_HTTP_EXPORT_ALL=1"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "deployer" || p != "S3cret!pw" {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		cg.ServeHTTP(w, r)
	}))
	defer srv.Close()

	repo := &model.Repository{ID: "repo_h", Name: "myapp", Type: model.RepoGit, URL: srv.URL + "/myapp.git",
		AuthType: model.AuthPassword, Username: "deployer"}
	info := TestRepo(context.Background(), &RepoTarget{Repo: repo, Secrets: model.RepoSecrets{Password: "S3cret!pw"}})
	if !info.OK || info.DefaultBranch != "main" || !contains(info.Branches, "main") || !contains(info.Tags, "v1.0") {
		t.Fatalf("test repo: %+v", info)
	}
	bad := TestRepo(context.Background(), &RepoTarget{Repo: repo, Secrets: model.RepoSecrets{Password: "wrong"}})
	if bad.OK || !strings.Contains(bad.Message, "Git 认证失败") {
		t.Fatalf("bad password: %+v", bad)
	}
	got := pullOnce(t, t.TempDir(), repo, model.RepoSecrets{Password: "S3cret!pw"}, "")
	if !got.r.OK || strings.Contains(got.log, "S3cret!pw") {
		t.Fatalf("%+v\n%s", got.r, got.log)
	}
}

// TestGitProgress git 的进度输出：每个阶段显示开始和完成，中间按时间节流，其他行照常输出。
func TestGitProgress(t *testing.T) {
	lg := &memLog{}
	tap := gitTap(&Env{Log: lg})
	for i := 1; i <= 100; i++ {
		tap(model.LogErr, "Receiving objects:  "+strconv.Itoa(i)+"% ("+strconv.Itoa(i*10)+"/1000), 1.20 MiB | 2.00 MiB/s")
	}
	tap(model.LogErr, "Receiving objects: 100% (1000/1000), 3.50 MiB | 2.10 MiB/s, done.")
	tap(model.LogErr, "Resolving deltas: 100% (20/20), done.")
	tap(model.LogErr, "warning: redirecting to https://example.com/r.git/")
	want := "[info]   接收对象 1%（10/1000）1.20 MiB | 2.00 MiB/s\n" +
		"[info]   接收对象 100%（1000/1000）3.50 MiB | 2.10 MiB/s，完成\n" +
		"[info]   处理差异 100%（20/20），完成\n" +
		"[out] warning: redirecting to https://example.com/r.git/"
	if got := lg.text(); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestPickProject(t *testing.T) {
	web := ProjectFile{Path: "src/Web/Web.csproj", Kind: "web"}
	api := ProjectFile{Path: "src/Api/Api.csproj", Kind: "web"}
	lib := ProjectFile{Path: "src/Core/Core.csproj", Kind: "lib"}
	test := ProjectFile{Path: "tests/T/T.csproj", Kind: "test"}
	sln := ProjectFile{Path: "MyApp.sln", Kind: "sln"}
	if p, err := PickProject("publish", []ProjectFile{sln, lib, web, test}); err != nil || p.Path != web.Path {
		t.Fatalf("publish: %+v %v", p, err)
	}
	if _, err := PickProject("publish", []ProjectFile{web, api, lib}); err == nil || !strings.Contains(err.Error(), "src/Api/Api.csproj") {
		t.Fatalf("ambiguous publish: %v", err)
	}
	if p, err := PickProject("build", []ProjectFile{sln, web, lib}); err != nil || p.Path != "MyApp.sln" {
		t.Fatalf("build: %+v %v", p, err)
	}
	if p, err := PickProject("test", []ProjectFile{web, test}); err != nil || p.Path != test.Path {
		t.Fatalf("test: %+v %v", p, err)
	}
	if _, err := PickProject("publish", nil); err == nil || !strings.Contains(err.Error(), "没有找到") {
		t.Fatalf("empty: %v", err)
	}
}
