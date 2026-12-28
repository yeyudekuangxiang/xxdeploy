// Package actions 预置的步骤操作：SVN、dotnet、打包、上传、远程文件、systemd 服务、健康检查与自定义命令。
//
// 每个操作定义参数表单、执行过程、中文提示与成败判断，流程步骤只需选择操作并填写参数。
package actions

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"xxdeploy/internal/model"
	"xxdeploy/internal/render"
)

// ParamType 参数类型（决定前端控件与校验规则）。
type ParamType string

const (
	TText     ParamType = "text"
	TPath     ParamType = "path"
	TTextarea ParamType = "textarea"
	TSelect   ParamType = "select"
	TBool     ParamType = "bool"
	TNumber   ParamType = "number"
	TSecret   ParamType = "secret" // 只能填写敏感变量引用，如 {{SvnPassword}}
	TRepo     ParamType = "repo"   // 选择「代码仓库」中配置的仓库（值为仓库 ID）
)

// 步骤输出的种类：参数的 Accept 与之匹配时，前端优先推荐这类变量。
const (
	OutSource     = "source"     // 拉取的源码目录
	OutPublish    = "publish"    // 发布输出目录
	OutPackage    = "package"    // 本机包文件
	OutRemoteFile = "remoteFile" // 服务器上的文件
	OutRemoteDir  = "remoteDir"  // 服务器上的目录
)

// Output 步骤产生的变量：后续步骤的参数可以直接选择它，不用关心实际路径。
type Output struct {
	Name   string `json:"name"`  // 默认变量名，如 WorkProject
	Label  string `json:"label"` // 说明，如 拉取的源码目录
	Kind   string `json:"kind"`
	Remote bool   `json:"remote,omitempty"`
	// Param 变量值取自该参数（参数为空时使用 Path）。
	Param string `json:"param,omitempty"`
	// Path 本次执行工作目录下的默认名称，如 workproject；变量改名后使用小写的变量名（加上 Ext）。
	Path string `json:"path,omitempty"`
	Ext  string `json:"ext,omitempty"`
}

// Option 下拉选项。
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Param 操作参数。
type Param struct {
	Key         string    `json:"key"`
	Label       string    `json:"label"`
	Type        ParamType `json:"type"`
	Default     string    `json:"default"`
	Required    bool      `json:"required"`
	Options     []Option  `json:"options,omitempty"`
	AllowCreate bool      `json:"allowCreate,omitempty"`
	Placeholder string    `json:"placeholder,omitempty"`
	Help        string    `json:"help,omitempty"`
	Advanced    bool      `json:"advanced,omitempty"`
	// Remote 目标服务器上的路径，必须是绝对路径。
	Remote bool `json:"remote,omitempty"`
	// Shell 变量按 shell 规则自动转义（自定义远程命令）。
	Shell bool `json:"shell,omitempty"`
	// Accept 可以从前面步骤产生的这类变量中选择（见 Out* 常量）。
	Accept string `json:"accept,omitempty"`
	// RepoType TRepo 参数可选的仓库类型（svn / git）。
	RepoType string `json:"repoType,omitempty"`
	Min      int    `json:"min,omitempty"`
	Max      int    `json:"max,omitempty"`
	// Inherit 在页面上新建步骤时，沿用前面步骤中同名参数的值（如服务名、应用目录）。
	Inherit bool `json:"inherit,omitempty"`
}

// Action 预置操作。
type Action struct {
	ID       string   `json:"id"`
	Tool     string   `json:"tool"`
	Name     string   `json:"name"`
	Title    string   `json:"title"`
	Kind     string   `json:"kind"` // local | remote
	Summary  string   `json:"summary"`
	Behavior []string `json:"behavior"`
	Params   []Param  `json:"params"`
	Timeout  int      `json:"timeout"`
	Confirm  bool     `json:"confirm"`
	// Custom 自定义命令：支持成功退出码、版本提取正则。
	Custom bool `json:"custom"`
	// Output 步骤产生的变量（可为空）。
	Output *Output `json:"output,omitempty"`
	// Hidden 旧版操作：已有步骤照常执行，但不再出现在添加步骤的菜单中。
	Hidden bool `json:"hidden,omitempty"`

	check func(c *Check)
	plan  func(p *Plan)
	run   func(x *Env) Result
}

// Param 按 key 查找参数定义。
func (a *Action) Param(key string) *Param {
	for i := range a.Params {
		if a.Params[i].Key == key {
			return &a.Params[i]
		}
	}
	return nil
}

// Defaults 返回参数默认值（新建步骤时填入表单）。
func (a *Action) Defaults() map[string]string {
	m := make(map[string]string, len(a.Params))
	for _, p := range a.Params {
		m[p.Key] = p.Default
	}
	return m
}

// Remote 是否在目标服务器执行。
func (a *Action) Remote() bool { return a.Kind == model.KindRemote }

// Tool 工具分组（选择步骤时的第一级）。
type Tool struct {
	ID      string    `json:"id"`
	Label   string    `json:"label"`
	Actions []*Action `json:"actions"`
}

var (
	tools    []*Tool
	registry = map[string]*Action{}
)

func addTool(id, label string, acts ...*Action) {
	t := &Tool{ID: id, Label: label}
	for _, a := range acts {
		a.Tool = id
		if a.Kind == "" {
			a.Kind = model.KindLocal
		}
		if a.Behavior == nil {
			a.Behavior = []string{}
		}
		if _, dup := registry[a.ID]; dup {
			panic("重复的操作 " + a.ID)
		}
		registry[a.ID] = a
		t.Actions = append(t.Actions, a)
	}
	tools = append(tools, t)
}

// Tools 返回全部工具分组与操作（前端选择步骤使用）。
func Tools() []*Tool { return tools }

// Get 按 ID 查找操作。
func Get(id string) *Action { return registry[id] }

// legacyLabels v0.1 的步骤类型（旧执行记录中仍会出现）。
var legacyLabels = map[string]string{"local": "本地命令（旧版）", "ssh": "SSH 远程命令（旧版）", "scp": "SCP 上传（旧版）"}

// Label 返回“工具 · 操作”形式的名称。
func Label(id string) string {
	a := registry[id]
	if a == nil {
		if l, ok := legacyLabels[id]; ok {
			return l
		}
		return id
	}
	for _, t := range tools {
		if t.ID == a.Tool {
			return t.Label + " · " + a.Name
		}
	}
	return a.Name
}

// NewStep 用操作的默认参数创建步骤。
func NewStep(id string) model.Step {
	a := Get(id)
	if a == nil {
		panic("未知操作 " + id)
	}
	s := model.Step{
		ID: model.NewID("s"), Name: a.Title, Action: a.ID, Params: a.Defaults(),
		Enabled: true, TimeoutSec: a.Timeout, Confirm: a.Confirm,
	}
	if a.Output != nil {
		s.Output = a.Output.Name
	}
	return s
}

// RepoParam 返回操作中选择代码仓库的参数（没有时返回 nil）。
func (a *Action) RepoParam() *Param {
	for i := range a.Params {
		if a.Params[i].Type == TRepo {
			return &a.Params[i]
		}
	}
	return nil
}

// RepoID 返回步骤选择的代码仓库 ID。
func RepoID(a *Action, s *model.Step) string {
	if p := a.RepoParam(); p != nil {
		return strings.TrimSpace(s.Params[p.Key])
	}
	return ""
}

// autoPath 步骤输出在本次执行工作目录下的默认位置。
func autoPath(a *Action, s *model.Step) string {
	o := a.Output
	name := o.Path
	if s.Output != "" && s.Output != o.Name {
		name = strings.ToLower(s.Output) + o.Ext
	}
	return "{{WorkDir}}/" + name
}

// OutputTemplate 返回步骤输出变量的值模板；步骤不产生变量时返回空。
func OutputTemplate(a *Action, s *model.Step) string {
	o := a.Output
	if o == nil || s.Output == "" {
		return ""
	}
	if o.Param != "" {
		tpl, ok := s.Params[o.Param]
		if !ok {
			if p := a.Param(o.Param); p != nil {
				tpl = p.Default
			}
		}
		if strings.TrimSpace(tpl) != "" {
			return strings.TrimSpace(tpl)
		}
	}
	if o.Path == "" {
		return ""
	}
	return autoPath(a, s)
}

// OutputVars 返回流程中所有步骤产生的变量（变量名 → 值模板），供变量解析器使用。
func OutputVars(p *model.Pipeline) map[string]string {
	m := map[string]string{}
	for i := range p.Steps {
		s := &p.Steps[i]
		a := Get(s.Action)
		if a == nil || s.Output == "" {
			continue
		}
		if _, dup := m[s.Output]; dup {
			continue // 重名由校验报告，这里取第一个
		}
		if tpl := OutputTemplate(a, s); tpl != "" {
			m[s.Output] = tpl
		}
	}
	return m
}

// NewResolver 创建包含步骤输出变量的解析器。
func NewResolver(p *model.Pipeline, env render.Env) *render.Resolver {
	env.Outputs = OutputVars(p)
	return render.NewResolver(p, env)
}

// ---------- 参数值 ----------

// Pair 同一个值的真实内容与脱敏后的展示内容。
type Pair struct {
	Real   string
	Masked string
}

// P 不含敏感信息的值。
func P(s string) Pair { return Pair{s, s} }

// Values 解析后的参数。
type Values struct {
	act  *Action
	step *model.Step
	real map[string]string
	mask map[string]string
	errs map[string]error
	out  Pair
}

// Resolve 用流程变量解析步骤参数；未填写的参数使用默认值。
func Resolve(a *Action, step *model.Step, res *render.Resolver) (*Values, error) {
	v := &Values{act: a, step: step, real: map[string]string{}, mask: map[string]string{}, errs: map[string]error{}}
	var errs []error
	for _, p := range a.Params {
		tpl, ok := step.Params[p.Key]
		if !ok {
			tpl = p.Default
		}
		if a.Output != nil && a.Output.Param == p.Key && a.Output.Path != "" && strings.TrimSpace(tpl) == "" {
			// 输出位置留空：自动放在本次执行的工作目录下
			tpl = autoPath(a, step)
		}
		mode := render.ModeRaw
		if p.Shell {
			mode = render.ModeShell
		}
		real, masked, err := res.Expand(tpl, mode)
		if err != nil {
			errs = append(errs, fmt.Errorf("参数「%s」：%w", p.Label, err))
			v.errs[p.Key] = err
		}
		if p.Type != TTextarea {
			real, masked = strings.TrimSpace(real), strings.TrimSpace(masked)
		}
		v.real[p.Key], v.mask[p.Key] = real, masked
	}
	if o := a.Output; o != nil {
		tpl := OutputTemplate(a, step)
		if tpl == "" && o.Path != "" {
			tpl = autoPath(a, step) // 未设置输出变量名时仍放在默认位置
		}
		if tpl != "" {
			real, masked, err := res.Expand(tpl, render.ModeRaw)
			if err != nil && o.Param == "" {
				errs = append(errs, fmt.Errorf("输出目录：%w", err))
			}
			v.out = Pair{strings.TrimSpace(real), strings.TrimSpace(masked)}
		}
	}
	return v, errors.Join(errs...)
}

// Out 步骤输出的位置（如拉取代码的目录），步骤没有输出时为空。
func (v *Values) Out() Pair { return v.out }

// Get 真实值。
func (v *Values) Get(k string) string { return v.real[k] }

// Masked 脱敏后的值。
func (v *Values) Masked(k string) string { return v.mask[k] }

// Pair 真实值与脱敏值。
func (v *Values) Pair(k string) Pair { return Pair{v.real[k], v.mask[k]} }

// Bool 布尔参数。
func (v *Values) Bool(k string) bool { return strings.EqualFold(v.real[k], "true") }

// Int 数字参数，无效时返回默认值。
func (v *Values) Int(k string) int {
	if n, err := strconv.Atoi(v.real[k]); err == nil {
		return n
	}
	if p := v.act.Param(k); p != nil {
		if n, err := strconv.Atoi(p.Default); err == nil {
			return n
		}
	}
	return 0
}

// Lines 多行参数（去掉空行与注释）。
func (v *Values) Lines(k string) []string { return model.Lines(v.real[k]) }

// Raw 未解析的参数模板。
func (v *Values) Raw(k string) string {
	if s, ok := v.step.Params[k]; ok {
		return s
	}
	if p := v.act.Param(k); p != nil {
		return p.Default
	}
	return ""
}

// ---------- 执行结果 ----------

// Result 步骤执行结果。
type Result struct {
	OK       bool
	ExitCode *int
	Error    string // 失败原因
	Summary  string // 成功摘要（显示在步骤列表与日志末尾）
}

// Done 成功。
func Done(format string, args ...any) Result {
	return Result{OK: true, Summary: fmt.Sprintf(format, args...)}
}

// Failed 失败。
func Failed(format string, args ...any) Result {
	return Result{Error: fmt.Sprintf(format, args...)}
}

// WithCode 附带退出码。
func (r Result) WithCode(code int) Result {
	r.ExitCode = &code
	return r
}

// ---------- 展示用命令 ----------

// Cmd 步骤将执行的一条命令（已脱敏）。
type Cmd struct {
	Where string `json:"where"` // local | remote | builtin
	Cmd   string `json:"cmd"`
	Note  string `json:"note,omitempty"`
}

// Plan 生成展示用命令的上下文。
type Plan struct {
	V        *Values
	Step     *model.Step
	Res      *render.Resolver
	Root     bool // 服务器用户为 root，不需要 sudo
	cmds     []Cmd
	planErrs []string
}

func (p *Plan) add(where, cmd, note string) { p.cmds = append(p.cmds, Cmd{where, cmd, note}) }

// Local 本机命令。
func (p *Plan) Local(argv []Pair, note string) { p.add(model.KindLocal, displayArgv(argv, true), note) }

// Remote 服务器命令。
func (p *Plan) Remote(cmd Pair, note string) { p.add(model.KindRemote, cmd.Masked, note) }

// Builtin 内置处理（不调用外部命令）。
func (p *Plan) Builtin(desc string) { p.add("builtin", desc, "") }

// Sudo 需要 root 权限时的前缀。
func (p *Plan) Sudo() string {
	if p.Root {
		return ""
	}
	return "sudo -n "
}

// Commands 返回操作将执行的命令列表。
func Commands(a *Action, v *Values, step *model.Step, res *render.Resolver) []Cmd {
	p := &Plan{V: v, Step: step, Res: res}
	if srv := res.Server(); srv != nil && srv.User == "root" {
		p.Root = true
	}
	if a.plan != nil {
		a.plan(p)
	}
	if p.cmds == nil {
		return []Cmd{}
	}
	return p.cmds
}

// ---------- 参数校验 ----------

// Check 操作参数校验上下文。
type Check struct {
	V        *Values
	Step     *model.Step
	Res      *render.Resolver
	LookPath bool
	issues   []model.Issue
	label    string
}

func (c *Check) add(level, field, format string, args ...any) {
	c.issues = append(c.issues, model.Issue{Level: level, StepID: c.Step.ID, Field: field, Message: c.label + fmt.Sprintf(format, args...)})
}

// Error 添加错误。
func (c *Check) Error(field, format string, args ...any) { c.add("error", field, format, args...) }

// Warn 添加警告。
func (c *Check) Warn(field, format string, args ...any) { c.add("warning", field, format, args...) }

// Validate 校验步骤参数：必填、类型、远程路径，以及各操作自己的规则。
func Validate(a *Action, step *model.Step, idx int, res *render.Resolver, lookPath bool) []model.Issue {
	c := &Check{Step: step, Res: res, LookPath: lookPath, label: fmt.Sprintf("第 %d 步「%s」", idx+1, step.Name)}
	v, err := Resolve(a, step, res)
	if err != nil {
		for _, line := range strings.Split(err.Error(), "\n") {
			c.Error("", "%s", line)
		}
	}
	c.V = v
	for _, p := range a.Params {
		val := v.Get(p.Key)
		field := "params." + p.Key
		if v.errs[p.Key] != nil {
			continue
		}
		if p.Required && val == "" {
			if raw := v.Raw(p.Key); raw != "" && len(render.Refs(raw)) > 0 {
				c.Error(field, "的参数「%s」引用的变量为空（%s）", p.Label, strings.TrimSpace(raw))
			} else if p.Type == TRepo {
				c.Error(field, "未选择代码仓库（在左侧「代码仓库」中添加后选择）")
			} else {
				c.Error(field, "未填写参数「%s」", p.Label)
			}
			continue
		}
		if val == "" {
			continue
		}
		switch p.Type {
		case TNumber:
			n, err := strconv.Atoi(val)
			switch {
			case err != nil:
				c.Error(field, "的参数「%s」应为整数", p.Label)
			case p.Min != 0 && n < p.Min, p.Max != 0 && n > p.Max:
				c.Error(field, "的参数「%s」应在 %d 到 %d 之间", p.Label, p.Min, p.Max)
			}
		case TBool:
			if val != "true" && val != "false" {
				c.Error(field, "的参数「%s」应为 true 或 false", p.Label)
			}
		case TSelect:
			if !p.AllowCreate && !hasOption(p.Options, val) {
				c.Error(field, "的参数「%s」取值 %q 不在可选范围内", p.Label, val)
			}
		case TSecret:
			if !isSecretRef(v.Raw(p.Key), res) {
				c.Error(field, "的参数「%s」只能引用敏感变量（如 {{SvnPassword}}），不能直接填写明文", p.Label)
			}
		case TRepo:
			switch repo := res.Repo(val); {
			case repo == nil:
				c.Error(field, "选择的代码仓库已被删除，请重新选择")
			case p.RepoType != "" && repo.Type != p.RepoType:
				c.Error(field, "选择的代码仓库「%s」是 %s 仓库，本操作需要 %s 仓库", repo.Name, repo.TypeLabel(), (&model.Repository{Type: p.RepoType}).TypeLabel())
			}
		}
		if p.Remote {
			if !strings.HasPrefix(val, "/") {
				c.Error(field, "的参数「%s」必须是目标服务器上的绝对路径（以 / 开头），当前为 %s", p.Label, val)
			} else if strings.ContainsAny(val, "\n\r") {
				c.Error(field, "的参数「%s」不能包含换行", p.Label)
			}
		}
	}
	if err == nil && a.check != nil {
		a.check(c)
	}
	return c.issues
}

func hasOption(opts []Option, v string) bool {
	for _, o := range opts {
		if o.Value == v {
			return true
		}
	}
	return false
}

// isSecretRef 判断模板是否只引用了敏感变量。
func isSecretRef(tpl string, res *render.Resolver) bool {
	tpl = strings.TrimSpace(tpl)
	refs := render.Refs(tpl)
	if len(refs) != 1 || !strings.HasPrefix(tpl, "{{") || !strings.HasSuffix(tpl, "}}") {
		return false
	}
	return res.IsSecret(refs[0].Name)
}
