package check

import (
	"strings"
	"testing"

	"xxdeploy/internal/actions"
	"xxdeploy/internal/model"
	"xxdeploy/internal/templates"
)

func noEnv(string) (string, bool) { return "", false }

var app01 = &model.Server{ID: "srv_1", Name: "app01", Host: "10.0.0.10", Port: 22, User: "deploy", AuthType: model.AuthAgent}

func hasIssue(issues []model.Issue, level, substr string) bool {
	for _, i := range issues {
		if i.Level == level && strings.Contains(i.Message, substr) {
			return true
		}
	}
	return false
}

var workSettings = model.Settings{WorkRoot: "/data/xxdeploy/work"}

func templateWithRepo(p *model.Pipeline, typ string) *model.Pipeline {
	p.Normalize()
	p.Target.ServerID = app01.ID
	p.Steps[0].Params["repo"] = "repo_1"
	p.Repos = []model.Repository{{ID: "repo_1", Name: "myapp", Type: typ, URL: "https://code.example.com/myapp", AuthType: model.RepoAuthNone}}
	return p
}

func TestTemplateIsValid(t *testing.T) {
	p := templateWithRepo(templates.LinuxDotnet(), model.RepoSVN)
	if len(p.Steps) < 10 {
		t.Fatalf("template has %d steps", len(p.Steps))
	}
	// 未选择代码仓库时给出明确提示
	noRepo := templates.LinuxDotnet()
	noRepo.Normalize()
	if !hasIssue(Validate(noRepo, workSettings, Options{LookupEnv: noEnv, Server: app01}), "error", "未选择代码仓库") {
		t.Fatal("expected missing repository error")
	}
	issues := Validate(p, workSettings, Options{LookupEnv: noEnv, Server: app01})
	if errs := Errors(issues); len(errs) > 0 {
		t.Fatalf("template errors: %+v", errs)
	}
	if len(issues) > 0 {
		t.Fatalf("template warnings: %+v", issues)
	}
	g := templateWithRepo(templates.LinuxDotnetGit(), model.RepoGit)
	if issues := Validate(g, workSettings, Options{LookupEnv: noEnv, Server: app01}); len(issues) > 0 {
		t.Fatalf("git template issues: %+v", issues)
	}
	// SVN 步骤选择了 Git 仓库
	g.Steps[0].Action = "svn.checkout"
	if !hasIssue(Validate(g, workSettings, Options{LookupEnv: noEnv, Server: app01}), "error", "本操作需要 SVN 仓库") {
		t.Fatal("expected repository type error")
	}
	items := DryRun(p, workSettings, noEnv, app01)
	byID := map[string]DryRunItem{}
	for _, it := range items {
		if it.Error != "" {
			t.Fatalf("dry-run %s: %s", it.Name, it.Error)
		}
		if len(it.Commands) == 0 {
			t.Fatalf("dry-run %s: no commands", it.Name)
		}
		byID[it.StepID] = it
	}
	if c := byID["preview"].Commands[0]; c.Where != model.KindRemote || c.Cmd != "rsync -a --checksum --dry-run --itemize-changes /tmp/myapp-upgrade/stage/ /var/www/myapp/" {
		t.Fatalf("preview: %+v", c)
	}
	if c := byID["stop"].Commands[0]; c.Cmd != "sudo -n systemctl stop myapp.service" || byID["stop"].Location != "app01（deploy@10.0.0.10）" {
		t.Fatalf("stop: %+v %s", c, byID["stop"].Location)
	}
	if !byID["stop"].Confirm || !byID["overwrite"].Confirm || !byID["start"].Confirm {
		t.Fatal("critical steps must require confirmation")
	}
	if c := byID["extract"].Commands; !strings.Contains(c[2].Cmd, "-name appsettings.Production.json") {
		t.Fatalf("extract keep: %+v", c)
	}
	// 本机目录都在本次执行的工作目录下，后续步骤直接使用前面步骤产生的变量
	var execDir string
	for _, c := range byID["checkout"].Commands {
		if i := strings.Index(c.Cmd, "/data/xxdeploy/work/"); i >= 0 {
			execDir = strings.Fields(c.Cmd[i:])[0]
		}
	}
	if !strings.HasSuffix(execDir, "-dryrun/workproject") {
		t.Fatalf("checkout dir: %+v", byID["checkout"].Commands)
	}
	base := strings.TrimSuffix(execDir, "/workproject")
	pub := byID["dotnet-publish"].Commands[0].Cmd
	if !strings.Contains(pub, base+"/workproject/<自动查找的项目>") || !strings.Contains(pub, "-o "+base+"/publish") {
		t.Fatalf("publish: %s", pub)
	}
	if c := byID["package"].Commands[0].Cmd; !strings.Contains(c, base+"/publish") || !strings.Contains(c, base+"/package.tar.gz") {
		t.Fatalf("package: %s", c)
	}
	var up []string
	for _, c := range byID["upload"].Commands {
		up = append(up, c.Cmd)
	}
	if c := strings.Join(up, "\n"); !strings.Contains(c, base+"/package.tar.gz") || !strings.Contains(c, "/tmp/myapp-upgrade/package.tar.gz") {
		t.Fatalf("upload: %s", c)
	}
}

func TestOutputVariables(t *testing.T) {
	build := func() *model.Pipeline {
		p := templateWithRepo(templates.LinuxDotnet(), model.RepoSVN)
		return p
	}
	// 引用的变量由后面的步骤产生
	p := build()
	p.Steps[1], p.Steps[2] = p.Steps[2], p.Steps[1]
	if !hasIssue(Validate(p, workSettings, Options{LookupEnv: noEnv, Server: app01}), "error", "PublishDir 由第 3 步「dotnet 发布」产生，本步骤必须排在它后面") {
		t.Fatal("expected ordering error")
	}
	// 产生变量的步骤被禁用
	p = build()
	p.Steps[0].Enabled = false
	if !hasIssue(Validate(p, workSettings, Options{LookupEnv: noEnv, Server: app01}), "error", "WorkProject 由第 1 步「拉取代码」产生，但该步骤已禁用") {
		t.Fatal("expected disabled producer error")
	}
	// 两个步骤产生同名变量（不区分大小写）、与流程变量重名
	p = build()
	extra := actions.NewStep("svn.checkout")
	extra.Output = "workproject"
	extra.Params["repo"] = "repo_1"
	p.Steps = append(p.Steps, extra)
	p.Variables = append(p.Variables, model.Variable{Name: "PackageFile", Value: "/tmp/x.tar.gz", Source: model.SourcePlain})
	issues := Validate(p, workSettings, Options{LookupEnv: noEnv, Server: app01})
	if !hasIssue(issues, "error", "与第 1 步「拉取代码」的重名") || !hasIssue(issues, "error", "PackageFile 与流程中的变量重名") {
		t.Fatalf("expected name conflicts: %+v", issues)
	}
	// 经由流程变量间接引用也会检查顺序
	p = build()
	p.Variables = append(p.Variables, model.Variable{Name: "Proj", Value: "{{PublishDir}}/x", Source: model.SourcePlain})
	p.Steps[1].Params["source"] = "{{Proj}}"
	if !hasIssue(Validate(p, workSettings, Options{LookupEnv: noEnv, Server: app01}), "error", "引用了自己产生的变量 PublishDir") {
		t.Fatal("expected self reference error")
	}
	// 改名后的输出放在小写的同名目录下
	p = build()
	p.Steps[0].Output = "Src"
	p.Steps[1].Params["source"] = "{{Src}}"
	if issues := Validate(p, workSettings, Options{LookupEnv: noEnv, Server: app01}); len(Errors(issues)) > 0 {
		t.Fatalf("rename: %+v", issues)
	}
	if v := actions.OutputVars(p)["Src"]; v != "{{WorkDir}}/src" {
		t.Fatalf("renamed output: %q", v)
	}
}

func TestValidationRules(t *testing.T) {
	p := &model.Pipeline{
		Name:   "x",
		Target: model.Target{ServerID: app01.ID},
		Variables: []model.Variable{
			{Name: "Pwd", Value: "plaintext", Source: model.SourcePlain, Secret: true},
			{Name: "1bad", Value: "x"},
			{Name: "Target", Value: "x"},
			{Name: "Empty", Value: "", Source: model.SourcePlain},
		},
	}
	deploy := actions.NewStep("remote.deploy")
	deploy.ID = "a"
	deploy.Requires = []string{"b"}
	deploy.Params["appDir"] = "{{Empty}}"
	stop := actions.NewStep("service.stop")
	stop.ID = "b"
	stop.Confirm = false
	stop.Params["service"] = "svc"
	custom := actions.NewStep(model.ActionCustomRemote)
	custom.ID = "c"
	custom.Params["command"] = "rm -rf /var"
	unknown := model.Step{ID: "d", Name: "未知", Action: "nope.x", Enabled: true}
	extract := actions.NewStep("remote.extract")
	extract.ID = "e"
	extract.Params = map[string]string{"package": "/tmp/p.tgz", "stage": "/var/www/myapp/tmp", "keep": "/etc/passwd"}
	preview := actions.NewStep("remote.preview")
	preview.ID = "f"
	preview.Params = map[string]string{"stage": "/tmp/stage", "appDir": "/var/www/myapp"}
	p.Steps = []model.Step{deploy, stop, custom, unknown, extract, preview}
	p.Normalize()
	issues := Validate(p, model.Settings{}, Options{LookupEnv: noEnv, Server: app01})
	for _, want := range []struct{ level, msg string }{
		{"error", "不能使用明文来源"},
		{"error", "变量名 \"1bad\" 不合法"},
		{"error", "与内置变量冲突"},
		{"error", "保留文件规则"},
		{"error", "也不能与应用目录 /var/www/myapp 互相包含"},
		{"error", "引用的变量为空"},
		{"warning", "没有填写检查的服务"},
		{"error", "排在它后面"},
		{"error", "危险删除"},
		{"error", "操作 \"nope.x\" 不存在"},
		{"warning", "建议开启「执行前确认」"},
	} {
		if !hasIssue(issues, want.level, want.msg) {
			t.Errorf("missing %s %q in %+v", want.level, want.msg, issues)
		}
	}
	// 有远程步骤但没有选择服务器
	p2 := &model.Pipeline{Name: "y", Steps: []model.Step{actions.NewStep("service.status")}}
	p2.Steps[0].Params["service"] = "svc"
	p2.Normalize()
	if !hasIssue(Validate(p2, model.Settings{}, Options{LookupEnv: noEnv}), "error", "请选择目标服务器") {
		t.Error("expected missing server error")
	}
	p2.Target.ServerID = "srv_gone"
	if !hasIssue(Validate(p2, model.Settings{}, Options{LookupEnv: noEnv}), "error", "已被删除") {
		t.Error("expected deleted server error")
	}
	// 只校验部分步骤时不报流程级问题
	if issues := Validate(p, model.Settings{}, Options{LookupEnv: noEnv, Server: app01, StepIDs: []string{"b"}}); hasIssue(issues, "error", "不能使用明文来源") {
		t.Error("scoped validation should skip pipeline checks")
	}
}

func TestLegacyStepsAreConverted(t *testing.T) {
	p := &model.Pipeline{Name: "old", Steps: []model.Step{
		{ID: "a", Name: "本地", Type: "local", Enabled: true, FileName: "echo", Args: "hi", Env: []model.EnvVar{{Name: "A", Value: "1"}}},
		{ID: "b", Name: "远程", Type: "ssh", Enabled: true, Command: "uptime", RemoteTimeout: true},
		{ID: "c", Name: "上传", Type: "scp", Enabled: true, LocalPath: "/tmp/a", RemotePath: "/tmp/b"},
	}}
	p.Normalize()
	if p.Steps[0].Action != model.ActionCustomLocal || p.Steps[0].Params["file"] != "echo" || p.Steps[0].Params["env"] != "A=1" {
		t.Fatalf("local: %+v", p.Steps[0])
	}
	if p.Steps[1].Action != model.ActionCustomRemote || p.Steps[1].Params["command"] != "uptime" || p.Steps[1].Params["remoteTimeout"] != "true" {
		t.Fatalf("ssh: %+v", p.Steps[1])
	}
	if p.Steps[2].Action != model.ActionUpload || p.Steps[2].Params["remote"] != "/tmp/b" || p.Steps[2].Type != "" {
		t.Fatalf("scp: %+v", p.Steps[2])
	}
}
