package actions

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
)

// ProjectFile 源码中的 .NET 项目或解决方案。
type ProjectFile struct {
	Path       string   `json:"path"` // 相对源码目录，以 / 分隔
	Kind       string   `json:"kind"` // web | worker | exe | lib | test | sln
	Frameworks []string `json:"frameworks"`
}

var kindLabels = map[string]string{
	"web": "Web 应用", "worker": "后台服务", "exe": "控制台程序", "lib": "类库", "test": "测试项目", "sln": "解决方案",
}

// Describe 如“src/MyApp/MyApp.csproj（Web 应用，net8.0）”。
func (p ProjectFile) Describe() string {
	parts := []string{kindLabels[p.Kind]}
	if len(p.Frameworks) > 0 {
		parts = append(parts, strings.Join(p.Frameworks, "、"))
	}
	return p.Path + "（" + strings.Join(parts, "，") + "）"
}

func (p ProjectFile) publishable() bool {
	return p.Kind == "web" || p.Kind == "worker" || p.Kind == "exe"
}

// 查找项目时跳过的目录。
var skipDirs = map[string]bool{
	".git": true, ".svn": true, ".vs": true, ".idea": true, "bin": true, "obj": true,
	"node_modules": true, "packages": true, "TestResults": true, "artifacts": true,
}

// FindProjects 列出目录中的 .NET 项目（最多 6 层、200 个）与根目录下的解决方案。
func FindProjects(root string) []ProjectFile {
	var out []ProjectFile
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root {
				return err
			}
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if p != root && (skipDirs[d.Name()] || strings.Count(rel, "/") >= 6) {
				return filepath.SkipDir
			}
			return nil
		}
		if len(out) >= 200 {
			return filepath.SkipAll
		}
		switch strings.ToLower(filepath.Ext(p)) {
		case ".sln", ".slnx":
			if !strings.Contains(rel, "/") {
				out = append(out, ProjectFile{Path: rel, Kind: "sln", Frameworks: []string{}})
			}
		case ".csproj", ".fsproj", ".vbproj":
			pf := ProjectFile{Path: rel, Kind: "lib", Frameworks: []string{}}
			if info, err := ReadProject(p); err == nil {
				pf.Frameworks = append(pf.Frameworks, info.Frameworks...)
				switch {
				case info.Test:
					pf.Kind = "test"
				case info.Web:
					pf.Kind = "web"
				case info.Worker:
					pf.Kind = "worker"
				case info.Exe:
					pf.Kind = "exe"
				}
			}
			out = append(out, pf)
		}
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].Kind == "sln") != (out[j].Kind == "sln") {
			return out[i].Kind == "sln"
		}
		return out[i].Path < out[j].Path
	})
	return out
}

// PickProject 在源码目录中自动选择项目：
// 发布选唯一的 Web 应用 / 可执行项目；编译、测试优先选根目录下唯一的解决方案。
func PickProject(verb string, list []ProjectFile) (ProjectFile, error) {
	var slns, web, runnable, libs, tests []ProjectFile
	for _, p := range list {
		switch {
		case p.Kind == "sln":
			slns = append(slns, p)
		case p.Kind == "test":
			tests = append(tests, p)
		case p.Kind == "web":
			web = append(web, p)
			runnable = append(runnable, p)
		case p.publishable():
			runnable = append(runnable, p)
		default:
			libs = append(libs, p)
		}
	}
	var cands [][]ProjectFile
	switch verb {
	case "publish":
		cands = [][]ProjectFile{web, runnable}
		if len(runnable) == 0 {
			cands = append(cands, libs)
		}
	case "test":
		cands = [][]ProjectFile{slns, tests}
	default:
		cands = [][]ProjectFile{slns, append(append([]ProjectFile{}, runnable...), libs...)}
	}
	for _, c := range cands {
		if len(c) == 1 {
			return c[0], nil
		}
	}
	if len(list) == 0 {
		return ProjectFile{}, fmt.Errorf("源码目录中没有找到 .csproj 项目文件")
	}
	var shown []ProjectFile
	for _, c := range cands {
		if len(c) > 1 {
			shown = c
			break
		}
	}
	if shown == nil {
		shown = list
	}
	names := make([]string, 0, len(shown))
	for _, p := range shown {
		names = append(names, p.Describe())
	}
	return ProjectFile{}, fmt.Errorf("源码目录中有多个可选的项目，请在「项目文件」中填写其中一个：%s", listPreview(names, 6))
}
