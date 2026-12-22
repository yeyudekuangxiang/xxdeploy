// setversion 把版本号写入桌面版的打包元数据：macOS Info.plist、Windows 版本信息与清单、NSIS 安装程序。
//
// 用法（在仓库根目录）：go run ./scripts/setversion 0.5.0
// 也接受 v0.5.0、0.5.0-beta.1。这些文件只接受“数字.数字.数字”，预发布后缀会去掉；
// 页面上显示的完整版本号由构建参数 -X main.version 注入。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
)

var semver = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:[-+][0-9A-Za-z.+-]+)?$`)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "用法：go run ./scripts/setversion <版本号，例如 0.5.0>")
		os.Exit(2)
	}
	m := semver.FindStringSubmatch(strings.TrimSpace(os.Args[1]))
	if m == nil {
		fmt.Fprintf(os.Stderr, "版本号 %q 格式应为 主版本.次版本.修订号，例如 0.5.0 或 v1.2.3-beta.1\n", os.Args[1])
		os.Exit(2)
	}
	v := m[1] + "." + m[2] + "." + m[3]
	steps := []struct {
		file string
		fn   func(string) (string, error)
	}{
		{"build/darwin/Info.plist", func(s string) (string, error) {
			return replaceAll(s, `(<key>CFBundle(?:Short)?VersionString</key>\s*<string>)[^<]*(</string>)`, "${1}"+v+"${2}", 1)
		}},
		{"build/darwin/Info.plist", func(s string) (string, error) {
			return replaceAll(s, `(<key>CFBundleVersion</key>\s*<string>)[^<]*(</string>)`, "${1}"+v+"${2}", 1)
		}},
		{"build/windows/wails.exe.manifest", func(s string) (string, error) {
			// 只改本程序的程序集版本（必须是四段），不动 Common-Controls 等依赖项的版本
			return replaceAll(s, `(<assemblyIdentity type="win32" name="com\.yeyudekuangxiang\.xxdeploy" version=")[^"]*(")`, "${1}"+v+".0${2}", 1)
		}},
		{"build/windows/nsis/wails_tools.nsh", func(s string) (string, error) {
			return replaceAll(s, `(!define INFO_PRODUCTVERSION ")[^"]*(")`, "${1}"+v+"${2}", 1)
		}},
		{"build/windows/info.json", func(s string) (string, error) { return setInfoJSON(s, v) }},
	}
	for _, st := range steps {
		b, err := os.ReadFile(st.file)
		if err != nil {
			fail(err)
		}
		out, err := st.fn(string(b))
		if err != nil {
			fail(fmt.Errorf("%s：%w", st.file, err))
		}
		if err := os.WriteFile(st.file, []byte(out), 0o644); err != nil {
			fail(err)
		}
	}
	fmt.Printf("已把打包元数据的版本号设为 %s\n", v)
}

func replaceAll(s, pattern, repl string, want int) (string, error) {
	re := regexp.MustCompile(pattern)
	if n := len(re.FindAllStringIndex(s, -1)); n < want {
		return "", fmt.Errorf("没有找到版本号（%s）", pattern)
	}
	return re.ReplaceAllString(s, repl), nil
}

// setInfoJSON 更新 Windows 版本信息资源（wails3 generate syso 读取）。
func setInfoJSON(s, v string) (string, error) {
	var doc map[string]map[string]any
	if err := json.Unmarshal([]byte(s), &doc); err != nil {
		return "", err
	}
	fixed := doc["fixed"]
	if fixed == nil {
		return "", fmt.Errorf("缺少 fixed")
	}
	fixed["file_version"], fixed["product_version"] = v, v
	for _, lang := range doc["info"] {
		if strs, ok := lang.(map[string]any); ok {
			strs["FileVersion"], strs["ProductVersion"] = v, v
		}
	}
	b, err := json.MarshalIndent(doc, "", "\t")
	if err != nil {
		return "", err
	}
	return string(b) + "\n", nil
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
