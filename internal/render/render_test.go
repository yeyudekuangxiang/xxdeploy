package render

import (
	"strings"
	"testing"
	"time"

	"xxdeploy/internal/model"
)

func TestQuote(t *testing.T) {
	cases := map[string]string{
		"/var/www/myapp": "/var/www/myapp",
		"a b":            "'a b'",
		"":               "''",
		"it's":           `'it'"'"'s'`,
		"$(rm -rf /)":    "'$(rm -rf /)'",
		"x;y":            "'x;y'",
	}
	for in, want := range cases {
		if got := Quote(in); got != want {
			t.Errorf("Quote(%q)=%q want %q", in, got, want)
		}
	}
}

func TestSplitWords(t *testing.T) {
	got, err := SplitWords(`publish {{ ProjectPath }} -c "Release Mode" -o 'D:\out dir' -p:X=1`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"publish", "{{ ProjectPath }}", "-c", "Release Mode", "-o", `D:\out dir`, "-p:X=1"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q", got)
	}
	if _, err := SplitWords(`a "b`); err == nil {
		t.Fatal("expected unterminated quote error")
	}
	// Quote 的输出能被 SplitWords 还原
	for _, s := range []string{"a b", "it's", "x;y", ""} {
		words, err := SplitWords(Quote(s))
		if err != nil || len(words) != 1 || words[0] != s {
			t.Errorf("round trip %q -> %q %v", s, words, err)
		}
	}
}

func testPipeline() *model.Pipeline {
	return &model.Pipeline{
		Name: "demo",
		Variables: []model.Variable{
			{Name: "AppName", Value: "myapp", Source: model.SourcePlain},
			{Name: "AppDir", Value: "/var/www/{{AppName}}", Source: model.SourcePlain},
			{Name: "ServiceName", Value: "{{AppName}}.service", Source: model.SourcePlain},
			{Name: "Tmp", Value: "/tmp/{{AppName}}-upgrade", Source: model.SourcePlain},
			{Name: "Stage", Value: "{{Tmp}}/stage", Source: model.SourcePlain},
			{Name: "Weird", Value: "a b;c", Source: model.SourcePlain},
			{Name: "Pass", Value: "SVN_PASS", Source: model.SourceEnv, Secret: true},
			{Name: "PassArg", Value: "--password={{Pass}}", Source: model.SourcePlain},
			{Name: "LoopA", Value: "{{LoopB}}", Source: model.SourcePlain},
			{Name: "LoopB", Value: "{{LoopA}}", Source: model.SourcePlain},
		},
	}
}

func testEnv() Env {
	return Env{
		Settings:    model.Settings{}.WithDefaults(),
		ExecutionID: "20250101-000000-abcd",
		ExecTime:    time.Date(2025, 1, 1, 8, 0, 0, 0, time.Local),
		Server:      &model.Server{Name: "app01", Host: "10.0.0.10", Port: 2222, User: "deploy"},
		LookupEnv: func(k string) (string, bool) {
			if k == "SVN_PASS" {
				return "s3cr3t!x", true
			}
			return "", false
		},
	}
}

func TestExpandNestedAndQuote(t *testing.T) {
	r := NewResolver(testPipeline(), testEnv())
	real, masked, err := r.Expand("rm -rf {{Stage}} && echo {{Weird}} {{Weird|raw}} {{AppDir}}", ModeShell)
	if err != nil {
		t.Fatal(err)
	}
	want := "rm -rf /tmp/myapp-upgrade/stage && echo 'a b;c' a b;c /var/www/myapp"
	if real != want || masked != want {
		t.Fatalf("got %q / %q", real, masked)
	}
	if _, _, err := r.Expand("{{LoopA}}", ModeRaw); err == nil || !strings.Contains(err.Error(), "循环引用") {
		t.Fatalf("expected cycle error, got %v", err)
	}
	if _, _, err := r.Expand("{{Nope}}", ModeRaw); err == nil || !strings.Contains(err.Error(), "未定义") {
		t.Fatalf("expected undefined error, got %v", err)
	}
	ts, _, _ := r.Expand("{{ExecutionTime}}/{{ExecutionId}}/{{ServiceName}}/{{Target.Name}}/{{Target.User}}@{{Target.Host}}:{{Target.Port}}", ModeRaw)
	if ts != "20250101-080000/20250101-000000-abcd/myapp.service/app01/deploy@10.0.0.10:2222" {
		t.Fatalf("builtins: %q", ts)
	}
	// 1.0.3 及以前的 Target.AppDir 不再是内置变量（读取流程时已改为流程变量，见 model.Pipeline.Normalize）
	if _, _, err := r.Expand("{{Target.AppDir}}", ModeRaw); err == nil {
		t.Fatal("Target.AppDir should no longer be a builtin")
	}
	// 没有选择服务器时 Target.Host 为空
	env := testEnv()
	env.Server = nil
	if h, _, err := NewResolver(testPipeline(), env).Expand("{{Target.Host}}", ModeRaw); err != nil || h != "" {
		t.Fatalf("no server: %q %v", h, err)
	}
}

func TestSecretMasking(t *testing.T) {
	r := NewResolver(testPipeline(), testEnv())
	real, masked, err := r.Expand("svn up {{PassArg}} {{Pass}}", ModeShell)
	if err != nil {
		t.Fatal(err)
	}
	if real != "svn up '--password=s3cr3t!x' 's3cr3t!x'" {
		t.Fatalf("real %q", real)
	}
	if strings.Contains(masked, "s3cr3t") || masked != "svn up '--password=***' '***'" {
		t.Fatalf("masked %q", masked)
	}
	if !r.IsSecret("Pass") || r.IsSecret("PassArg") {
		t.Fatal("IsSecret")
	}
	m := NewMasker(r.Secrets())
	if got := m.Mask("auth with s3cr3t!x ok"); got != "auth with *** ok" {
		t.Fatalf("mask output %q", got)
	}
}
