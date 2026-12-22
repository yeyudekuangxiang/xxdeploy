package actions

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// 用假的 sudo 检查自动输入密码的函数：sudo -S 从标准输入读密码，正确时留下凭据缓存，sudo -n 只在有缓存时执行命令。
// 真实 sudo（按父进程记录缓存、sudo-rs）的行为由端到端测试覆盖。
const fakeSudo = `#!/bin/sh
echo "sudo $*" >> "$SUDO_LOG"
if [ "$1" = "-p" ] && [ "$3" = "-V" ]; then exit 0; fi
if [ "$1" = "-S" ]; then
	IFS= read -r pw
	if [ "$pw" = "$SUDO_WANT" ]; then : > "$SUDO_TICKET"; exit 0; fi
	echo "Sorry, try again." >&2; echo "sudo: 1 incorrect password attempt" >&2; exit 1
fi
if [ "$1" = "-n" ]; then
	shift; [ "$1" = "-n" ] && shift
	[ -f "$SUDO_TICKET" ] || { echo "sudo: a password is required" >&2; exit 1; }
	exec "$@"
fi
exit 2
`

func runPrelude(t *testing.T, dir, password, cmd string) (out, log string) {
	t.Helper()
	wire, stdin := withSudoPassword(cmd, password, nil)
	c := exec.Command("sh", "-c", wire)
	c.Stdin = stdin
	ticket := filepath.Join(dir, "ticket")
	os.Remove(ticket)
	logf := filepath.Join(dir, "log")
	os.Remove(logf)
	c.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "SUDO_LOG="+logf, "SUDO_WANT=Pa55 w0rd'$x", "SUDO_TICKET="+ticket)
	b, _ := c.CombinedOutput()
	l, _ := os.ReadFile(logf)
	return string(b), string(l)
}

func TestSudoPrelude(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix only")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(fakeSudo), 0o755); err != nil {
		t.Fatal(err)
	}
	// 密码正确：每次调用先 -S -v 再 -n 执行原命令；命令的标准输入、管道照常
	out, log := runPrelude(t, dir, "Pa55 w0rd'$x", `sudo -n echo first && echo piped | sudo tee /dev/null && sudo cat; echo "[end]"; X=$(sudo -n echo sub); echo "$X"`)
	if out != "first\npiped\n[end]\nsub\n" {
		t.Fatalf("output %q", out)
	}
	if strings.Count(log, "sudo -S -p  -v") != 4 || !strings.Contains(log, "sudo -n -n echo first") || !strings.Contains(log, "sudo -n tee /dev/null") {
		t.Fatalf("calls:\n%s", log)
	}
	// 密码错误：只尝试一次，之后的 sudo 只按免密方式执行
	out, log = runPrelude(t, dir, "wrong", `sudo -n echo a; sudo -n echo b; echo done`)
	if strings.Count(log, "sudo -S") != 1 || strings.Count(out, "incorrect password attempt") != 1 ||
		strings.Count(out, sudoAutoFailed) != 1 || !strings.HasSuffix(out, "done\n") || strings.Contains(out, "\na\n") {
		t.Fatalf("wrong password:\n%s\ncalls:\n%s", out, log)
	}
	if hint := remoteHint(Proc{ErrOut: strings.Split(strings.TrimSpace(out), "\n"), SudoAuto: true}); !strings.Contains(hint, "sudo 密码不正确") {
		t.Fatalf("hint %q", hint)
	}
}

func TestUsesSudo(t *testing.T) {
	for cmd, want := range map[string]bool{
		"sudo -n docker ps": true, "cd /x && sudo systemctl restart a": true, "X=$(sudo cat f)": true, "/usr/bin/sudo ls": true,
		"echo pseudo": false, "sudoedit /etc/hosts": false, "docker ps": false,
	} {
		if usesSudo(cmd) != want {
			t.Errorf("%q: want %v", cmd, want)
		}
	}
	wire, in := withSudoPassword("cat > /tmp/x", "pw", bytes.NewReader([]byte("data")))
	b, _ := io.ReadAll(in)
	if !strings.HasSuffix(wire, "\ncat > /tmp/x") || string(b) != "pw\ndata" {
		t.Fatalf("%q %q", wire, b)
	}
}
