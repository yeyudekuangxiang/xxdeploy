package actions

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// runShared 用本机的 sh 执行一个共享步骤（与远程执行时加上的代码相同，只是不经过 SSH）。
func runShared(t *testing.T, s *Session, cmd string) (out []string, rc int, info, warn string) {
	t.Helper()
	st := s.begin()
	wire, stdin, _ := st.wrap(cmd, nil)
	c := exec.Command("sh", "-c", wire)
	c.Stdin = stdin
	c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "KEEP=1", "DROP=1"}
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	err := c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		rc = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout.String()+stderr.String(), "not found") {
		t.Fatalf("stderr: %s", stderr.String())
	}
	lw := &lineWriter{fn: st.filter(func(l string) { out = append(out, l) })}
	lw.Write(stdout.Bytes())
	lw.Flush()
	info, warn = st.finish()
	return out, rc, info, warn
}

func TestSharedSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix only")
	}
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	work := filepath.Join(dir, "my work")
	os.Mkdir(work, 0o755)
	s := NewSession()
	expect := func(name string, got, want []string) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %q want %q", name, got, want)
		}
	}

	// 第 1 步：cd、export（含空格、换行、引号）、unset，用 exit 结束；最后一行没有换行
	out, rc, info, warn := runShared(t, s, `cd "`+work+`" && export FOO='a b' Q="it's \"q\" \$x" && export MULTI="$(printf 'l1\nl2')" && unset DROP && printf 'no-newline'; exit 3`)
	expect("step1", out, []string{"no-newline"})
	if rc != 3 || warn != "" || s.cwd != work || !strings.Contains(info, "FOO、MULTI、Q") || !strings.Contains(info, "不再有环境变量 DROP") {
		t.Fatalf("step1 rc=%d warn=%q info=%q cwd=%q", rc, warn, info, s.cwd)
	}
	// 第 2 步：继承目录和环境变量；set -e 失败只结束这一步，状态照样记下
	out, rc, _, _ = runShared(t, s, `pwd; echo "f=$FOO"; echo "q=$Q"; printf '%s\n' "$MULTI"; echo "d=${DROP-none} k=$KEEP"; echo; FOO=changed; export NEW=1; set -e; false; echo unreachable`)
	expect("step2", out, []string{work, "f=a b", `q=it's "q" $x`, "l1", "l2", "d=none k=1", ""})
	if rc != 1 || s.env["FOO"] != "changed" || s.env["NEW"] != "1" {
		t.Fatalf("step2 rc=%d env=%v", rc, s.env)
	}
	// 第 3 步：unset 掉前面 export 的变量、换目录
	out, _, _, _ = runShared(t, s, `echo "f=$FOO n=$NEW"; unset NEW; cd /`)
	expect("step3", out, []string{"f=changed n=1"})
	out, _, _, _ = runShared(t, s, `pwd; echo "n=${NEW-none}"`)
	expect("step4", out, []string{"/", "n=none"})
	names := make([]string, 0, len(s.env))
	for k := range s.env {
		names = append(names, k)
	}
	sort.Strings(names)
	if !reflect.DeepEqual(names, []string{"FOO", "MULTI", "Q"}) || !reflect.DeepEqual(s.unset, []string{"DROP"}) {
		t.Fatalf("state env=%v unset=%v", names, s.unset)
	}
	// 被终止（停止、超时）时取不到状态：保持之前的状态
	_, _, info, warn = runShared(t, s, `cd "`+work+`"; export LOST=1; kill -9 $$`)
	if warn == "" || info != "" || s.cwd != "/" || s.env["LOST"] != "" {
		t.Fatalf("killed: warn=%q cwd=%q env=%v", warn, s.cwd, s.env)
	}
	// 目录不存在时提示，并在登录目录执行
	s.cwd = filepath.Join(dir, "gone")
	out, _, _, _ = runShared(t, s, `echo ok`)
	expect("gone", out, []string{"ok"})
}
