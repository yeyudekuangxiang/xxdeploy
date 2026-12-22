package actions

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"xxdeploy/internal/model"
	"xxdeploy/internal/render"
)

// dotnet 命令统一的环境变量：关闭遥测与首次运行提示、不复用 MSBuild 节点（避免进程残留占用输出管道）。
var dotnetEnv = []string{"MSBUILDDISABLENODEREUSE=1", "DOTNET_CLI_TELEMETRY_OPTOUT=1", "DOTNET_NOLOGO=1", "DOTNET_SKIP_FIRST_TIME_EXPERIENCE=1"}

var runtimeOptions = []Option{
	{"linux-x64", "linux-x64（Linux x64）"},
	{"linux-arm64", "linux-arm64（Linux ARM64）"},
	{"linux-musl-x64", "linux-musl-x64（Alpine Linux x64）"},
	{"win-x64", "win-x64（Windows x64）"},
	{"osx-arm64", "osx-arm64（macOS Apple 芯片）"},
}

var configOptions = []Option{{"Release", "Release（发布）"}, {"Debug", "Debug（调试）"}}

// sourceParam 源码目录：通常选择「拉取代码」产生的 WorkProject。
// 默认值为空：v0.2 的旧步骤没有这个参数，「项目文件」中是完整路径。
var sourceParam = Param{Key: "source", Label: "源码目录", Type: TPath, Accept: OutSource,
	Placeholder: "选择「拉取代码」产生的 WorkProject", Help: "不选择时，在「项目文件」中填写完整路径"}

func projectParam(help string) Param {
	return Param{Key: "project", Label: "项目文件", Type: TPath, Placeholder: "留空自动查找", Help: help}
}

const projectHelp = "相对源码目录的 .csproj 或 .sln 路径，如 src/MyApp/MyApp.csproj；"

var extraArgsParam = Param{Key: "extraArgs", Label: "其他参数", Type: TText, Advanced: true, Placeholder: "如 -p:Version=1.2.3", Help: "追加到命令末尾；含空格的参数用引号包起来"}

var dotnetPublish = &Action{
	ID: "dotnet.publish", Name: "发布", Title: "dotnet 发布", Kind: model.KindLocal,
	Summary: "编译并发布 .NET 项目（dotnet publish），生成部署到服务器的程序文件",
	Behavior: []string{
		"执行前：在源码目录中找到项目文件（未填写时自动选择唯一的 Web 应用 / 可执行项目），显示 .NET SDK 版本",
		"执行：dotnet publish -c 配置 -r 运行时 --self-contained 部署模式 -o 输出目录（默认为本次执行工作目录下的 publish）",
		"执行后：列出生成的每个文件与大小，识别主程序 DLL 与所需的 .NET 运行时；汇总编译警告",
		"产生变量 PublishDir（发布输出目录），「打包」可以直接选择",
		"判断：退出码为 0 且输出目录非空视为成功；失败时列出编译错误并给出原因提示",
	},
	Params: []Param{
		sourceParam,
		projectParam(projectHelp + "留空时自动选择唯一的 Web 应用或可执行项目"),
		{Key: "configuration", Label: "配置", Type: TSelect, Default: "Release", Options: configOptions, AllowCreate: true},
		{Key: "runtime", Label: "目标运行时", Type: TSelect, Default: "linux-x64", Options: runtimeOptions, AllowCreate: true,
			Help: "目标服务器的系统与 CPU 架构；清空表示不指定（可移植发布）"},
		{Key: "selfContained", Label: "部署模式", Type: TSelect, Default: "false", Options: []Option{
			{"false", "框架依赖（目标机需安装 .NET 运行时，包更小）"},
			{"true", "自包含（包含 .NET 运行时，目标机无需安装）"},
		}},
		{Key: "output", Label: "输出目录", Type: TPath, Advanced: true, Placeholder: "留空自动放在本次执行的工作目录下",
			Help: "一般不用填写：每次执行都有独立的输出目录，不会混入上次发布的文件"},
		{Key: "clean", Label: "发布前清空输出目录", Type: TBool, Default: "true", Advanced: true, Help: "指定了固定的输出目录时，避免上次发布残留的文件被一起部署"},
		{Key: "framework", Label: "目标框架", Type: TText, Advanced: true, Placeholder: "如 net8.0", Help: "项目有多个目标框架时必填"},
		{Key: "singleFile", Label: "单文件发布", Type: TBool, Default: "false", Advanced: true, Help: "PublishSingleFile=true，需要指定目标运行时"},
		extraArgsParam,
	},
	Timeout: 1800,
	check: func(c *Check) {
		if c.V.Get("selfContained") == "true" && c.V.Get("runtime") == "" {
			c.Error("params.runtime", "选择了自包含部署，必须指定目标运行时")
		}
		if c.V.Bool("singleFile") && c.V.Get("runtime") == "" {
			c.Error("params.runtime", "使用单文件发布时必须指定目标运行时")
		}
		if _, err := splitArgs(c.V.Raw("extraArgs"), c.Res); err != nil {
			c.Error("params.extraArgs", "的其他参数格式错误：%v", err)
		}
		checkDotnetLocal(c)
		if out := c.V.Get("output"); out != "" && c.V.Bool("clean") {
			base := c.V.Get("source")
			if base == "" && c.V.Get("project") != "" {
				base = filepath.Dir(c.V.Get("project"))
			}
			if why := unsafeLocalDir(out); why != "" {
				c.Error("params.output", "的输出目录 %s %s，不能在发布前清空", c.V.Masked("output"), why)
			} else if base != "" && isWithin(base, out) {
				c.Error("params.output", "的输出目录包含项目源码目录，不能在发布前清空")
			}
		}
	},
	Output: &Output{Name: "PublishDir", Label: "发布输出目录", Kind: OutPublish, Param: "output", Path: "publish"},
	plan: func(p *Plan) {
		args, _ := publishArgs(p.V, p.Res, planProject(p.V))
		note := ""
		if p.V.Get("source") != "" && p.V.Get("project") == "" {
			note = "执行时在源码目录中自动查找项目"
		}
		p.Local(args, note)
	},
	run: runPublish,
}

var dotnetBuild = &Action{
	ID: "dotnet.build", Name: "编译", Title: "dotnet 编译", Kind: model.KindLocal,
	Summary: "编译 .NET 项目或解决方案（dotnet build），用于发布前检查代码能否编译通过",
	Behavior: []string{
		"执行前：在源码目录中找到项目（未填写时优先选根目录下唯一的解决方案）",
		"执行：dotnet build -c 配置",
		"判断：退出码为 0 视为成功；汇总编译错误与警告并给出原因提示",
	},
	Params: []Param{
		sourceParam,
		projectParam(projectHelp + "留空时优先选根目录下唯一的解决方案"),
		{Key: "configuration", Label: "配置", Type: TSelect, Default: "Release", Options: configOptions, AllowCreate: true},
		extraArgsParam,
	},
	Timeout: 1800,
	check: func(c *Check) {
		if _, err := splitArgs(c.V.Raw("extraArgs"), c.Res); err != nil {
			c.Error("params.extraArgs", "的其他参数格式错误：%v", err)
		}
		checkDotnetLocal(c)
	},
	plan: func(p *Plan) {
		args, _ := buildArgs(p.V, p.Res, "build", planProject(p.V))
		p.Local(args, autoNote(p.V))
	},
	run: func(x *Env) Result { return runBuildOrTest(x, "build") },
}

var dotnetTest = &Action{
	ID: "dotnet.test", Name: "测试", Title: "dotnet 测试", Kind: model.KindLocal,
	Summary: "运行单元测试（dotnet test），测试不通过时停止发布",
	Behavior: []string{
		"执行前：在源码目录中找到测试项目（未填写时优先选根目录下唯一的解决方案，其次是唯一的测试项目）",
		"执行：dotnet test -c 配置",
		"执行后：汇总用例总数、通过、失败、跳过数量，列出失败的用例",
		"判断：退出码为 0 视为成功；有失败用例或编译错误时失败",
	},
	Params: []Param{
		sourceParam,
		{Key: "project", Label: "测试项目", Type: TPath, Placeholder: "留空自动查找",
			Help: "相对源码目录的测试项目 .csproj 或解决方案 .sln；留空时优先选根目录下唯一的解决方案"},
		{Key: "configuration", Label: "配置", Type: TSelect, Default: "Release", Options: configOptions, AllowCreate: true},
		{Key: "filter", Label: "用例筛选", Type: TText, Advanced: true, Placeholder: "如 Category!=Integration", Help: "对应 dotnet test --filter"},
		extraArgsParam,
	},
	Timeout: 1800,
	check: func(c *Check) {
		if _, err := splitArgs(c.V.Raw("extraArgs"), c.Res); err != nil {
			c.Error("params.extraArgs", "的其他参数格式错误：%v", err)
		}
		checkDotnetLocal(c)
	},
	plan: func(p *Plan) {
		args, _ := buildArgs(p.V, p.Res, "test", planProject(p.V))
		p.Local(args, autoNote(p.V))
	},
	run: func(x *Env) Result { return runBuildOrTest(x, "test") },
}

func checkDotnetLocal(c *Check) {
	src, proj := c.V.Get("source"), c.V.Get("project")
	if src == "" && proj == "" && c.V.errs["source"] == nil && c.V.errs["project"] == nil {
		c.Error("params.source", "未选择源码目录（或在「项目文件」中填写完整路径）")
	}
	if !c.LookPath {
		return
	}
	if _, err := exec.LookPath("dotnet"); err != nil {
		c.Error("", "：本机找不到 dotnet 命令，请安装 .NET SDK")
	}
	switch {
	case src == "" && proj != "":
		if _, err := os.Stat(proj); err != nil {
			c.Error("params.project", "的项目文件不存在：%s", c.V.Masked("project"))
		}
	case src != "" && !refsRuntime(c.V.Raw("source"), c.Res) && !isDir(src):
		// 源码目录是固定路径（不是本次执行才产生的目录）时检查是否存在
		c.Error("params.source", "的源码目录不存在：%s", c.V.Masked("source"))
	}
}

// refsRuntime 模板是否引用了执行时才产生的目录（步骤输出或 WorkDir）。
func refsRuntime(tpl string, res *render.Resolver) bool {
	for _, r := range render.Refs(tpl) {
		if r.Name == "WorkDir" || res.IsOutput(r.Name) {
			return true
		}
	}
	return false
}

// planProject 试运行时展示的项目路径。
func planProject(v *Values) Pair {
	src, proj := v.Pair("source"), v.Pair("project")
	switch {
	case src.Real == "":
		return proj
	case proj.Real == "":
		return Pair{src.Real + "/<自动查找的项目>", src.Masked + "/<自动查找的项目>"}
	}
	return joinRel(src, proj)
}

func autoNote(v *Values) string {
	if v.Get("source") != "" && v.Get("project") == "" {
		return "执行时在源码目录中自动查找项目"
	}
	return ""
}

func joinRel(base, rel Pair) Pair {
	if filepath.IsAbs(rel.Real) {
		return rel
	}
	r := strings.TrimPrefix(filepath.ToSlash(rel.Real), "./")
	m := strings.TrimPrefix(filepath.ToSlash(rel.Masked), "./")
	return Pair{strings.TrimRight(base.Real, "/\\") + "/" + r, strings.TrimRight(base.Masked, "/\\") + "/" + m}
}

// resolveProject 确定要发布 / 编译 / 测试的项目：选择了源码目录时，「项目文件」是相对路径，留空则自动查找。
func resolveProject(x *Env, verb string) (Pair, Result, bool) {
	src, proj := x.V.Pair("source"), x.V.Pair("project")
	switch {
	case src.Real == "" && proj.Real == "":
		return Pair{}, Failed("请选择源码目录，或填写完整的项目文件路径"), false
	case src.Real == "":
		if _, err := os.Stat(proj.Real); err != nil {
			return Pair{}, Failed("项目文件不存在：%s", proj.Masked), false
		}
		return proj, Result{}, true
	}
	if !isDir(src.Real) {
		return Pair{}, Failed("源码目录不存在：%s（请确认前面的「拉取代码」已成功）", src.Masked), false
	}
	if proj.Real != "" {
		full := joinRel(src, proj)
		if _, err := os.Stat(full.Real); err != nil {
			return Pair{}, Failed("源码目录中没有 %s", proj.Masked), false
		}
		return full, Result{}, true
	}
	x.Info("在源码目录中查找项目……")
	pf, err := PickProject(verb, FindProjects(src.Real))
	if err != nil {
		return Pair{}, Failed("%v", err), false
	}
	x.Info("自动选择：%s", pf.Describe())
	return joinRel(src, P(pf.Path)), Result{}, true
}

// splitArgs 先按空白和引号切分参数模板，再逐个替换变量，变量值中的空格不会被拆开。
func splitArgs(tpl string, res *render.Resolver) ([]Pair, error) {
	words, err := render.SplitWords(tpl)
	if err != nil {
		return nil, err
	}
	out := make([]Pair, 0, len(words))
	for _, w := range words {
		real, masked, err := res.Expand(w, render.ModeRaw)
		if err != nil {
			return nil, err
		}
		out = append(out, Pair{real, masked})
	}
	return out, nil
}

func publishArgs(v *Values, res *render.Resolver, proj Pair) ([]Pair, error) {
	a := []Pair{P("dotnet"), P("publish"), proj, P("-c"), v.Pair("configuration")}
	if v.Get("runtime") != "" {
		a = append(a, P("-r"), v.Pair("runtime"))
	}
	sc := "false"
	if v.Get("selfContained") == "true" {
		sc = "true"
	}
	a = append(a, P("--self-contained"), P(sc))
	if v.Get("framework") != "" {
		a = append(a, P("-f"), v.Pair("framework"))
	}
	a = append(a, P("-o"), v.Pair("output"))
	if v.Bool("singleFile") {
		a = append(a, P("-p:PublishSingleFile=true"))
	}
	extra, err := splitArgs(v.Raw("extraArgs"), res)
	return append(a, extra...), err
}

func buildArgs(v *Values, res *render.Resolver, verb string, proj Pair) ([]Pair, error) {
	a := []Pair{P("dotnet"), P(verb), proj, P("-c"), v.Pair("configuration")}
	if verb == "test" && v.Get("filter") != "" {
		a = append(a, P("--filter"), v.Pair("filter"))
	}
	extra, err := splitArgs(v.Raw("extraArgs"), res)
	return append(a, extra...), err
}

func sdkVersion(x *Env) (string, Result, bool) {
	r := x.Local([]Pair{P("dotnet"), P("--version")}, RunOpts{Silent: true, Capture: true, Env: dotnetEnv})
	if r.Err != nil {
		return "", Failed("本机找不到 dotnet 命令：请安装 .NET SDK（%v）", r.Err), false
	}
	if r.Code != 0 {
		return "", Failed("无法获取 .NET SDK 版本：%s", lastLine(append(r.ErrOut, r.Out...))), false
	}
	return r.Text(), Result{}, true
}

func reportDiagnostics(x *Env, errs, warns []string) {
	if len(errs) > 0 {
		x.FailLine("编译错误 %d 个：", len(errs))
		for i, e := range errs {
			if i == 15 {
				x.FailLine("  ……还有 %d 个错误", len(errs)-15)
				break
			}
			x.FailLine("  %s", e)
		}
	}
	if len(warns) > 0 {
		x.Warn("编译警告 %d 个：", len(warns))
		for i, w := range warns {
			if i == 5 {
				x.Warn("  ……还有 %d 个警告", len(warns)-5)
				break
			}
			x.Warn("  %s", w)
		}
	}
}

func dotnetFailure(what string, code int, errs []string, out []string) Result {
	msg := fmt.Sprintf("%s（退出码 %d）", what, code)
	if len(errs) > 0 {
		msg += fmt.Sprintf("，%d 个编译错误", len(errs))
	}
	if hint := dotnetHint(errs); hint != "" {
		msg += "：" + hint
	} else if len(errs) > 0 {
		msg += "：" + errs[0]
	} else if l := lastLine(out); l != "" {
		msg += "：" + l
	}
	return Failed("%s", msg).WithCode(code)
}

func runPublish(x *Env) Result {
	out := x.V.Pair("output")
	proj, fail, ok := resolveProject(x, "publish")
	if !ok {
		return fail
	}
	x.Info("准备发布 .NET 项目：%s", proj.Masked)
	mode := "框架依赖部署（目标机需安装 .NET 运行时）"
	if x.V.Get("selfContained") == "true" {
		mode = "自包含部署（包含 .NET 运行时）"
	}
	rt := x.V.Get("runtime")
	if rt == "" {
		rt = "不指定（可移植）"
	}
	x.Info("配置 %s · 目标运行时 %s · %s", x.V.Get("configuration"), rt, mode)
	x.Info("输出目录：%s", out.Masked)
	ver, fail, ok := sdkVersion(x)
	if !ok {
		return fail
	}
	x.Info("使用 .NET SDK %s", ver)
	args, err := publishArgs(x.V, x.Res, proj)
	if err != nil {
		return Failed("其他参数格式错误：%v", err)
	}
	if x.V.Bool("clean") && isDir(out.Real) {
		if why := unsafeLocalDir(out.Real); why != "" {
			return Failed("输出目录 %s %s，不能自动清空", out.Masked, why)
		}
		if isWithin(filepath.Dir(proj.Real), out.Real) {
			return Failed("输出目录 %s 包含项目源码，不能自动清空", out.Masked)
		}
		entries, err := os.ReadDir(out.Real)
		if err != nil {
			return Failed("读取输出目录失败：%v", err)
		}
		for _, e := range entries {
			if err := os.RemoveAll(filepath.Join(out.Real, e.Name())); err != nil {
				return Failed("清空输出目录失败：%v", err)
			}
		}
		if len(entries) > 0 {
			x.Info("已清空输出目录（删除了上次发布留下的 %d 个文件或目录）", len(entries))
		}
	}
	x.Info("开始编译并发布……")
	res := x.Local(args, RunOpts{Capture: true, Env: dotnetEnv})
	if res.Err != nil {
		return Failed("dotnet 发布失败：%v", res.Err)
	}
	errs, warns := parseDiagnostics(append(res.Out, res.ErrOut...))
	reportDiagnostics(x, errs, warns)
	if res.Code != 0 {
		return dotnetFailure("dotnet 发布失败", res.Code, errs, append(res.ErrOut, res.Out...))
	}
	files, _, _, total, err := scanDir(out.Real, nil)
	if err != nil {
		return Failed("读取发布目录失败：%v", err).WithCode(0)
	}
	if len(files) == 0 {
		return Failed("发布目录 %s 为空，没有生成任何文件", out.Masked).WithCode(0)
	}
	x.Info("发布输出（%d 个文件，合计 %s）：", len(files), HumanSize(total))
	for _, f := range files {
		x.Out("  %s  （%s）", f.Rel, HumanSize(f.Info.Size()))
	}
	mainDLL := detectMainDLL(out.Real, proj.Real, files)
	if mainDLL != "" {
		x.Info("主程序：%s", mainDLL)
		if fws := runtimeFrameworks(out.Real, mainDLL); len(fws) > 0 && x.V.Get("selfContained") != "true" {
			x.Info("目标机需要安装的运行时：%s", strings.Join(fws, "、"))
		}
	}
	summary := fmt.Sprintf("发布成功：%d 个文件，合计 %s", len(files), HumanSize(total))
	if mainDLL != "" {
		summary += "，主程序 " + mainDLL
	}
	if len(warns) > 0 {
		summary += fmt.Sprintf("（编译警告 %d 个）", len(warns))
	}
	return Done("%s", summary).WithCode(0)
}

func runBuildOrTest(x *Env, verb string) Result {
	proj, fail, ok := resolveProject(x, verb)
	if !ok {
		return fail
	}
	what := map[string]string{"build": "编译", "test": "测试"}[verb]
	x.Info("准备%s：%s（配置 %s）", what, proj.Masked, x.V.Get("configuration"))
	ver, fail, ok := sdkVersion(x)
	if !ok {
		return fail
	}
	x.Info("使用 .NET SDK %s", ver)
	args, err := buildArgs(x.V, x.Res, verb, proj)
	if err != nil {
		return Failed("其他参数格式错误：%v", err)
	}
	x.Info("开始%s……", what)
	res := x.Local(args, RunOpts{Capture: true, Env: dotnetEnv})
	if res.Err != nil {
		return Failed("dotnet %s 失败：%v", verb, res.Err)
	}
	all := append(append([]string{}, res.Out...), res.ErrOut...)
	errs, warns := parseDiagnostics(all)
	reportDiagnostics(x, errs, warns)
	if verb == "build" {
		if res.Code != 0 {
			return dotnetFailure("编译失败", res.Code, errs, all)
		}
		if len(warns) > 0 {
			return Done("编译成功（编译警告 %d 个）", len(warns)).WithCode(0)
		}
		return Done("编译成功，没有警告").WithCode(0)
	}
	ts := parseTests(all)
	if ts.Found {
		x.Info("测试结果：共 %d 个用例，通过 %d 个，失败 %d 个，跳过 %d 个", ts.Total, ts.Passed, ts.Failed, ts.Skipped)
	}
	if len(ts.FailedTests) > 0 {
		x.FailLine("失败的用例：")
		for i, n := range ts.FailedTests {
			if i == 20 {
				x.FailLine("  ……还有 %d 个", len(ts.FailedTests)-20)
				break
			}
			x.FailLine("  %s", n)
		}
	}
	if res.Code != 0 {
		if ts.Found && ts.Failed > 0 {
			return Failed("测试未通过：%d 个用例失败（共 %d 个）%s", ts.Failed, ts.Total, failedSuffix(ts.FailedTests)).WithCode(res.Code)
		}
		return dotnetFailure("测试运行失败", res.Code, errs, all)
	}
	switch {
	case !ts.Found:
		return Done("测试完成（未识别到测试汇总，请查看输出）").WithCode(0)
	case ts.Total == 0:
		x.Warn("没有找到任何测试用例")
		return Done("测试完成：没有找到测试用例").WithCode(0)
	}
	return Done("测试通过：%d 个用例全部通过%s", ts.Passed, skippedSuffix(ts.Skipped)).WithCode(0)
}

func failedSuffix(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return "：" + listPreview(names, 3)
}

func skippedSuffix(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("（跳过 %d 个）", n)
}

// detectMainDLL 根据 *.runtimeconfig.json 找出入口程序集。
func detectMainDLL(out, project string, files []fileEntry) string {
	var cands []string
	for _, f := range files {
		if !strings.Contains(f.Rel, "/") && strings.HasSuffix(f.Rel, ".runtimeconfig.json") {
			dll := strings.TrimSuffix(f.Rel, ".runtimeconfig.json") + ".dll"
			if _, err := os.Stat(filepath.Join(out, dll)); err == nil {
				cands = append(cands, dll)
			}
		}
	}
	if len(cands) == 1 {
		return cands[0]
	}
	want := strings.TrimSuffix(filepath.Base(project), filepath.Ext(project)) + ".dll"
	for _, c := range cands {
		if strings.EqualFold(c, want) {
			return c
		}
	}
	if len(cands) > 0 {
		return cands[0]
	}
	return ""
}

type runtimeConfig struct {
	RuntimeOptions struct {
		Framework  *rcFramework  `json:"framework"`
		Frameworks []rcFramework `json:"frameworks"`
	} `json:"runtimeOptions"`
}

type rcFramework struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// runtimeFrameworks 读取主程序依赖的共享框架（框架依赖部署时目标机需要安装）。
func runtimeFrameworks(out, mainDLL string) []string {
	b, err := os.ReadFile(filepath.Join(out, strings.TrimSuffix(mainDLL, ".dll")+".runtimeconfig.json"))
	if err != nil {
		return nil
	}
	var rc runtimeConfig
	if json.Unmarshal(b, &rc) != nil {
		return nil
	}
	list := rc.RuntimeOptions.Frameworks
	if rc.RuntimeOptions.Framework != nil {
		list = append(list, *rc.RuntimeOptions.Framework)
	}
	var outList []string
	for _, f := range list {
		outList = append(outList, f.Name+" "+f.Version)
	}
	return outList
}

// ProjectInfo 项目文件中的目标框架与 SDK 类型（用于预检目标机的 .NET 运行时、自动查找要发布的项目）。
type ProjectInfo struct {
	Frameworks []string // 如 net8.0
	Web        bool     // Microsoft.NET.Sdk.Web，需要 ASP.NET Core 运行时
	Worker     bool     // Microsoft.NET.Sdk.Worker（后台服务）
	Exe        bool     // OutputType 为 Exe / WinExe
	Test       bool     // 测试项目
}

var tfmMajorRe = regexp.MustCompile(`^net(\d+)\.(\d+)`)

// ReadProject 读取 .csproj 中的 TargetFramework(s)。
func ReadProject(path string) (*ProjectInfo, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Sdk    string `xml:"Sdk,attr"`
		Groups []struct {
			TF         string `xml:"TargetFramework"`
			TFs        string `xml:"TargetFrameworks"`
			OutputType string `xml:"OutputType"`
			IsTest     string `xml:"IsTestProject"`
		} `xml:"PropertyGroup"`
		Items []struct {
			Refs []struct {
				Include string `xml:"Include,attr"`
			} `xml:"PackageReference"`
		} `xml:"ItemGroup"`
	}
	if err := xml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	sdk := strings.TrimSpace(doc.Sdk)
	info := &ProjectInfo{
		Web:    strings.HasPrefix(sdk, "Microsoft.NET.Sdk.Web") || strings.HasPrefix(sdk, "Microsoft.NET.Sdk.BlazorWebAssembly"),
		Worker: strings.HasPrefix(sdk, "Microsoft.NET.Sdk.Worker"),
	}
	for _, g := range doc.Groups {
		for _, s := range strings.Split(g.TF+";"+g.TFs, ";") {
			if s = strings.TrimSpace(s); s != "" {
				info.Frameworks = append(info.Frameworks, s)
			}
		}
		switch strings.ToLower(strings.TrimSpace(g.OutputType)) {
		case "exe", "winexe":
			info.Exe = true
		}
		if strings.EqualFold(strings.TrimSpace(g.IsTest), "true") {
			info.Test = true
		}
	}
	for _, it := range doc.Items {
		for _, r := range it.Refs {
			switch strings.ToLower(r.Include) {
			case "microsoft.net.test.sdk", "xunit", "nunit", "mstest.testframework", "mstest":
				info.Test = true
			}
		}
	}
	return info, nil
}

// RuntimeNeed 返回项目需要的共享框架名与主次版本（如 Microsoft.AspNetCore.App、10.0）。
func (p *ProjectInfo) RuntimeNeed() (name, version string, ok bool) {
	for _, tf := range p.Frameworks {
		m := tfmMajorRe.FindStringSubmatch(tf)
		if m == nil {
			continue
		}
		if major, _ := strconv.Atoi(m[1]); major >= 5 {
			name = "Microsoft.NETCore.App"
			if p.Web {
				name = "Microsoft.AspNetCore.App"
			}
			return name, m[1] + "." + m[2], true
		}
	}
	return "", "", false
}
