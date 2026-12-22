//go:build !windows

package engine

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"xxdeploy/internal/model"
	"xxdeploy/internal/secret"
	"xxdeploy/internal/store"
)

type fixture struct {
	t    *testing.T
	dir  string
	st   *store.Store
	e    *Engine
	env  map[string]string
	keep *int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "test.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, dir: dir, st: st, env: map[string]string{"APP_SECRET": "TopSecret#123"}}
	f.e = New(Options{
		Store:           st,
		Settings:        func() model.Settings { return model.Settings{DefaultTimeoutSec: 30, KeepWorkDirs: f.keep} },
		DefaultLogDir:   filepath.Join(dir, "logs"),
		DefaultWorkRoot: filepath.Join(dir, "work"),
		LookupEnv: func(k string) (string, bool) {
			v, ok := f.env[k]
			return v, ok
		},
	})
	t.Cleanup(func() {
		f.e.Shutdown(5 * time.Second)
		st.Close()
	})
	return f
}

// shStep 自定义本地命令步骤：sh -c 'script'。
func shStep(id, script string) model.Step {
	return model.Step{ID: id, Name: id, Action: model.ActionCustomLocal, Enabled: true,
		Params: map[string]string{"file": "sh", "args": "-c '" + script + "'"}}
}

func (f *fixture) pipeline(steps ...model.Step) *model.Pipeline {
	p := &model.Pipeline{
		ID: model.NewID("p"), Name: "test", Enabled: true,
		Variables: []model.Variable{
			{Name: "Secret", Value: "APP_SECRET", Source: model.SourceEnv, Secret: true},
			{Name: "Dir", Value: f.dir, Source: model.SourcePlain},
		},
		Steps: steps, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	p.Normalize()
	if err := f.st.SavePipeline(p); err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *fixture) create(p *model.Pipeline) *model.Execution {
	f.t.Helper()
	x, err := f.e.CreateExecution(p.ID, "", "tester")
	if err != nil {
		f.t.Fatal(err)
	}
	return x
}

// wait 等待运行结束并返回详情。
func (f *fixture) wait(id string) *Detail {
	f.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		d, err := f.e.Detail(id)
		if err != nil {
			f.t.Fatal(err)
		}
		if !d.Execution.Active {
			return d
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.t.Fatal("等待执行结束超时")
	return nil
}

func (f *fixture) next(id string) *Detail {
	f.t.Helper()
	if err := f.e.RunNext(id, "tester"); err != nil {
		f.t.Fatal(err)
	}
	return f.wait(id)
}

func latest(d *Detail) map[string]model.StepRun {
	m := map[string]model.StepRun{}
	for _, r := range d.Runs {
		if cur, ok := m[r.StepID]; !ok || r.Attempt > cur.Attempt {
			m[r.StepID] = r
		}
	}
	return m
}

// ran 步骤在本次执行中是否执行过。
func ran(d *Detail, stepID string) bool {
	_, ok := latest(d)[stepID]
	return ok
}

func (f *fixture) logText(r model.StepRun) string {
	page, err := f.e.ReadLines(r.ExecutionID, r.StepID, r.Attempt, 1, 1000)
	if err != nil {
		f.t.Fatal(err)
	}
	var b strings.Builder
	for _, l := range page.Lines {
		b.WriteString("[" + l.S + "] " + l.M + "\n")
	}
	return b.String()
}

func errCode(err error) int {
	var ee *Error
	if errors.As(err, &ee) {
		return ee.Code
	}
	return 0
}

func TestStepByStepOrderAndMasking(t *testing.T) {
	f := newFixture(t)
	b := shStep("b", "echo Updated to revision 1234.")
	b.VersionPattern = `revision (\d+)`
	p := f.pipeline(
		model.Step{ID: "a", Name: "echo", Action: model.ActionCustomLocal, Enabled: true,
			Params: map[string]string{"file": "sh", "args": `-c "echo hello; echo token={{Secret}}; echo warn >&2"`}},
		model.Step{ID: "off", Name: "disabled", Action: model.ActionCustomLocal, Enabled: false, Params: map[string]string{"file": "false"}},
		b,
		shStep("c", "echo last"),
	)
	x := f.create(p)
	d, _ := f.e.Detail(x.ID)
	if d.Execution.NextStepID != "a" || d.Execution.TotalSteps != 3 {
		t.Fatalf("initial next %q total %d", d.Execution.NextStepID, d.Execution.TotalSteps)
	}
	// 不能跳过下一步去执行其他步骤
	if err := f.e.RunStep(x.ID, "c", "tester"); errCode(err) != 409 || !strings.Contains(err.Error(), "只能按顺序执行") {
		t.Fatalf("expected order error, got %v", err)
	}
	d = f.next(x.ID)
	if d.Execution.NextStepID != "b" || d.Execution.Status != model.StatusPending || d.Execution.DoneSteps != 1 || d.Execution.Closed {
		t.Fatalf("after first step: %+v", d.Execution)
	}
	a := latest(d)["a"]
	if a.Status != model.StatusSucceeded || a.ExitCode == nil || *a.ExitCode != 0 || a.Location != "本机" {
		t.Fatalf("step a %+v", a)
	}
	if strings.Contains(a.Command, "TopSecret") || !strings.Contains(a.Command, "[本机] sh -c") || !strings.Contains(a.Command, "***") {
		t.Fatalf("command: %s", a.Command)
	}
	logs := f.logText(a)
	for _, want := range []string{"[sys] [本机] $ sh -c", "[out] hello", "[err] warn", "[out] token=***", "[ok] ✔ 命令执行成功", "[sys] 步骤结束：成功，退出码 0"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("missing %q in logs:\n%s", want, logs)
		}
	}
	raw, _ := os.ReadFile(a.LogFile)
	if strings.Contains(string(raw), "TopSecret") {
		t.Fatal("secret leaked into log file")
	}
	d = f.next(x.ID)
	if d.Execution.Version != "1234" || d.Execution.NextStepID != "c" {
		t.Fatalf("version %q next %q", d.Execution.Version, d.Execution.NextStepID)
	}
	d = f.next(x.ID)
	if d.Execution.Status != model.StatusSucceeded || !d.Execution.Closed || d.Execution.EndedAt == nil || d.Execution.NextStepID != "" {
		t.Fatalf("final %+v", d.Execution)
	}
	if _, ok := latest(d)["off"]; ok {
		t.Fatal("disabled step should not run")
	}
	if err := f.e.RunNext(x.ID, "tester"); errCode(err) != 409 {
		t.Fatalf("run after done: %v", err)
	}
	var sb strings.Builder
	if err := f.e.WriteText(&sb, x.ID, "", 0); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sb.String(), "TopSecret") || !strings.Contains(sb.String(), "[输出] hello") || !strings.Contains(sb.String(), "本地命令") {
		t.Fatalf("download text:\n%s", sb.String())
	}
}

func TestFailureStopsRetryAndContinueOnError(t *testing.T) {
	f := newFixture(t)
	marker := filepath.Join(f.dir, "fixed")
	ok3 := shStep("ok3", "exit 3")
	ok3.SuccessCodes = []int{3}
	ignored := shStep("ignored", "echo boom >&2; exit 1")
	ignored.ContinueOnError = true
	fail := shStep("fail", "[ -f "+marker+" ] || { echo fatal-error >&2; exit 2; }")
	p := f.pipeline(ok3, ignored, fail, shStep("after", "echo done"))
	x := f.create(p)
	if err := f.e.RunFrom(x.ID, "ok3", "tester"); err != nil {
		t.Fatal(err)
	}
	d := f.wait(x.ID)
	m := latest(d)
	if m["ok3"].Status != model.StatusSucceeded {
		t.Fatalf("ok3 %+v", m["ok3"])
	}
	if m["ignored"].Status != model.StatusFailed || !m["ignored"].IgnoredFailure {
		t.Fatalf("ignored %+v", m["ignored"])
	}
	if m["fail"].Status != model.StatusFailed || !strings.Contains(m["fail"].Error, "退出码 2") || !strings.Contains(m["fail"].Error, "fatal-error") {
		t.Fatalf("fail %+v", m["fail"])
	}
	if _, ran := m["after"]; ran {
		t.Fatal("step after failure must not run")
	}
	if d.Execution.Status != model.StatusFailed || d.Execution.FailedStepID != "fail" || d.Execution.Closed || d.Execution.NextStepID != "fail" {
		t.Fatalf("exec %+v", d.Execution)
	}
	// 修复后“执行下一步”即重试失败的步骤
	os.WriteFile(marker, nil, 0o644)
	d = f.next(x.ID)
	if r := latest(d)["fail"]; r.Attempt != 2 || r.Status != model.StatusSucceeded {
		t.Fatalf("retry %+v", r)
	}
	d = f.next(x.ID)
	if d.Execution.Status != model.StatusSucceeded || !d.Execution.Closed {
		t.Fatalf("final %+v", d.Execution)
	}
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func TestCancelKillsProcessTree(t *testing.T) {
	f := newFixture(t)
	pidFile := filepath.Join(f.dir, "child.pid")
	p := f.pipeline(shStep("long", "sleep 60 & echo $! > "+pidFile+"; echo started; wait"))
	x := f.create(p)
	if err := f.e.RunNext(x.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	var pid int
	for i := 0; i < 200 && pid == 0; i++ {
		time.Sleep(20 * time.Millisecond)
		b, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	if pid == 0 || !alive(pid) {
		t.Fatal("child not started")
	}
	if err := f.e.Cancel(x.ID); err != nil {
		t.Fatal(err)
	}
	d := f.wait(x.ID)
	if d.Execution.Status != model.StatusCancelled || latest(d)["long"].Status != model.StatusCancelled || d.Execution.Closed {
		t.Fatalf("status %s / %s", d.Execution.Status, latest(d)["long"].Status)
	}
	for i := 0; i < 100 && alive(pid); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if alive(pid) {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Fatal("grandchild process survived cancel")
	}
	if d.Execution.NextStepID != "long" {
		t.Fatal("cancelled step should be retried next")
	}
	if err := f.e.Cancel(x.ID); errCode(err) != 409 {
		t.Fatalf("cancel when idle: %v", err)
	}
}

func TestTimeout(t *testing.T) {
	f := newFixture(t)
	s := shStep("slow", "sleep 30")
	s.TimeoutSec = 1
	p := f.pipeline(s)
	x := f.create(p)
	start := time.Now()
	d := f.next(x.ID)
	r := latest(d)["slow"]
	if r.Status != model.StatusFailed || !strings.Contains(r.Error, "超时") {
		t.Fatalf("%+v", r)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("timeout took too long")
	}
}

func TestConfirmAndRequires(t *testing.T) {
	f := newFixture(t)
	backup := shStep("backup", "echo backup")
	stop := shStep("stop", "echo stop")
	stop.Confirm = true
	over := shStep("overwrite", "echo overwrite")
	over.Requires = []string{"backup", "stop"}
	p := f.pipeline(backup, stop, over)
	x := f.create(p)
	f.next(x.ID)

	// 停服前暂停等待确认；等待期间不能再创建执行
	if err := f.e.RunNext(x.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { d, _ := f.e.Detail(x.ID); return d.Execution.WaitingStepID == "stop" })
	if _, err := f.e.CreateExecution(p.ID, "", "tester"); errCode(err) != 409 {
		t.Fatalf("expected conflict while running, got %v", err)
	}
	if err := f.e.Confirm(x.ID, "stop", false); err != nil {
		t.Fatal(err)
	}
	d := f.wait(x.ID)
	if d.Execution.Status != model.StatusPending || !strings.Contains(d.Execution.Note, "未确认") || d.Execution.NextStepID != "stop" {
		t.Fatalf("after reject: %+v", d.Execution)
	}
	if err := f.e.RunNext(x.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { d, _ := f.e.Detail(x.ID); return d.Execution.WaitingStepID == "stop" })
	if err := f.e.Confirm(x.ID, "stop", true); err != nil {
		t.Fatal(err)
	}
	d = f.wait(x.ID)
	if !strings.Contains(f.logText(latest(d)["stop"]), "已确认执行") {
		t.Fatal("confirmation not recorded in log")
	}
	d = f.next(x.ID)
	if latest(d)["overwrite"].Status != model.StatusSucceeded || d.Execution.Status != model.StatusSucceeded {
		t.Fatalf("final %s / %+v", d.Execution.Status, latest(d)["overwrite"])
	}

	// 前置步骤被禁用时拒绝执行
	p.Steps[1].Enabled = false
	f.st.SavePipeline(p)
	x2 := f.create(p)
	f.next(x2.ID)
	d = f.next(x2.ID)
	if r := latest(d)["overwrite"]; r.Status != model.StatusFailed || !strings.Contains(r.Error, "前置步骤未成功") {
		t.Fatalf("requires guard: %+v", r)
	}
}

func TestOpenExecutionLockAndClose(t *testing.T) {
	f := newFixture(t)
	p := f.pipeline(shStep("one", "echo 1"), shStep("two", "echo 2"))
	untouched := f.create(p)
	x := f.create(p) // 未开始的旧执行被自动结束
	if old, _ := f.st.GetExecution(untouched.ID, false); !old.Closed {
		t.Fatal("untouched execution should be closed")
	}
	f.next(x.ID)
	_, err := f.e.CreateExecution(p.ID, "", "tester")
	var ee *Error
	if !errors.As(err, &ee) || ee.Code != 409 || ee.ExecutionID != x.ID {
		t.Fatalf("expected open execution conflict, got %v", err)
	}
	if err := f.e.Close(x.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	d, _ := f.e.Detail(x.ID)
	if !d.Execution.Closed || d.Execution.Status != model.StatusCancelled || !strings.Contains(d.Execution.Note, "已完成 1/2 步") {
		t.Fatalf("closed %+v", d.Execution)
	}
	if err := f.e.RunNext(x.ID, "tester"); errCode(err) != 409 {
		t.Fatalf("run after close: %v", err)
	}
	if _, err := f.e.CreateExecution(p.ID, "", "tester"); err != nil {
		t.Fatalf("create after close: %v", err)
	}
}

// TestAutoRun 自动执行：每步完成后倒计时再继续；需要确认的步骤仍等待确认；可以跳过倒计时、取消自动执行。
func TestAutoRun(t *testing.T) {
	old := autoDelay
	autoDelay = 300 * time.Millisecond
	t.Cleanup(func() { autoDelay = old })
	f := newFixture(t)
	stop := shStep("stop", "echo stop")
	stop.Confirm = true
	off := shStep("off", "echo disabled")
	off.Enabled = false
	p := f.pipeline(shStep("one", "echo 1"), off, shStep("two", "echo 2"), stop, shStep("three", "echo 3"), shStep("four", "echo 4"))
	x := f.create(p)
	if err := f.e.RunAuto(x.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	// 第 1 步完成后进入倒计时，显示下一步（跳过禁用的步骤）
	var d *Detail
	waitFor(t, func() bool { d, _ = f.e.Detail(x.ID); return d.Execution.AutoNextAt != nil })
	if !d.Execution.Auto || d.Execution.AutoNextStepID != "two" || latest(d)["one"].Status != model.StatusSucceeded || ran(d, "two") {
		t.Fatalf("countdown: %+v", d.Execution)
	}
	// 倒计时结束自动执行第 2 步，然后停在需要确认的第 3 步
	waitFor(t, func() bool { d, _ = f.e.Detail(x.ID); return d.Execution.WaitingStepID == "stop" })
	if latest(d)["two"].Status != model.StatusSucceeded || ran(d, "stop") {
		t.Fatalf("waiting for confirm: %+v", latest(d))
	}
	time.Sleep(2 * autoDelay)
	if d, _ = f.e.Detail(x.ID); d.Execution.WaitingStepID != "stop" || ran(d, "stop") {
		t.Fatal("confirm step must not run without confirmation")
	}
	if err := f.e.Confirm(x.ID, "stop", true); err != nil {
		t.Fatal(err)
	}
	// 确认后继续自动执行；倒计时中「立即执行」
	waitFor(t, func() bool { d, _ = f.e.Detail(x.ID); return d.Execution.AutoNextStepID == "three" })
	start := time.Now()
	if err := f.e.SkipWait(x.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { d, _ = f.e.Detail(x.ID); return d.Execution.AutoNextStepID == "four" })
	if time.Since(start) > autoDelay {
		t.Fatalf("skip did not run immediately: %v", time.Since(start))
	}
	// 倒计时中取消自动执行：停在下一步，不再继续
	if err := f.e.StopAuto(x.ID); err != nil {
		t.Fatal(err)
	}
	d = f.wait(x.ID)
	if d.Execution.Status != model.StatusPending || d.Execution.NextStepID != "four" || d.Execution.Auto || ran(d, "four") {
		t.Fatalf("after stop: %+v %+v", d.Execution, latest(d)["four"])
	}
	// 再次自动执行，完成全部步骤
	if err := f.e.RunAuto(x.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	d = f.wait(x.ID)
	if d.Execution.Status != model.StatusSucceeded || !d.Execution.Closed {
		t.Fatalf("final: %+v", d.Execution)
	}
}

// TestAutoRunStopsOnFailure 自动执行遇到失败的步骤即停止；手动执行中途可以转为自动执行。
func TestAutoRunStopsOnFailure(t *testing.T) {
	old := autoDelay
	autoDelay = 100 * time.Millisecond
	t.Cleanup(func() { autoDelay = old })
	f := newFixture(t)
	p := f.pipeline(shStep("slow", "sleep 0.5; echo slow"), shStep("bad", "echo boom >&2; exit 3"), shStep("after", "echo after"))
	x := f.create(p)
	if err := f.e.RunNext(x.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	// 第 1 步执行中转为自动执行
	if err := f.e.RunAuto(x.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	d := f.wait(x.ID)
	if latest(d)["bad"].Status != model.StatusFailed || ran(d, "after") {
		t.Fatalf("should stop at failed step: %+v", latest(d))
	}
	if d.Execution.Status != model.StatusFailed || d.Execution.NextStepID != "bad" || d.Execution.Auto {
		t.Fatalf("after failure: %+v", d.Execution)
	}
	// 没有在执行时，停止、跳过倒计时都返回冲突
	if errCode(f.e.StopAuto(x.ID)) != 409 || errCode(f.e.SkipWait(x.ID)) != 409 {
		t.Fatal("expected conflicts when idle")
	}
}

// TestAutoSwitchValidates 手动执行中转为自动执行时先校验剩余步骤：不通过时不转换，当前步骤照常完成后停下。
func TestAutoSwitchValidates(t *testing.T) {
	old := autoDelay
	autoDelay = 100 * time.Millisecond
	t.Cleanup(func() { autoDelay = old })
	f := newFixture(t)
	bad := model.Step{ID: "bad", Name: "bad", Action: model.ActionCustomLocal, Enabled: true,
		Params: map[string]string{"file": "no-such-cmd-xxdeploy"}}
	x := f.create(f.pipeline(shStep("slow", "sleep 0.5; echo slow"), bad))
	if err := f.e.RunNext(x.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	if code := errCode(f.e.RunAuto(x.ID, "tester")); code != 422 {
		t.Fatalf("switch to auto with an invalid remaining step: %d", code)
	}
	d := f.wait(x.ID)
	if latest(d)["slow"].Status != model.StatusSucceeded || ran(d, "bad") || d.Execution.Auto {
		t.Fatalf("should stop after the manual step: %+v", latest(d))
	}
}

// TestWorkDirPerExecution 每次执行有独立的工作目录；每个流程只保留最近几次执行的目录。
func TestWorkDirPerExecution(t *testing.T) {
	f := newFixture(t)
	keep := 2
	f.keep = &keep
	p := f.pipeline(shStep("write", "echo {{ExecutionId}} > {{WorkDir}}/marker.txt"))
	var dirs []string
	for i := 0; i < 4; i++ {
		x := f.create(p)
		if x.WorkDir != filepath.ToSlash(filepath.Join(f.dir, "work", x.ID)) {
			t.Fatalf("work dir %q", x.WorkDir)
		}
		d := f.next(x.ID)
		if d.Execution.Status != model.StatusSucceeded {
			t.Fatalf("run %d: %+v %+v", i, d.Execution, d.Runs)
		}
		b, err := os.ReadFile(filepath.Join(x.WorkDir, "marker.txt"))
		if err != nil || strings.TrimSpace(string(b)) != x.ID {
			t.Fatalf("marker %q %v", b, err)
		}
		dirs = append(dirs, x.WorkDir)
	}
	// 第 4 次创建时清理：只剩最近 2 次（第 3、4 次）
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err0 := os.Stat(dirs[0])
		_, err1 := os.Stat(dirs[1])
		if os.IsNotExist(err0) && os.IsNotExist(err1) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("old work dirs not cleaned: %v %v", err0, err1)
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, d := range dirs[2:] {
		if _, err := os.Stat(d); err != nil {
			t.Fatalf("recent work dir removed: %v", err)
		}
	}
	// 其他目录（如仓库缓存）不受影响
	cache := filepath.Join(f.dir, "work", ".repos", "repo_x")
	os.MkdirAll(cache, 0o755)
	f.create(p)
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Stat(cache); err != nil {
		t.Fatal("repository cache removed")
	}
}

func TestValidationBeforeRun(t *testing.T) {
	f := newFixture(t)
	p := f.pipeline(model.Step{ID: "bad", Name: "bad", Action: model.ActionCustomLocal, Enabled: true, Params: map[string]string{"file": "echo", "args": "{{Undefined}}"}})
	x := f.create(p)
	if err := f.e.RunNext(x.ID, "tester"); errCode(err) != 422 || !strings.Contains(err.Error(), "校验未通过") {
		t.Fatalf("expected validation error, got %v", err)
	}
	// 包含远程步骤但未选择服务器时不能创建执行
	remote := model.Step{ID: "r", Name: "r", Action: model.ActionCustomRemote, Enabled: true, Params: map[string]string{"command": "true"}}
	p2 := f.pipeline(remote)
	if _, err := f.e.CreateExecution(p2.ID, "", "tester"); errCode(err) != 422 {
		t.Fatalf("expected missing server error, got %v", err)
	}
}

func TestStreamSnapshotAndEvents(t *testing.T) {
	f := newFixture(t)
	p := f.pipeline(shStep("a", "for i in 1 2 3; do echo line$i; done"))
	x := f.create(p)
	sub, err := f.e.Subscribe(x.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer f.e.Hub().Unsubscribe(sub)
	first := string(<-sub.C)
	if !strings.HasPrefix(first, "event: snapshot") {
		t.Fatalf("first frame %q", first)
	}
	f.next(x.ID)
	var all strings.Builder
	timeout := time.After(3 * time.Second)
loop:
	for {
		select {
		case fr := <-sub.C:
			all.Write(fr)
			if strings.Contains(string(fr), `"status":"succeeded"`) && strings.HasPrefix(string(fr), "event: execution") {
				break loop
			}
		case <-timeout:
			break loop
		}
	}
	s := all.String()
	for _, want := range []string{"event: step", "event: log", `"m":"line3"`, `"s":"ok"`, "event: execution", `"closed":true`} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %s in stream:\n%s", want, s)
		}
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("condition not met")
}
