package actions

import (
	"io"
	"regexp"
	"strings"
)

// 服务器配置了 sudo 密码时，sudo 需要密码由 xxdeploy 自动输入。
//
// 密码作为远程命令标准输入的第一行发过去，命令前面先定义一个 sudo 函数：每次调用 sudo，
// 先用 sudo -S -v 从单独的管道读入密码、验证并刷新 sudo 的凭据缓存，再用 sudo -n 执行原来的命令。
//   - 密码只经过 SSH 会话和 shell 变量，不出现在命令行（ps 看不到）、环境变量和临时文件中；
//   - 命令自己的标准输入不变：echo x | sudo tee f 照常工作，读标准输入的命令读到的是结束，不会读到密码；
//   - sudoers 照常生效：执行的仍是原来的命令，免密规则（NOPASSWD）的命令照常执行；
//   - 密码错误时本次命令中不再尝试（避免 pam_faillock 等锁定账号），之后的 sudo 只按免密方式执行；
//   - 只对命令里直接写的 sudo 有效：脚本、sh -c、xargs、find -exec 里调用的 sudo 用不到这个函数。
//
// 没有终端时，sudo 按父进程记录凭据缓存，所以 sudo -v 与 sudo -n 必须是同一个 shell 进程直接启动的：
// 不能放进命令替换或管道里的 { }，也不能经过 env；函数最后用 return 结束，避免 bash 把最后一条命令直接 exec 而换了父进程。
// sudo-rs 0.2 不支持 -p，用 sudo -p ” -V 判断；它的提示语无法去掉，改为不显示它的输出。
const sudoPrelude = `IFS= read -r __xxdeploy_sudo_pw || __xxdeploy_sudo_pw=; __xxdeploy_sudo_bad=; __xxdeploy_sudo_p=; [ -n "$__xxdeploy_sudo_pw" ] || __xxdeploy_sudo_bad=1
sudo() {
	if [ -z "$__xxdeploy_sudo_bad" ]; then
		[ -n "$__xxdeploy_sudo_p" ] || { command sudo -p '' -V >/dev/null 2>&1 && __xxdeploy_sudo_p=y || __xxdeploy_sudo_p=n; }
		if [ "$__xxdeploy_sudo_p" = y ]; then
			printf '%s\n' "$__xxdeploy_sudo_pw" | LC_ALL=C command sudo -S -p '' -v
		else
			printf '%s\n' "$__xxdeploy_sudo_pw" | LC_ALL=C command sudo -S -v 2>/dev/null
		fi || { __xxdeploy_sudo_bad=1; echo "` + sudoAutoFailed + `" >&2; }
	fi
	command sudo -n "$@"
	return $?
}
`

// sudoAutoFailed 自动输入的密码没有通过验证时输出的提示（remoteHint 据此给出说明）。
const sudoAutoFailed = "xxdeploy: 自动输入的 sudo 密码没有通过验证"

var sudoWordRe = regexp.MustCompile(`\bsudo\b`)

// usesSudo 命令里是否写了 sudo。宽松判断：误判只是多发一次密码，不影响执行结果。
func usesSudo(cmd string) bool { return sudoWordRe.MatchString(cmd) }

// withSudoPassword 返回加上自动输入 sudo 密码的命令（POSIX sh 语法）与对应的标准输入。
func withSudoPassword(cmd, password string, stdin io.Reader) (string, io.Reader) {
	in := io.Reader(strings.NewReader(password + "\n"))
	if stdin != nil {
		in = io.MultiReader(in, stdin)
	}
	return sudoPrelude + cmd, in
}

// SudoPassword sudo 需要密码时自动输入的密码（服务器配置），为空表示只用免密 sudo。
func (t *Target) SudoPassword() string {
	if t == nil {
		return ""
	}
	return t.Server.SudoPassword(t.Secrets)
}
