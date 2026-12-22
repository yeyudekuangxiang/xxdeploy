package shellenv

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParseSkipsShellNoise(t *testing.T) {
	out := []byte("Welcome!\n" + marker + "PATH=/opt/homebrew/bin:/usr/bin\x00SVN_PASSWORD=a=b\x00MULTI=line1\nline2\x00bad\x00")
	env, err := parse(out)
	if err != nil {
		t.Fatal(err)
	}
	if env["PATH"] != "/opt/homebrew/bin:/usr/bin" || env["SVN_PASSWORD"] != "a=b" || env["MULTI"] != "line1\nline2" {
		t.Fatalf("env %#v", env)
	}
	if _, err := parse([]byte("no marker")); err == nil {
		t.Fatal("expected error without marker")
	}
}

func TestMergePath(t *testing.T) {
	sep := string(os.PathListSeparator)
	got := MergePath(strings.Join([]string{"/opt/homebrew/bin", "/usr/bin", "/bin"}, sep), strings.Join([]string{"/usr/bin", "/bin", "/custom"}, sep))
	if want := strings.Join([]string{"/opt/homebrew/bin", "/usr/bin", "/bin", "/custom"}, sep); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestApplyKeepsExisting(t *testing.T) {
	t.Setenv("XXDEPLOY_KEEP", "terminal")
	t.Setenv("PATH", "/usr/bin")
	os.Unsetenv("XXDEPLOY_NEW")
	t.Cleanup(func() { os.Unsetenv("XXDEPLOY_NEW") })
	added := apply(map[string]string{"XXDEPLOY_KEEP": "shell", "XXDEPLOY_NEW": "v", "PATH": "/opt/homebrew/bin", "TERM": "xterm", "PWD": "/tmp"})
	if os.Getenv("XXDEPLOY_KEEP") != "terminal" || os.Getenv("XXDEPLOY_NEW") != "v" {
		t.Fatalf("keep=%q new=%q", os.Getenv("XXDEPLOY_KEEP"), os.Getenv("XXDEPLOY_NEW"))
	}
	if p := os.Getenv("PATH"); p != "/opt/homebrew/bin"+string(os.PathListSeparator)+"/usr/bin" {
		t.Fatalf("PATH %q", p)
	}
	for _, k := range added {
		if k == "TERM" || k == "PWD" || k == "XXDEPLOY_KEEP" {
			t.Fatalf("should skip %s: %v", k, added)
		}
	}
}

// TestLoadFromRealShell 用一个打印杂讯的 shell 脚本模拟登录 shell。
func TestLoadFromRealShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix only")
	}
	dir := t.TempDir()
	sh := filepath.Join(dir, "fakesh")
	// 忽略 -l -i -c，打印一些杂讯后执行命令
	script := "#!/bin/sh\necho 'motd: hello'\nshift 3\nPATH=/fake/bin:/usr/bin:/bin XXDEPLOY_FROM_SHELL=yes exec /bin/sh -c \"$1\"\n"
	if err := os.WriteFile(sh, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	env, err := Load(context.Background(), sh)
	if err != nil {
		t.Fatal(err)
	}
	if env["XXDEPLOY_FROM_SHELL"] != "yes" || !strings.HasPrefix(env["PATH"], "/fake/bin") {
		t.Fatalf("env PATH=%q from=%q", env["PATH"], env["XXDEPLOY_FROM_SHELL"])
	}
	// 卡住的 shell 在超时后放弃
	slow := filepath.Join(dir, "slowsh")
	if err := os.WriteFile(slow, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := Load(ctx, slow); err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("slow shell: err=%v after %v", err, time.Since(start))
	}
}
