// Package check 提供流程静态校验、试运行、预检与服务器连接测试。
package check

import (
	"fmt"
	"regexp"
	"strings"

	"xxdeploy/internal/actions"
	"xxdeploy/internal/model"
	"xxdeploy/internal/render"
)

// Options 校验选项。
type Options struct {
	// StepIDs 只校验这些步骤（执行前预校验）；为空表示完整校验流程。
	StepIDs   []string
	LookupEnv func(string) (string, bool)
	// LookPath 是否检查本机命令与文件是否存在。
	LookPath bool
	// Server 流程选择的服务器；nil 表示未选择或已被删除。
	Server *model.Server
}

// Errors 过滤出错误级别的问题。
func Errors(issues []model.Issue) []model.Issue {
	var out []model.Issue
	for _, i := range issues {
		if i.Level == "error" {
			out = append(out, i)
		}
	}
	return out
}

type collector struct{ issues []model.Issue }

func (c *collector) err(stepID, field, format string, args ...any) {
	c.issues = append(c.issues, model.Issue{Level: "error", StepID: stepID, Field: field, Message: fmt.Sprintf(format, args...)})
}

func (c *collector) warn(stepID, field, format string, args ...any) {
	c.issues = append(c.issues, model.Issue{Level: "warning", StepID: stepID, Field: field, Message: fmt.Sprintf(format, args...)})
}

var secretNameRe = regexp.MustCompile(`(?i)(pass(word)?|pwd|secret|token)`)

// NewResolver 用流程、设置与服务器创建变量解析器。
func NewResolver(p *model.Pipeline, s model.Settings, srv *model.Server, lookupEnv func(string) (string, bool), execID string) *render.Resolver {
	return actions.NewResolver(p, render.Env{Settings: s, ExecutionID: execID, LookupEnv: lookupEnv, Server: srv})
}

// UsesRemote 是否有启用的步骤需要在服务器上执行。
func UsesRemote(p *model.Pipeline) bool {
	for _, s := range p.Steps {
		if a := actions.Get(s.Action); s.Enabled && a != nil && a.Remote() {
			return true
		}
	}
	return false
}

// Validate 静态校验流程。
func Validate(p *model.Pipeline, s model.Settings, opt Options) []model.Issue {
	c := &collector{}
	s = s.WithDefaults()
	full := len(opt.StepIDs) == 0
	scope := map[string]bool{}
	for _, id := range opt.StepIDs {
		scope[id] = true
	}
	r := NewResolver(p, s, opt.Server, opt.LookupEnv, "check")

	if full {
		validatePipeline(c, p, s, r)
		validateOutputs(c, p)
	}

	ids := map[string]int{}
	for i, st := range p.Steps {
		if _, dup := ids[st.ID]; dup && full {
			c.err(st.ID, "id", "步骤 ID %q 重复", st.ID)
		}
		ids[st.ID] = i
	}

	needRemote := false
	for i := range p.Steps {
		st := &p.Steps[i]
		if !st.Enabled || (!full && !scope[st.ID]) {
			continue
		}
		label := fmt.Sprintf("第 %d 步「%s」", i+1, st.Name)
		if strings.TrimSpace(st.Name) == "" {
			c.err(st.ID, "name", "第 %d 步未填写名称", i+1)
		}
		a := actions.Get(st.Action)
		if a == nil {
			c.err(st.ID, "action", "%s的操作 %q 不存在", label, st.Action)
			continue
		}
		if a.Remote() {
			needRemote = true
		}
		c.issues = append(c.issues, actions.Validate(a, st, i, r, opt.LookPath)...)
		validateControl(c, p, st, i, ids, a, label)
		validateRefs(c, p, st, i, a, label)
	}

	if needRemote {
		switch {
		case opt.Server == nil && p.Target.ServerID != "":
			c.err("", "target.serverId", "流程选择的服务器已被删除，请重新选择目标服务器")
		case opt.Server == nil:
			c.err("", "target.serverId", "流程包含在服务器上执行的步骤，请选择目标服务器")
		}
	}
	return c.issues
}

func validatePipeline(c *collector, p *model.Pipeline, s model.Settings, r *render.Resolver) {
	if strings.TrimSpace(p.Name) == "" {
		c.err("", "name", "流程名称不能为空")
	}
	if len(p.Steps) == 0 {
		c.err("", "steps", "流程至少需要一个步骤")
	}
	for _, k := range p.Target.KeepList() {
		if strings.HasPrefix(k, "/") || strings.Contains(k, "..") {
			c.err("", "target.keep", "保留文件规则 %q 应为应用目录内的相对路径", k)
		}
	}
	seen := map[string]bool{}
	for _, v := range p.Variables {
		field := "variables." + v.Name
		switch {
		case v.Name == "":
			c.err("", "variables", "存在未填写名称的变量")
			continue
		case !render.VarNameRe.MatchString(v.Name):
			c.err("", field, "变量名 %q 不合法（只能包含字母、数字、下划线，且不能以数字开头）", v.Name)
			continue
		case render.IsBuiltin(v.Name):
			c.err("", field, "变量名 %q 与内置变量冲突", v.Name)
			continue
		case seen[v.Name]:
			c.err("", field, "变量名 %q 重复", v.Name)
			continue
		}
		seen[v.Name] = true
		switch v.Source {
		case model.SourcePlain, "":
			if v.Secret {
				c.err("", field, "敏感变量 %s 不能使用明文来源，请改为环境变量或凭据引用", v.Name)
				continue
			}
			if secretNameRe.MatchString(v.Name) && strings.TrimSpace(v.Value) != "" {
				c.warn("", field, "变量 %s 疑似密码或令牌，建议标记为敏感并改用环境变量或凭据引用", v.Name)
			}
		case model.SourceEnv:
			if strings.TrimSpace(v.Value) == "" {
				c.err("", field, "变量 %s 来源为环境变量，但未填写环境变量名", v.Name)
				continue
			}
		case model.SourceCredential:
			cred := s.FindCredential(strings.TrimSpace(v.Value))
			if cred == nil {
				c.err("", field, "变量 %s 引用的凭据 %q 不存在（请在设置页配置）", v.Name, v.Value)
				continue
			}
			if cred.Type != model.CredSecret {
				c.err("", field, "变量 %s 引用的凭据 %s 不是密文类型", v.Name, cred.Name)
				continue
			}
		default:
			c.err("", field, "变量 %s 的来源 %q 不支持", v.Name, v.Source)
			continue
		}
		if _, _, err := r.Lookup(v.Name); err != nil {
			c.err("", field, "%v", err)
		}
	}
}

func validateControl(c *collector, p *model.Pipeline, st *model.Step, idx int, ids map[string]int, a *actions.Action, label string) {
	if st.TimeoutSec < 0 {
		c.err(st.ID, "timeoutSec", "%s的超时秒数不能为负数", label)
	}
	for _, rid := range st.Requires {
		j, ok := ids[rid]
		switch {
		case !ok:
			c.err(st.ID, "requires", "%s的前置步骤 %q 不存在", label, rid)
		case rid == st.ID:
			c.err(st.ID, "requires", "%s不能把自己设为前置步骤", label)
		case j > idx:
			c.err(st.ID, "requires", "%s的前置步骤「%s」排在它后面，前置步骤必须先执行", label, p.Steps[j].Name)
		case !p.Steps[j].Enabled:
			c.warn(st.ID, "requires", "%s的前置步骤「%s」已禁用，本步骤将无法执行", label, p.Steps[j].Name)
		}
	}
	if a.Custom {
		for _, code := range st.SuccessCodes {
			if code < 0 || code > 255 {
				c.err(st.ID, "successCodes", "%s的成功退出码 %d 不在 0-255 范围内", label, code)
			}
		}
		if st.VersionPattern != "" {
			if _, err := regexp.Compile(st.VersionPattern); err != nil {
				c.err(st.ID, "versionPattern", "%s的版本提取正则不合法：%v", label, err)
			}
		}
	}
	switch st.Action {
	case "service.stop", "service.start", "remote.deploy":
		if !st.Confirm {
			c.warn(st.ID, "confirm", "%s会影响线上服务，建议开启「执行前确认」", label)
		}
	}
}
