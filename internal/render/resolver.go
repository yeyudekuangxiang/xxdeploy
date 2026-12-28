// Package render 负责模板变量解析、shell 转义与脱敏。
package render

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"xxdeploy/internal/model"
)

// placeholderRe 匹配 {{Name}}、{{ Target.Host }}、{{Name|raw}}。
var placeholderRe = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)?)\s*(?:\|\s*([A-Za-z]+)\s*)?\}\}`)

// VarNameRe 用户变量名规则。
var VarNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Builtins 内置变量名。1.0.3 及以前的 Target.AppDir、Target.ServiceName 在读取流程时改为流程变量（见 model.Pipeline.Normalize）。
var Builtins = []string{
	"ExecutionId", "ExecutionTime", "PipelineName", "WorkDir",
	"Target.Name", "Target.Host", "Target.Port", "Target.User",
}

// IsBuiltin 判断是否为内置变量（含 Target 前缀保留字）。
func IsBuiltin(name string) bool {
	for _, b := range Builtins {
		if b == name {
			return true
		}
	}
	return name == "Target"
}

// Mode 变量插入模式。
type Mode int

const (
	ModeRaw   Mode = iota // 原样插入
	ModeShell             // 按 POSIX shell 规则转义
)

// Ref 模板中的变量引用。
type Ref struct {
	Name   string
	Filter string
}

// Refs 提取模板中的变量引用。
func Refs(tpl string) []Ref {
	var out []Ref
	for _, m := range placeholderRe.FindAllStringSubmatch(tpl, -1) {
		out = append(out, Ref{Name: m[1], Filter: m[2]})
	}
	return out
}

// Env 解析变量所需的上下文。
type Env struct {
	Settings    model.Settings
	ExecutionID string
	ExecTime    time.Time
	LookupEnv   func(string) (string, bool)
	// Server 流程所选的服务器（Target.Host 等内置变量的来源），可为空。
	Server *model.Server
	// WorkDir 本次执行的工作目录；为空时按设置中的工作根目录与执行 ID 计算。
	WorkDir string
	// Outputs 步骤产生的变量：变量名 → 值模板（由 actions.OutputVars 计算）。
	Outputs map[string]string
}

type entry struct {
	def    *model.Variable // 用户变量
	tpl    string          // 步骤输出的模板
	fixed  bool            // 固定值内置变量
	output bool            // 步骤产生的变量
	secret bool

	state  int // 0 未解析，1 解析中，2 已解析
	real   string
	masked string
	err    error
}

// Resolver 变量解析器（单次执行内使用，非并发安全）。
type Resolver struct {
	p    *model.Pipeline
	env  Env
	vars map[string]*entry
}

// NewResolver 创建解析器。
func NewResolver(p *model.Pipeline, env Env) *Resolver {
	if env.LookupEnv == nil {
		env.LookupEnv = os.LookupEnv
	}
	if env.ExecTime.IsZero() {
		env.ExecTime = time.Now()
	}
	env.Settings = env.Settings.WithDefaults()
	r := &Resolver{p: p, env: env, vars: map[string]*entry{}}
	for i := range p.Variables {
		v := &p.Variables[i]
		if v.Name == "" {
			continue
		}
		r.vars[v.Name] = &entry{def: v, secret: v.Secret || v.Source == model.SourceCredential}
	}
	fixed := func(name, val string) { r.vars[name] = &entry{fixed: true, real: val, masked: val} }
	// 步骤输出先登记，用户变量与内置变量同名时以后者为准（校验会报告重名）。
	for name, tpl := range env.Outputs {
		if _, taken := r.vars[name]; !taken && name != "" {
			r.vars[name] = &entry{tpl: tpl, output: true}
		}
	}
	fixed("ExecutionId", env.ExecutionID)
	fixed("ExecutionTime", env.ExecTime.Format("20060102-150405"))
	fixed("PipelineName", p.Name)
	workDir := env.WorkDir
	if workDir == "" && env.Settings.WorkRoot != "" && env.ExecutionID != "" {
		workDir = filepath.Join(env.Settings.WorkRoot, env.ExecutionID)
	}
	fixed("WorkDir", filepath.ToSlash(workDir))
	srv := env.Server
	if srv == nil {
		srv = &model.Server{}
	}
	port := ""
	if srv.Port > 0 {
		port = strconv.Itoa(srv.Port)
	}
	fixed("Target.Name", srv.Name)
	fixed("Target.Host", srv.Host)
	fixed("Target.Port", port)
	fixed("Target.User", srv.User)
	return r
}

// Pipeline 返回解析使用的流程（步骤的参数需要参照其他步骤时使用）。
func (r *Resolver) Pipeline() *model.Pipeline { return r.p }

// Settings 返回解析使用的设置。
func (r *Resolver) Settings() model.Settings { return r.env.Settings }

// Server 返回解析使用的服务器（可能为空）。
func (r *Resolver) Server() *model.Server { return r.env.Server }

// Repo 返回流程附加的代码仓库（不含敏感信息），不存在时返回 nil。
func (r *Resolver) Repo(id string) *model.Repository { return r.p.Repo(id) }

// IsOutput 变量是否由步骤产生。
func (r *Resolver) IsOutput(name string) bool {
	e := r.vars[name]
	return e != nil && e.output
}

// IsSecret 变量是否为敏感变量（按定义判断，不需要取到值）。
func (r *Resolver) IsSecret(name string) bool {
	e := r.vars[name]
	return e != nil && e.secret
}

// ExecTime 执行创建时间。
func (r *Resolver) ExecTime() time.Time { return r.env.ExecTime }

// StepTimeout 返回步骤超时秒数（未设置时使用全局默认）。
func (r *Resolver) StepTimeout(step *model.Step, fallback int) int {
	if step.TimeoutSec > 0 {
		return step.TimeoutSec
	}
	if fallback > 0 {
		return fallback
	}
	return r.env.Settings.DefaultTimeoutSec
}

// Lookup 解析单个变量，返回真实值与脱敏值。
func (r *Resolver) Lookup(name string) (real, masked string, err error) {
	e, err := r.resolve(name)
	if err != nil {
		return "", "", err
	}
	return e.real, e.masked, nil
}

func (r *Resolver) resolve(name string) (*entry, error) {
	e, ok := r.vars[name]
	if !ok {
		return nil, fmt.Errorf("变量未定义: %s", name)
	}
	switch e.state {
	case 2:
		return e, e.err
	case 1:
		return nil, fmt.Errorf("变量循环引用: %s", name)
	}
	e.state = 1
	e.real, e.masked, e.err = r.compute(name, e)
	e.state = 2
	return e, e.err
}

func (r *Resolver) compute(name string, e *entry) (string, string, error) {
	if e.fixed {
		return e.real, e.masked, nil
	}
	if e.def == nil {
		return r.Expand(e.tpl, ModeRaw)
	}
	v := e.def
	var real, masked string
	var err error
	switch v.Source {
	case model.SourcePlain, "":
		real, masked, err = r.Expand(v.Value, ModeRaw)
	case model.SourceEnv:
		envName := strings.TrimSpace(v.Value)
		if envName == "" {
			return "", "", fmt.Errorf("变量 %s 未填写环境变量名", name)
		}
		val, ok := r.env.LookupEnv(envName)
		if !ok {
			return "", "", fmt.Errorf("变量 %s 引用的环境变量 %s 未设置", name, envName)
		}
		real, masked = val, val
	case model.SourceCredential:
		c := r.env.Settings.FindCredential(strings.TrimSpace(v.Value))
		if c == nil {
			return "", "", fmt.Errorf("变量 %s 引用的凭据 %q 不存在（请在设置页配置）", name, v.Value)
		}
		if c.Type != model.CredSecret {
			return "", "", fmt.Errorf("变量 %s 引用的凭据 %s 不是密文类型", name, c.Name)
		}
		val, ok := r.env.LookupEnv(c.EnvVar)
		if !ok || c.EnvVar == "" {
			return "", "", fmt.Errorf("凭据 %s 对应的环境变量 %s 未设置", c.Name, c.EnvVar)
		}
		real, masked = val, val
	default:
		return "", "", fmt.Errorf("变量 %s 的来源 %q 不支持", name, v.Source)
	}
	if e.secret {
		masked = "***"
	}
	return real, masked, err
}

// Expand 替换模板中的变量，同时返回真实结果与脱敏结果。
// 出错时仍尽量完成替换，错误合并返回。
func (r *Resolver) Expand(tpl string, mode Mode) (string, string, error) {
	var rb, mb strings.Builder
	var errs []error
	seen := map[string]bool{}
	addErr := func(err error) {
		if !seen[err.Error()] {
			seen[err.Error()] = true
			errs = append(errs, err)
		}
	}
	last := 0
	for _, m := range placeholderRe.FindAllStringSubmatchIndex(tpl, -1) {
		rb.WriteString(tpl[last:m[0]])
		mb.WriteString(tpl[last:m[0]])
		last = m[1]
		name := tpl[m[2]:m[3]]
		filter := ""
		if m[4] >= 0 {
			filter = tpl[m[4]:m[5]]
		}
		e, err := r.resolve(name)
		if err != nil {
			addErr(err)
			continue
		}
		real, masked := e.real, e.masked
		switch filter {
		case "":
			if mode == ModeShell && NeedsQuote(real) {
				real, masked = Quote(real), Quote(masked)
			}
		case "raw":
		default:
			addErr(fmt.Errorf("不支持的过滤器 |%s（仅支持 |raw）", filter))
		}
		rb.WriteString(real)
		mb.WriteString(masked)
	}
	rb.WriteString(tpl[last:])
	mb.WriteString(tpl[last:])
	return rb.String(), mb.String(), errors.Join(errs...)
}

// Secrets 返回全部敏感变量的真实值（用于输出脱敏）。
func (r *Resolver) Secrets() []string {
	var out []string
	for name, e := range r.vars {
		if !e.secret {
			continue
		}
		if _, err := r.resolve(name); err == nil && e.real != "" {
			out = append(out, e.real)
		}
	}
	return out
}

// Masker 把输出中的敏感值替换为 ***。
type Masker struct {
	repl *strings.Replacer
}

// NewMasker 创建脱敏器；较长的敏感值优先匹配。
func NewMasker(secrets []string) *Masker {
	uniq := map[string]bool{}
	var list []string
	for _, s := range secrets {
		if s != "" && !uniq[s] {
			uniq[s] = true
			list = append(list, s)
		}
	}
	if len(list) == 0 {
		return &Masker{}
	}
	sort.Slice(list, func(i, j int) bool { return len(list[i]) > len(list[j]) })
	pairs := make([]string, 0, len(list)*2)
	for _, s := range list {
		pairs = append(pairs, s, "***")
	}
	return &Masker{repl: strings.NewReplacer(pairs...)}
}

// Mask 执行脱敏。
func (m *Masker) Mask(s string) string {
	if m == nil || m.repl == nil {
		return s
	}
	return m.repl.Replace(s)
}
