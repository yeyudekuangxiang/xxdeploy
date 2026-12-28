package actions

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"xxdeploy/internal/model"
	"xxdeploy/internal/render"
)

type memLog struct {
	mu    sync.Mutex
	lines []string
}

func (m *memLog) Emit(stream, text string) {
	m.mu.Lock()
	m.lines = append(m.lines, "["+stream+"] "+text)
	m.mu.Unlock()
}

func (m *memLog) Mask(s string) string { return s }

func (m *memLog) text() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.Join(m.lines, "\n")
}

func TestParseSVN(t *testing.T) {
	out := []string{
		"Updating 'wc/myapp':",
		"U    wc/myapp/src/MyApp/Program.cs",
		"A    wc/myapp/src/MyApp/wwwroot/js",
		"A    wc/myapp/src/MyApp/wwwroot/js/app.js",
		"D    wc/myapp/old.txt",
		" U   wc/myapp/src",
		"Updated to revision 4.",
	}
	r := parseSVN(out)
	if r.Revision != "4" || len(r.Updated) != 2 || len(r.Added) != 2 || len(r.Deleted) != 1 || len(r.Conflicts) != 0 {
		t.Fatalf("%+v", r)
	}
	r = parseSVN([]string{"Updating '.':", "C    a.txt", "   C dir", "Summary of conflicts:", "  Text conflicts: 1", "Updated to revision 9."})
	if len(r.Conflicts) != 2 || r.Revision != "9" {
		t.Fatalf("conflicts %+v", r)
	}
	if r := parseSVN([]string{"正在升级 '.':", "版本 12。"}); r.Revision != "12" || r.changed() != 0 {
		t.Fatalf("zh %+v", r)
	}
	if r := parseSVN([]string{"External at revision 3.", "At revision 7."}); r.Revision != "7" {
		t.Fatalf("externals %+v", r)
	}
	if h := svnHint([]string{"svn: E170001: Authentication required for '<svn://x:3690>'"}); !strings.Contains(h, "认证失败") {
		t.Fatal(h)
	}
}

func TestParseDiagnostics(t *testing.T) {
	out := []string{
		"  Determining projects to restore...",
		"/src/MyApp/Program.cs(3,1): error CS1002: ; expected [/src/MyApp/MyApp.csproj]",
		"/src/MyApp/Foo.cs(10,5): warning CS0168: The variable 'ex' is declared but never used [/src/MyApp/MyApp.csproj]",
		"/src/MyApp/Program.cs(3,1): error CS1002: ; expected [/src/MyApp/MyApp.csproj]",
		"/usr/lib/dotnet/sdk/10.0.116/Sdks/Microsoft.NET.Sdk/targets/Microsoft.NET.TargetFrameworkInference.targets(166,5): error NETSDK1045: The current .NET SDK does not support targeting .NET 11.0. [/src/MyApp/MyApp.csproj]",
	}
	errs, warns := parseDiagnostics(out)
	if len(errs) != 2 || len(warns) != 1 {
		t.Fatalf("errs %q warns %q", errs, warns)
	}
	if errs[0] != "Program.cs(3,1): error CS1002: ; expected" {
		t.Fatalf("short %q", errs[0])
	}
	if h := dotnetHint(errs); !strings.Contains(h, "代码编译错误") {
		t.Fatalf("hint %q", h)
	}
	if h := dotnetHint(errs[1:]); !strings.Contains(h, "SDK 版本过低") {
		t.Fatalf("hint %q", h)
	}
}

func TestParseTests(t *testing.T) {
	s := parseTests([]string{
		"  Failed MyApp.Tests.CalcTests.Add [12 ms]",
		"Failed!  - Failed:     1, Passed:    11, Skipped:     0, Total:    12, Duration: 1 s - MyApp.Tests.dll (net10.0)",
		"Passed!  - Failed:     0, Passed:     3, Skipped:     1, Total:     4, Duration: 20 ms - Other.Tests.dll (net10.0)",
	})
	if !s.Found || s.Total != 16 || s.Failed != 1 || s.Passed != 14 || s.Skipped != 1 || len(s.FailedTests) != 1 {
		t.Fatalf("%+v", s)
	}
	s = parseTests([]string{"Test summary: total: 5, failed: 0, succeeded: 5, skipped: 0, duration: 1.2s"})
	if !s.Found || s.Total != 5 || s.Passed != 5 {
		t.Fatalf("new format %+v", s)
	}
}

func TestParseItemize(t *testing.T) {
	c := parseItemize([]string{
		"sending incremental file list",
		".d..t...... ./",
		">fc.t...... MyApp.dll",
		">f+++++++++ wwwroot/js/app.js",
		"cd+++++++++ wwwroot/js/",
		".f..t...... appsettings.json",
		"",
		"sent 432 bytes  received 57 bytes  978.00 bytes/sec",
		"total size is 121,691  speedup is 248.86 (DRY RUN)",
	})
	if len(c.New) != 1 || len(c.Changed) != 1 || len(c.AttrOnly) != 1 || c.NewDirs != 1 || c.New[0] != "wwwroot/js/app.js" {
		t.Fatalf("%+v", c)
	}
	files, total := parseSizes([]string{"  120 ./MyApp.dll", "   30 ./wwwroot/index.html", "  150 total"})
	if len(files) != 2 || total != 150 || files[0].Path != "MyApp.dll" {
		t.Fatalf("%+v %d", files, total)
	}
	st := parseShow([]string{"LoadState=loaded", "ActiveState=active", "SubState=running", "MainPID=584"})
	if !st.active() || st.describe() != "active (running)，主进程 PID 584" {
		t.Fatal(st.describe())
	}
	if ts := parseSystemdTime("Wed 2026-12-16 10:14:45 UTC"); ts.IsZero() || ts.Hour() != 10 {
		t.Fatalf("time %v", ts)
	}
}

func TestMatchKeep(t *testing.T) {
	keep := []string{"appsettings.Production.json", "logs/", "wwwroot/uploads", "*.pdb"}
	for rel, want := range map[string]bool{
		"appsettings.Production.json":        true,
		"config/appsettings.Production.json": true,
		"logs":                               true,
		"wwwroot/uploads":                    true,
		"MyApp.pdb":                          true,
		"MyApp.dll":                          false,
		"wwwroot/index.html":                 false,
	} {
		if got := matchKeep(keep, rel); got != want {
			t.Errorf("matchKeep(%q)=%v want %v", rel, got, want)
		}
	}
	p := pruneCmd(P("/tmp/stage dir"), []string{"appsettings.Production.json", "wwwroot/uploads"})
	if p.Real != `cd '/tmp/stage dir' && find . -mindepth 1 \( -name appsettings.Production.json -o -path ./wwwroot/uploads \) -prune -print -exec rm -rf {} +` {
		t.Fatal(p.Real)
	}
}

func testResolver(vars ...model.Variable) *render.Resolver {
	vars = append(vars,
		model.Variable{Name: "AppDir", Value: "/var/www/myapp", Source: model.SourcePlain},
		model.Variable{Name: "ServiceName", Value: "myapp.service", Source: model.SourcePlain})
	p := &model.Pipeline{Name: "t", Variables: vars, Steps: []model.Step{
		{ID: "pv", Name: "预览覆盖", Action: "remote.preview", Enabled: true, Params: map[string]string{"stage": "/tmp/s", "appDir": "{{AppDir}}"}},
	}}
	return render.NewResolver(p, render.Env{
		ExecutionID: "20250101-000000-abcd", ExecTime: time.Date(2025, 1, 1, 8, 0, 0, 0, time.Local),
		Server:    &model.Server{Name: "app01", Host: "10.0.0.10", Port: 22, User: "deploy"},
		LookupEnv: func(k string) (string, bool) { return map[string]string{"SVN_PASS": "p@ss"}[k], k == "SVN_PASS" },
	})
}

func TestPackage(t *testing.T) {
	src := t.TempDir()
	os.MkdirAll(filepath.Join(src, "wwwroot", "js"), 0o755)
	os.MkdirAll(filepath.Join(src, "empty"), 0o755)
	os.WriteFile(filepath.Join(src, "MyApp.dll"), []byte("dll-content"), 0o644)
	os.WriteFile(filepath.Join(src, "MyApp"), []byte("#!/bin/sh\n"), 0o755)
	os.WriteFile(filepath.Join(src, "MyApp.pdb"), []byte("pdb"), 0o644)
	os.WriteFile(filepath.Join(src, "wwwroot", "js", "app.js"), []byte("js"), 0o644)
	out := filepath.Join(t.TempDir(), "pkg", "myapp.tar.gz")

	a := Get("package.targz")
	step := model.Step{ID: "p", Name: "打包", Action: a.ID, Params: map[string]string{"source": src, "output": out, "exclude": "*.pdb"}}
	res := testResolver()
	v, err := Resolve(a, &step, res)
	if err != nil {
		t.Fatal(err)
	}
	lg := &memLog{}
	x := &Env{Ctx: context.Background(), Step: &step, Action: a, V: v, Res: res, Log: lg}
	r := a.Run(x)
	if !r.OK || !strings.Contains(r.Summary, "3 个文件") {
		t.Fatalf("%+v\n%s", r, lg.text())
	}
	for _, want := range []string{"准备打包目录", "按规则排除 1 项：MyApp.pdb", "[out]   添加 MyApp.dll", "[info] 包文件：", "SHA-256："} {
		if !strings.Contains(lg.text(), want) {
			t.Fatalf("missing %q in log:\n%s", want, lg.text())
		}
	}
	f, _ := os.Open(out)
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	got := map[string]int64{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got[h.Name] = h.Mode
	}
	if _, ok := got["MyApp.pdb"]; ok {
		t.Fatal("excluded file packed")
	}
	for _, name := range []string{"MyApp.dll", "MyApp", "wwwroot/", "wwwroot/js/app.js", "empty/"} {
		if _, ok := got[name]; !ok {
			t.Fatalf("missing %s in %v", name, got)
		}
	}
	if runtime.GOOS != "windows" && got["MyApp"] != 0o755 {
		t.Fatalf("exec bit lost: %o", got["MyApp"])
	}
	if _, err := os.Stat(out + ".part"); err == nil {
		t.Fatal("temp file left behind")
	}
}

func issueText(issues []model.Issue) string {
	var b strings.Builder
	for _, i := range issues {
		b.WriteString(i.Level + ": " + i.Message + "\n")
	}
	return b.String()
}

func TestValidateParams(t *testing.T) {
	res := testResolver(
		model.Variable{Name: "SvnPassword", Value: "SVN_PASS", Source: model.SourceEnv, Secret: true},
		model.Variable{Name: "Plain", Value: "x", Source: model.SourcePlain},
		model.Variable{Name: "Empty", Value: "", Source: model.SourcePlain},
	)
	check := func(id string, params map[string]string, wants ...string) {
		t.Helper()
		a := Get(id)
		step := model.Step{ID: "s", Name: a.Title, Action: id, Params: params, Enabled: true}
		text := issueText(Validate(a, &step, 0, res, false))
		for _, w := range wants {
			if !strings.Contains(text, w) {
				t.Errorf("%s: missing %q in:\n%s", id, w, text)
			}
		}
		if len(wants) == 0 && text != "" {
			t.Errorf("%s: unexpected issues:\n%s", id, text)
		}
	}
	check("svn.update", map[string]string{"path": "/src", "username": "u", "password": "{{SvnPassword}}"})
	check("svn.update", map[string]string{"path": "/src", "username": "u", "password": "{{Plain}}"}, "只能引用敏感变量")
	check("svn.update", map[string]string{"path": "{{Empty}}"}, "引用的变量为空")
	check("svn.update", map[string]string{"path": "{{Missing}}"}, "变量未定义: Missing")
	check("upload.file", map[string]string{"local": "/tmp/a.tgz", "remote": "tmp/a.tgz"}, "必须是目标服务器上的绝对路径")
	check("dotnet.publish", map[string]string{"project": "/src/a.csproj", "configuration": "Release", "runtime": "", "selfContained": "true", "output": "/tmp/xx/out", "clean": "true"}, "必须指定目标运行时")
	check("dotnet.publish", map[string]string{"project": "/src/a.csproj", "configuration": "Release", "runtime": "linux-x64", "selfContained": "false", "output": "/", "clean": "true"}, "不能在发布前清空")
	// 暂存目录与流程中其他步骤（这里是预览覆盖）的应用目录重叠
	check("remote.extract", map[string]string{"package": "/tmp/p.tgz", "stage": "/var/www/myapp/stage"}, "也不能与应用目录 /var/www/myapp 互相包含")
	check("remote.extract", map[string]string{"package": "/tmp/p.tgz", "stage": "/tmp/myapp-upgrade/stage", "keep": "logs/\n../etc"}, "保留文件规则 \"../etc\"")
	check("remote.extract", map[string]string{"package": "/tmp/p.tgz", "stage": "/tmp"}, "不能是一级目录")
	check("service.stop", map[string]string{"service": "myapp.service; rm -rf /", "wait": "30"}, "非法字符")
	check("service.stop", map[string]string{"service": "myapp.service", "wait": "abc"}, "应为整数")
	check("custom.remote", map[string]string{"command": "sudo systemctl stop x; rm -rf /var", "remoteTimeout": "true"}, "没有加 -n", "危险删除", "执行前确认")
	check("custom.remote", map[string]string{"command": "cp -a stage/ {{Empty}}/", "remoteTimeout": "true"}, "引用的变量 Empty 为空")
	check("health.http", map[string]string{"url": "localhost:5000", "expectStatus": "200", "retries": "3", "interval": "1"}, "http:// 或 https://")
}

func TestPlanCommands(t *testing.T) {
	res := testResolver(model.Variable{Name: "SvnPassword", Value: "SVN_PASS", Source: model.SourceEnv, Secret: true})
	cmds := func(id string, params map[string]string) string {
		a := Get(id)
		step := NewStep(id)
		for k, v := range params {
			step.Params[k] = v
		}
		v, err := Resolve(a, &step, res)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		var lines []string
		for _, c := range Commands(a, v, &step, res) {
			lines = append(lines, c.Where+": "+c.Cmd)
		}
		return strings.Join(lines, "\n")
	}
	got := cmds("svn.update", map[string]string{"path": "/src/my app", "username": "deployer", "password": "{{SvnPassword}}"})
	if got != "local: svn update '/src/my app' --non-interactive --username deployer --password '***' --no-auth-cache" {
		t.Fatal(got)
	}
	got = cmds("dotnet.publish", map[string]string{"project": "/src/MyApp.csproj", "output": "/tmp/out", "extraArgs": `-p:Version=1.2.3 "-p:Company=A B"`})
	if got != "local: dotnet publish /src/MyApp.csproj -c Release -r linux-x64 --self-contained false -o /tmp/out -p:Version=1.2.3 '-p:Company=A B'" {
		t.Fatal(got)
	}
	got = cmds("remote.deploy", map[string]string{"stage": "/tmp/myapp-upgrade/stage", "appDir": "{{AppDir}}"})
	if !strings.Contains(got, "remote: sudo -n rsync -a --checksum --itemize-changes /tmp/myapp-upgrade/stage/ /var/www/myapp/") {
		t.Fatal(got)
	}
	got = cmds("service.stop", map[string]string{"service": "{{ServiceName}}"})
	if !strings.HasPrefix(got, "remote: sudo -n systemctl stop myapp.service") {
		t.Fatal(got)
	}
	got = cmds("remote.extract", map[string]string{"package": "/tmp/p.tgz", "stage": "/tmp/myapp-upgrade/stage", "keep": "appsettings.Production.json\nlogs/"})
	if !strings.Contains(got, "-name appsettings.Production.json -o -name logs") {
		t.Fatal(got)
	}
	if got = cmds("remote.extract", map[string]string{"package": "/tmp/p.tgz", "stage": "/tmp/myapp-upgrade/stage"}); strings.Contains(got, "-prune") {
		t.Fatal("no keep files, no prune:", got)
	}
	// 每个操作的默认参数都能生成命令
	for _, tool := range Tools() {
		for _, a := range tool.Actions {
			step := NewStep(a.ID)
			v, _ := Resolve(a, &step, res)
			if a.plan != nil && len(Commands(a, v, &step, res)) == 0 {
				t.Errorf("%s: no commands", a.ID)
			}
			if a.run == nil {
				t.Errorf("%s: no run func", a.ID)
			}
		}
	}
}

func TestLocalRunnerCaptureAndCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	lg := &memLog{}
	x := &Env{Ctx: context.Background(), Log: lg}
	r := x.Local([]Pair{P("sh"), P("-c"), P("echo out1; echo err1 >&2; printf 'a\\r\\nb'; exit 3")}, RunOpts{Capture: true})
	if r.Code != 3 || r.Err != nil || strings.Join(r.Out, "|") != "out1|a|b" || strings.Join(r.ErrOut, "|") != "err1" {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(lg.text(), "[sys] [本机] $ sh -c") || !strings.Contains(lg.text(), "[err] err1") {
		t.Fatal(lg.text())
	}
	ctx, cancel := context.WithCancel(context.Background())
	x = &Env{Ctx: ctx, Log: lg}
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	start := time.Now()
	r = x.Local([]Pair{P("sh"), P("-c"), P("sleep 30")}, RunOpts{Silent: true})
	if r.Err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("cancel: %+v after %v", r, time.Since(start))
	}
	r = (&Env{Ctx: context.Background(), Log: lg}).Local([]Pair{P("no-such-cmd-xxdeploy")}, RunOpts{Silent: true})
	if r.Err == nil || !strings.Contains(r.Err.Error(), "找不到命令") {
		t.Fatalf("not found: %+v", r)
	}
}
