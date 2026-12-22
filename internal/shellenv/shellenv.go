// Package shellenv 补全从访达 / 程序坞启动时缺少的环境变量。
//
// macOS 上从访达、程序坞或启动台打开的应用只继承 launchd 的最小环境（PATH 只有 /usr/bin:/bin:/usr/sbin:/sbin），
// 找不到 Homebrew 安装的 svn、/usr/local/share/dotnet 下的 dotnet，也读不到用户在 ~/.zshrc 等文件里
// export 的凭据环境变量。这里像打开终端一样运行一次用户的登录 shell，把它的环境变量补充进来（与 VS Code 的做法相同）。
package shellenv

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const marker = "__XXDEPLOY_SHELL_ENV__"

// 与终端本身有关、不应带给子进程的变量。
var skip = map[string]bool{"PWD": true, "OLDPWD": true, "SHLVL": true, "_": true, "COLORTERM": true, "PS1": true, "PS2": true}

func skipped(key string) bool {
	return skip[key] || strings.HasPrefix(key, "TERM") || strings.HasPrefix(key, "ITERM") || strings.HasPrefix(key, "__CF")
}

// Import 读取登录 shell 的环境变量并合并到当前进程：已有的变量保持不变，PATH 以 shell 中的顺序为准并保留现有的目录。
// 读取失败（shell 超时或出错）时退回到 /etc/paths、/etc/paths.d 与 Homebrew 的常见目录。返回补充的变量名。
func Import(timeout time.Duration) ([]string, error) {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	env, err := Load(ctx, shell)
	if err != nil {
		env = map[string]string{"PATH": fallbackPath()}
	}
	return apply(env), err
}

// Load 运行 shell -l -i -c，读取其环境变量。交互式启动才会读取 ~/.zshrc / ~/.bashrc，
// 配置文件中打印的内容通过标记跳过；标准输入为空，等待输入的提示会立即结束。
func Load(ctx context.Context, shell string) (map[string]string, error) {
	cmd := exec.CommandContext(ctx, shell, "-l", "-i", "-c", "printf '%s' '"+marker+"'; command env -0")
	cmd.Stdin = nil
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, errors.New("读取登录 shell 环境超时")
	}
	if err != nil && len(out) == 0 {
		return nil, err
	}
	return parse(out)
}

func parse(out []byte) (map[string]string, error) {
	i := bytes.LastIndex(out, []byte(marker))
	if i < 0 {
		return nil, errors.New("登录 shell 没有输出环境变量")
	}
	env := map[string]string{}
	for _, kv := range bytes.Split(out[i+len(marker):], []byte{0}) {
		k, v, ok := strings.Cut(string(kv), "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" || strings.ContainsAny(k, " \n\t") {
			continue
		}
		env[k] = v
	}
	if env["PATH"] == "" {
		return nil, errors.New("登录 shell 的环境中没有 PATH")
	}
	return env, nil
}

func apply(env map[string]string) []string {
	var added []string
	for k, v := range env {
		if skipped(k) {
			continue
		}
		if k == "PATH" {
			if merged := MergePath(v, os.Getenv("PATH")); merged != os.Getenv("PATH") {
				os.Setenv("PATH", merged)
				added = append(added, k)
			}
			continue
		}
		if _, ok := os.LookupEnv(k); !ok {
			os.Setenv(k, v)
			added = append(added, k)
		}
	}
	return added
}

// MergePath 以 first 的顺序为准，追加 second 中没有出现过的目录。
func MergePath(first, second string) string {
	seen := map[string]bool{}
	var out []string
	for _, list := range []string{first, second} {
		for _, d := range filepath.SplitList(list) {
			if d != "" && !seen[d] {
				seen[d] = true
				out = append(out, d)
			}
		}
	}
	return strings.Join(out, string(os.PathListSeparator))
}

// fallbackPath 与 /usr/libexec/path_helper 相同的目录（/etc/paths、/etc/paths.d），加上 Homebrew 与 .NET 工具的常见目录。
func fallbackPath() string {
	var dirs []string
	read := func(file string) {
		b, err := os.ReadFile(file)
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(b), "\n") {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
				dirs = append(dirs, line)
			}
		}
	}
	dirs = append(dirs, "/opt/homebrew/bin", "/opt/homebrew/sbin", "/usr/local/bin")
	read("/etc/paths")
	if entries, err := os.ReadDir("/etc/paths.d"); err == nil {
		for _, e := range entries {
			read(filepath.Join("/etc/paths.d", e.Name()))
		}
	}
	dirs = append(dirs, "/usr/local/share/dotnet")
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".dotnet", "tools"))
	}
	return strings.Join(dirs, string(os.PathListSeparator))
}
