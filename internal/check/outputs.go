package check

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"xxdeploy/internal/actions"
	"xxdeploy/internal/model"
	"xxdeploy/internal/render"
)

// validateOutputs 步骤输出的变量名：合法、不与内置变量和流程变量重名、彼此不重名
// （不区分大小写：改名后的默认目录名就是小写的变量名）。
func validateOutputs(c *collector, p *model.Pipeline) {
	vars := map[string]bool{}
	for _, v := range p.Variables {
		vars[v.Name] = true
	}
	seen := map[string]int{}
	for i := range p.Steps {
		st := &p.Steps[i]
		a := actions.Get(st.Action)
		if a == nil || a.Output == nil || st.Output == "" {
			continue
		}
		label := fmt.Sprintf("第 %d 步「%s」", i+1, st.Name)
		name := st.Output
		switch {
		case !render.VarNameRe.MatchString(name):
			c.err(st.ID, "output", "%s的输出变量名 %q 不合法（只能包含字母、数字、下划线，且不能以数字开头）", label, name)
			continue
		case render.IsBuiltin(name):
			c.err(st.ID, "output", "%s的输出变量名 %s 与内置变量冲突", label, name)
			continue
		case vars[name]:
			c.err(st.ID, "output", "%s的输出变量 %s 与流程中的变量重名，请修改其中一个", label, name)
			continue
		}
		if j, dup := seen[strings.ToLower(name)]; dup {
			c.err(st.ID, "output", "%s的输出变量 %s 与第 %d 步「%s」的重名，请改成不同的名称（如 %s2）", label, name, j+1, p.Steps[j].Name, name)
			continue
		}
		seen[strings.ToLower(name)] = i
	}
}

// producers 返回产生各输出变量的步骤下标（重名时取第一个）。
func producers(p *model.Pipeline) map[string]int {
	m := map[string]int{}
	for j := range p.Steps {
		s := &p.Steps[j]
		if s.Output == "" {
			continue
		}
		if a := actions.Get(s.Action); a != nil && a.Output != nil {
			if _, ok := m[s.Output]; !ok {
				m[s.Output] = j
			}
		}
	}
	return m
}

// outputRefs 收集模板引用的输出变量（包括经由流程变量间接引用的）。
func outputRefs(p *model.Pipeline, prod map[string]int, tpls ...string) []string {
	vars := map[string]*model.Variable{}
	for k := range p.Variables {
		vars[p.Variables[k].Name] = &p.Variables[k]
	}
	names := map[string]bool{}
	var collect func(tpl string, depth int)
	collect = func(tpl string, depth int) {
		for _, r := range render.Refs(tpl) {
			if _, ok := prod[r.Name]; ok {
				names[r.Name] = true
				continue
			}
			if v := vars[r.Name]; v != nil && depth < 10 && (v.Source == model.SourcePlain || v.Source == "") {
				collect(v.Value, depth+1)
			}
		}
	}
	for _, t := range tpls {
		collect(t, 0)
	}
	out := make([]string, 0, len(names))
	for n := range names {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// validateRefs 步骤引用的输出变量必须由排在前面、已启用的步骤产生。
func validateRefs(c *collector, p *model.Pipeline, st *model.Step, idx int, a *actions.Action, label string) {
	prod := producers(p)
	tpls := make([]string, 0, len(st.Params))
	for _, pa := range a.Params {
		if v, ok := st.Params[pa.Key]; ok {
			tpls = append(tpls, v)
		} else {
			tpls = append(tpls, pa.Default)
		}
	}
	for _, name := range outputRefs(p, prod, tpls...) {
		j := prod[name]
		ps := &p.Steps[j]
		switch {
		case j == idx:
			c.err(st.ID, "params", "%s引用了自己产生的变量 %s", label, name)
		case j > idx:
			c.err(st.ID, "params", "%s引用的 %s 由第 %d 步「%s」产生，本步骤必须排在它后面", label, name, j+1, ps.Name)
		case !ps.Enabled:
			c.err(st.ID, "params", "%s引用的 %s 由第 %d 步「%s」产生，但该步骤已禁用", label, name, j+1, ps.Name)
		}
	}
}

// sourceCache 「源码目录」引用了拉取代码步骤的输出时，返回该仓库在本机的缓存目录（不存在时为空）。
func sourceCache(p *model.Pipeline, srcTpl, workRoot string) string {
	refs := render.Refs(srcTpl)
	if len(refs) != 1 || workRoot == "" {
		return ""
	}
	j, ok := producers(p)[refs[0].Name]
	if !ok {
		return ""
	}
	a := actions.Get(p.Steps[j].Action)
	id := actions.RepoID(a, &p.Steps[j])
	if id == "" {
		return ""
	}
	dir := actions.CacheDir(workRoot, id)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return ""
	}
	return dir
}

// checkWorkRoot 检查工作根目录可以写入。
func checkWorkRoot(root string) error {
	if strings.TrimSpace(root) == "" {
		return fmt.Errorf("没有设置工作目录")
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("无法创建 %s：%v", root, err)
	}
	f, err := os.CreateTemp(root, ".write-test-*")
	if err != nil {
		return fmt.Errorf("%s 不可写入：%v", root, err)
	}
	name := f.Name()
	f.Close()
	return os.Remove(filepath.Clean(name))
}
