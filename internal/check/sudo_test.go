package check

import (
	"strings"
	"testing"
)

// sudo 1.9.13（Debian 12）LC_ALL=C sudo -l -l 的输出：用户在 sudo 组，另有免密规则。
const sudoList1913 = `Matching Defaults entries for deploy on app01:
    env_reset, mail_badpass, secure_path=/usr/local/sbin\:/usr/local/bin\:/usr/sbin\:/usr/bin\:/sbin\:/bin, use_pty

User deploy may run the following commands on app01:

Sudoers entry:
    RunAsUsers: ALL
    RunAsGroups: ALL
    Commands:
	ALL

Sudoers entry:
    RunAsUsers: root
    Options: !authenticate
    Commands:
	/usr/bin/docker pull docker.io/library/nginx\:latest
	/usr/bin/docker compose up -d --pull always

Sudoers entry:
    RunAsUsers: root
    Options: authenticate
    Commands:
	/usr/bin/docker compose down

Sudoers entry:
    RunAsUsers: root
    Options: !authenticate
    Commands:
	/usr/bin/cp -a /var/www/myapp /var/backups/myapp-*
	/usr/bin/id
	/usr/sbin/
`

func lines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		out = append(out, strings.TrimSpace(l))
	}
	return out
}

func TestSudoVerdictOldVersion(t *testing.T) {
	pol := parseSudoList(lines(sudoList1913))
	if len(pol.entries) != 4 || pol.noAuth || !pol.entries[1].noAuth || !pol.entries[2].auth || len(pol.entries[3].cmds) != 3 {
		t.Fatalf("%+v", pol.entries)
	}
	cases := []struct {
		resolved, runAs string
		want            sudoState
	}{
		{"/usr/bin/docker pull docker.io/library/nginx:latest", "", sudoOK},
		{"/usr/bin/docker compose up -d --pull always", "", sudoOK},
		{"/usr/bin/docker compose ps", "", sudoPassword},   // 只匹配 (ALL) ALL
		{"/usr/bin/docker compose down", "", sudoPassword}, // 显式 PASSWD
		{"/usr/bin/docker compose up -d", "", sudoPassword},
		{"/usr/bin/cp -a /var/www/myapp /var/backups/myapp-20261222-1", "", sudoOK},       // 参数通配符
		{"/usr/bin/id -u", "", sudoOK},                                                    // 规则没写参数：任何参数
		{"/bin/id", "", sudoOK},                                                           // /bin 与 /usr/bin 等价
		{"/usr/sbin/usermod -aG docker deploy", "", sudoOK},                               // 目录规则
		{"/usr/bin/docker pull docker.io/library/nginx:latest", "postgres", sudoPassword}, // 免密规则只允许以 root 执行
	}
	for _, c := range cases {
		state, rule := sudoVerdict(0, []string{c.resolved}, pol, c.runAs)
		if state != c.want {
			t.Errorf("%s (%s): got %d want %d", c.resolved, c.runAs, state, c.want)
		}
		if state == sudoPassword && rule == "" {
			t.Errorf("%s: no rule", c.resolved)
		}
	}
	if state, _ := sudoVerdict(1, []string{"sudo: a password is required"}, pol, ""); state != sudoDenied {
		t.Fatal(state)
	}
	// 只有需要密码的规则时，列出权限本身就需要密码：没有可对照的规则
	if state, _ := sudoVerdict(0, []string{"/usr/bin/ls"}, parseSudoList(nil), ""); state != sudoUnknown {
		t.Fatal(state)
	}
	// Defaults !authenticate：没有显式 PASSWD 的规则都免密
	def := parseSudoList(lines("Matching Defaults entries for u on h:\n    env_reset, !authenticate\n\nSudoers entry:\n    RunAsUsers: ALL\n    Commands:\n\tALL\n"))
	if state, _ := sudoVerdict(0, []string{"/usr/bin/ls"}, def, ""); state != sudoOK {
		t.Fatal(state)
	}
}

func TestSudoVerdictLongFormat(t *testing.T) {
	// sudo 1.9.15 起，sudo -l -l <命令> 列出匹配到的规则
	pw := "Sudoers entry: /etc/sudoers\n    RunAsUsers: ALL\n    RunAsGroups: ALL\n    Commands:\n\tALL\n    Matched: /usr/bin/docker compose ps\n"
	if state, rule := sudoVerdict(0, lines(pw), &sudoPolicy{}, ""); state != sudoPassword || rule != "(ALL) ALL" {
		t.Fatal(state, rule)
	}
	free := "Sudoers entry: /etc/sudoers.d/xx\n    RunAsUsers: root\n    Options: !authenticate\n    Commands:\n\t/usr/bin/docker pull docker.io/library/nginx\\:latest\n    Matched: /usr/bin/docker pull docker.io/library/nginx:latest\n"
	if state, _ := sudoVerdict(0, lines(free), &sudoPolicy{}, ""); state != sudoOK {
		t.Fatal(state)
	}
}

func TestSudoSpecMatch(t *testing.T) {
	cases := []struct {
		spec, cmd, args string
		ok, known       bool
	}{
		{`/usr/bin/systemctl stop myapp.service`, "/usr/bin/systemctl", "stop myapp.service", true, true},
		{`/usr/bin/systemctl stop myapp.service`, "/usr/bin/systemctl", "start myapp.service", false, true},
		{`/usr/bin/systemctl ""`, "/usr/bin/systemctl", "", true, true},
		{`/usr/bin/systemctl ""`, "/usr/bin/systemctl", "status", false, true},
		{`/usr/bin/* --version`, "/usr/bin/docker", "--version", true, true},
		{`/usr/bin/rsync -a * /var/www/myapp/`, "/usr/bin/rsync", "-a /tmp/a/stage/ /var/www/myapp/", true, true},
		{`/usr/bin/echo a\,b`, "/usr/bin/echo", "a,b", true, true},
		{`^/usr/bin/.*$`, "/usr/bin/ls", "", false, false},
		{`sha256:abcd /usr/bin/ls`, "/usr/bin/ls", "", false, false},
	}
	for _, c := range cases {
		if ok, known := sudoSpecMatch(c.spec, c.cmd, c.args); ok != c.ok || known != c.known {
			t.Errorf("%s vs %s %s: %v %v", c.spec, c.cmd, c.args, ok, known)
		}
	}
}
