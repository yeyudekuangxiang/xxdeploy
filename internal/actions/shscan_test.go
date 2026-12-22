package actions

import (
	"reflect"
	"strings"
	"testing"
)

func TestScanShellSimple(t *testing.T) {
	sc := ScanShell("sudo -n docker pull docker.1ms.run/yeyudekuangxiang/checkin:latest ")
	if !reflect.DeepEqual(sc.Names, []string{"sudo", "docker"}) || len(sc.Sudo) != 1 {
		t.Fatalf("%+v", sc)
	}
	c := sc.Sudo[0]
	if c.RunAs != "" || c.Why != "" || c.Text != "sudo -n docker pull docker.1ms.run/yeyudekuangxiang/checkin:latest" ||
		!reflect.DeepEqual(c.Argv, []string{"docker", "pull", "docker.1ms.run/yeyudekuangxiang/checkin:latest"}) {
		t.Fatalf("%+v", c)
	}
	// 大小写写错的 sudo 不是 sudo，只是一个找不到的命令
	if sc := ScanShell("Sudo -n docker compose ps"); !reflect.DeepEqual(sc.Names, []string{"Sudo"}) || len(sc.Sudo) != 0 {
		t.Fatalf("%+v", sc)
	}
}

func TestScanShellScript(t *testing.T) {
	src := `# 先拉镜像
export PATH=$PATH:/opt/bin
cd /srv/app && sudo -n -u deploy git pull 2>&1 | tee -a /tmp/log
if sudo -n systemctl is-active --quiet myapp; then
  echo "running" > /dev/null
fi
sudo -n tee /etc/myapp.conf >/dev/null <<'EOF'
key=value; rm -rf /
sudo -n not-a-command
EOF
for f in a b; do sudo -n rm -f "$f"; done
deploy() { sudo -n docker compose up -d; }
deploy
case "$1" in
  start|restart) sudo -n systemctl start myapp ;;
  *) echo nope ;;
esac
nohup sudo -n -E env A=1 ./run.sh &
sudo -n sh -c 'echo a; echo b' # 注释 sudo -n x
sudo -i whoami
X=$(sudo -n cat /etc/shadow)
[[ -f /x ]] && sudo -n -- ls -la
command -v docker >/dev/null || exit 1
`
	sc := ScanShell(src)
	want := []string{"export", "cd", "sudo", "git", "tee", "systemctl", "echo", "rm", "docker", "nohup", "env", "sh", "whoami", "ls", "exit"}
	if !reflect.DeepEqual(sc.Names, want) || !sc.ChangesPath {
		t.Fatalf("names %q changesPath %v", sc.Names, sc.ChangesPath)
	}
	var got []string
	for _, c := range sc.Sudo {
		s := c.RunAs + "|" + strings.Join(c.Argv, " ")
		if c.Why != "" {
			s += "|?"
		}
		got = append(got, s)
	}
	wantSudo := []string{
		"deploy|git pull",
		"|systemctl is-active --quiet myapp",
		"|tee /etc/myapp.conf",
		"|rm -f $f|?",
		"|docker compose up -d",
		"|systemctl start myapp",
		"|env A=1 ./run.sh",
		"|sh -c echo a; echo b",
		"|whoami|?",
		"|ls -la",
	}
	if !reflect.DeepEqual(got, wantSudo) {
		t.Fatalf("sudo calls:\n%s", strings.Join(got, "\n"))
	}
	if sc.Sudo[0].Text != "sudo -n -u deploy git pull" || sc.Sudo[7].Text != "sudo -n sh -c 'echo a; echo b'" {
		t.Fatalf("text %q / %q", sc.Sudo[0].Text, sc.Sudo[7].Text)
	}
}

func TestScanShellSudoOptions(t *testing.T) {
	cases := []struct{ src, runAs, argv string }{
		{`sudo -n docker run --name "my app" -e 'A=b c' img\ name`, "", "docker|run|--name|my app|-e|A=b c|img name"},
		{"sudo -n docker \\\n  pull x", "", "docker|pull|x"},
		{"sudo -n systemctl restart x # 重启", "", "systemctl|restart|x"},
		{"sudo -n --user=postgres psql -c 'select 1'", "postgres", "psql|-c|select 1"},
		{"sudo --non-interactive --user postgres psql", "postgres", "psql"},
		{"sudo -nu postgres psql", "postgres", "psql"},
		{"sudo -upostgres -n psql", "postgres", "psql"},
		{"FOO=1 sudo -n -E BAZ=3 make install", "", "make|install"},
		{"sudo -n -g adm -D /tmp ls", "", "ls"},
	}
	for _, c := range cases {
		sc := ScanShell(c.src)
		if len(sc.Sudo) != 1 || sc.Sudo[0].RunAs != c.runAs || strings.Join(sc.Sudo[0].Argv, "|") != c.argv || sc.Sudo[0].Why != "" {
			t.Errorf("%q: %+v", c.src, sc.Sudo)
		}
	}
	for _, src := range []string{"sudo -n", "sudo -v", "sudo -n -l", "sudo -K", `echo "sudo -n x"`, "echo sudo -n x"} {
		if sc := ScanShell(src); len(sc.Sudo) != 0 {
			t.Errorf("%q: %+v", src, sc.Sudo)
		}
	}
	for _, src := range []string{"sudo -n ~/bin/x", "sudo -n $CMD", "sudo -n -u $U ls", "sudo -s ls", "sudo -e /etc/hosts", "sudo -n docker rm $(docker ps -aq)"} {
		if sc := ScanShell(src); len(sc.Sudo) != 1 || sc.Sudo[0].Why == "" {
			t.Errorf("%q should not be checkable: %+v", src, sc.Sudo)
		}
	}
	if sc := ScanShell("cmd1;cmd2&&cmd3||cmd4|cmd5&cmd6\ncmd7"); strings.Join(sc.Names, " ") != "cmd1 cmd2 cmd3 cmd4 cmd5 cmd6 cmd7" {
		t.Errorf("%q", sc.Names)
	}
	if sc := ScanShell("$DOCKER ps; ./run.sh; /usr/bin/env ls"); strings.Join(sc.Names, " ") != "ls" {
		t.Errorf("%q", sc.Names)
	}
}
