// Package templates 预置发布流程模板。
package templates

import (
	"xxdeploy/internal/actions"
	"xxdeploy/internal/model"
)

// Template 流程模板。
type Template struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Pipeline    *model.Pipeline `json:"pipeline"`
}

// List 返回全部模板。每次调用返回新对象，可放心修改。
func List() []Template {
	const flow = "拉取代码 → dotnet 发布 → 打包 → 上传 → 解压到暂存目录 → 预览覆盖 → 备份 → 停止服务 → 覆盖 → 启动服务 → 检查状态 → 查看日志 → 健康检查"
	return []Template{{
		ID:          "linux-dotnet",
		Name:        "Linux .NET 发布（SVN）",
		Description: "从 SVN 拉取代码：" + flow,
		Pipeline:    LinuxDotnet(),
	}, {
		ID:          "linux-dotnet-git",
		Name:        "Linux .NET 发布（Git）",
		Description: "从 Git 拉取代码：" + flow,
		Pipeline:    LinuxDotnetGit(),
	}}
}

// Get 按 ID 获取模板。
func Get(id string) *Template {
	for _, t := range List() {
		if t.ID == id {
			return &t
		}
	}
	return nil
}

func plain(name, value, desc string) model.Variable {
	return model.Variable{Name: name, Value: value, Source: model.SourcePlain, Description: desc}
}

// step 用预置操作的默认参数创建步骤，再按需覆盖。
func step(id, action string, mod func(s *model.Step)) model.Step {
	s := actions.NewStep(action)
	s.ID = id
	if mod != nil {
		mod(&s)
	}
	return s
}

// LinuxDotnet Linux .NET Web 应用发布模板（需求文档 6.3），代码来自 SVN 仓库。
func LinuxDotnet() *model.Pipeline { return linuxDotnet("svn.checkout") }

// LinuxDotnetGit 与 LinuxDotnet 相同，代码来自 Git 仓库。
func LinuxDotnetGit() *model.Pipeline { return linuxDotnet("git.checkout") }

// linuxDotnet 各步骤之间通过步骤产生的变量衔接：
// 拉取代码 → WorkProject → dotnet 发布 → PublishDir → 打包 → PackageFile → 上传 → RemotePackage → 解压 → RemoteStageDir。
// 本机的目录都在本次执行的工作目录下，每次执行独立，不需要配置。
func linuxDotnet(checkout string) *model.Pipeline {
	steps := []model.Step{
		step("checkout", checkout, nil),
		step("dotnet-publish", "dotnet.publish", func(s *model.Step) { s.Params["source"] = "{{WorkProject}}" }),
		step("package", "package.targz", func(s *model.Step) { s.Params["exclude"] = "*.pdb" }),
		step("upload", model.ActionUpload, nil),
		step("extract", "remote.extract", nil),
		step("preview", "remote.preview", nil),
		step("backup", "remote.backup", nil),
		step("stop", "service.stop", nil),
		step("overwrite", "remote.deploy", func(s *model.Step) { s.Requires = []string{"backup", "stop"} }),
		step("start", "service.start", nil),
		step("status", "service.status", nil),
		step("logs", "service.logs", nil),
		step("health", "health.http", func(s *model.Step) {
			s.Enabled = false
			s.Description = "应用提供健康检查接口时启用，并把检查地址改成实际地址。"
		}),
	}
	return &model.Pipeline{
		Name:        "myapp Linux 发布",
		Description: "Linux .NET Web 应用发布（模板）",
		Enabled:     true,
		Target: model.Target{
			AppDir:      "/var/www/{{AppName}}",
			ServiceName: "{{AppName}}.service",
			Keep:        "appsettings.Production.json",
		},
		Variables: []model.Variable{
			plain("AppName", "myapp", "应用名，用于应用目录、服务名和备份目录名"),
			plain("RemoteTmpDir", "/tmp/{{AppName}}-upgrade", "服务器上的临时目录（上传的包与暂存目录放在这里）"),
		},
		Steps: steps,
	}
}
