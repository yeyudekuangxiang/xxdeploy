package actions

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"xxdeploy/internal/model"
)

var serviceParam = Param{Key: "service", Label: "服务名", Type: TText, Required: true, Inherit: true, Placeholder: "如 myapp.service",
	Help: "systemd 服务单元名。新建步骤时沿用前面步骤中的服务名"}

func checkServiceName(c *Check) {
	if s := c.V.Get("service"); s != "" && strings.ContainsAny(s, " \t;&|$`'\"\\") {
		c.Error("params.service", "的服务名 %q 含有非法字符", s)
	}
}

// journalTail 显示服务最近的日志（读取失败时只提示）。
func journalTail(x *Env, svc Pair, n int) {
	r := x.Remote(Sh("journalctl -u %s -n "+strconv.Itoa(n)+" --no-pager", svc), RunOpts{Capture: true, Quiet: true, Note: "查看最近日志"})
	if r.Err != nil || len(r.Out) == 0 {
		return
	}
	x.Info("服务最近 %d 行日志：", n)
	for _, l := range r.Out {
		x.Out("  %s", l)
	}
}

func unitNotFound(svc string) Result {
	return Failed("服务 %s 不存在：systemd 中没有找到该单元，请检查步骤中的服务名", svc)
}

// ---------- 停止服务 ----------

var serviceStop = &Action{
	ID: "service.stop", Name: "停止服务", Title: "停止服务", Kind: model.KindRemote,
	Summary: "停止 systemd 服务，并确认服务已经完全停止",
	Behavior: []string{
		"执行前：读取服务当前状态；服务本来就没有运行时直接成功",
		"执行：sudo -n systemctl stop 服务名",
		"执行后：每秒检查一次，直到服务进入 inactive 状态",
		"判断：服务不存在、没有 sudo 权限，或等待超时后仍在运行时失败",
	},
	Params: []Param{
		serviceParam,
		{Key: "wait", Label: "等待停止（秒）", Type: TNumber, Default: "30", Min: 1, Max: 600},
	},
	Timeout: 120,
	Confirm: true,
	check:   checkServiceName,
	plan: func(p *Plan) {
		p.Remote(Sh(p.Sudo()+"systemctl stop %s", p.V.Pair("service")), "")
		p.Remote(Sh("systemctl show -p ActiveState %s", p.V.Pair("service")), "确认已停止")
	},
	run: runStop,
}

func runStop(x *Env) Result {
	svc := x.V.Pair("service")
	x.Info("准备停止服务 %s", svc.Masked)
	st, r := showUnit(x, svc)
	if r.Err != nil {
		return Failed("%v", r.Err)
	}
	if st["LoadState"] == "not-found" {
		return unitNotFound(svc.Masked)
	}
	x.Info("当前状态：%s", st.describe())
	if st.stopped() {
		return Done("服务原本就没有运行（%s），无需停止", st["ActiveState"]).WithCode(0)
	}
	x.Info("正在停止服务……")
	start := time.Now()
	if res := x.Remote(Sh(x.Sudo()+"systemctl stop %s", svc), RunOpts{Capture: true}); !res.OK() {
		return procFailure("停止服务失败", res)
	}
	wait := time.Duration(x.V.Int("wait")) * time.Second
	for {
		st, r = showUnit(x, svc)
		if r.Err != nil {
			return Failed("%v", r.Err)
		}
		if st.stopped() {
			return Done("服务已停止（%s），耗时 %s", st["ActiveState"], HumanDuration(time.Since(start))).WithCode(0)
		}
		if time.Since(start) > wait {
			return Failed("等待 %d 秒后服务仍未停止（%s）", int(wait.Seconds()), st.describe())
		}
		x.Info("等待服务停止……（当前 %s）", st["ActiveState"])
		if !x.Sleep(time.Second) {
			return Failed("已取消")
		}
	}
}

// ---------- 启动服务 ----------

var serviceStart = &Action{
	ID: "service.start", Name: "启动服务", Title: "启动服务", Kind: model.KindRemote,
	Summary: "启动 systemd 服务，等待服务进入运行状态并观察几秒，确认没有立即退出",
	Behavior: []string{
		"执行：sudo -n systemctl start 服务名",
		"执行后：每秒检查一次，直到服务进入 active (running)；再观察几秒，确认没有崩溃或反复重启",
		"失败时：自动显示服务最近的日志，方便定位原因",
		"判断：启动命令失败、服务进入 failed、启动条件不满足或观察期内退出时失败",
	},
	Params: []Param{
		serviceParam,
		{Key: "wait", Label: "等待启动（秒）", Type: TNumber, Default: "30", Min: 1, Max: 600},
		{Key: "observe", Label: "启动后观察（秒）", Type: TNumber, Default: "3", Min: 0, Max: 120, Help: "这段时间内服务退出或重启视为启动失败；0 表示不观察"},
	},
	Timeout: 180,
	Confirm: true,
	check:   checkServiceName,
	plan: func(p *Plan) {
		p.Remote(Sh(p.Sudo()+"systemctl start %s", p.V.Pair("service")), "")
		p.Remote(Sh("systemctl show -p ActiveState,SubState,MainPID,NRestarts %s", p.V.Pair("service")), "等待启动并观察")
	},
	run: runStart,
}

func runStart(x *Env) Result {
	svc := x.V.Pair("service")
	x.Info("准备启动服务 %s", svc.Masked)
	st, r := showUnit(x, svc)
	if r.Err != nil {
		return Failed("%v", r.Err)
	}
	if st["LoadState"] == "not-found" {
		return unitNotFound(svc.Masked)
	}
	if st.active() {
		return Done("服务已在运行（%s），无需再次启动", st.describe()).WithCode(0)
	}
	x.Info("正在启动服务……")
	start := time.Now()
	if res := x.Remote(Sh(x.Sudo()+"systemctl start %s", svc), RunOpts{Capture: true}); !res.OK() {
		journalTail(x, svc, 20)
		return procFailure("启动服务失败", res)
	}
	wait := time.Duration(x.V.Int("wait")) * time.Second
	for {
		st, r = showUnit(x, svc)
		if r.Err != nil {
			return Failed("%v", r.Err)
		}
		if st.active() {
			break
		}
		switch st["ActiveState"] {
		case "failed":
			journalTail(x, svc, 30)
			return Failed("服务启动失败：状态 %s，结果 %s（详见上方日志）", st.describe(), st["Result"])
		case "inactive":
			if st["ConditionResult"] == "no" {
				return Failed("服务没有启动：单元文件中的启动条件（Condition…）不满足，请检查程序文件是否已覆盖到位")
			}
			if time.Since(start) > 3*time.Second {
				journalTail(x, svc, 30)
				return Failed("服务启动后立即退出（inactive），详见上方日志")
			}
		}
		if time.Since(start) > wait {
			journalTail(x, svc, 30)
			return Failed("等待 %d 秒后服务仍未进入运行状态（%s）", int(wait.Seconds()), st.describe())
		}
		x.Info("等待服务启动……（当前 %s）", st.describe())
		if !x.Sleep(time.Second) {
			return Failed("已取消")
		}
	}
	elapsed := time.Since(start)
	pid, restarts := st["MainPID"], st["NRestarts"]
	x.Info("服务已进入运行状态：%s，耗时 %s", st.describe(), HumanDuration(elapsed))
	if obs := x.V.Int("observe"); obs > 0 {
		x.Info("观察 %d 秒，确认服务没有退出……", obs)
		if !x.Sleep(time.Duration(obs) * time.Second) {
			return Failed("已取消")
		}
		st, r = showUnit(x, svc)
		if r.Err != nil {
			return Failed("%v", r.Err)
		}
		if !st.active() || st["MainPID"] != pid || (restarts != "" && st["NRestarts"] != restarts) {
			journalTail(x, svc, 30)
			return Failed("服务启动后 %d 秒内退出或重启（现在 %s），详见上方日志", obs, st.describe())
		}
	}
	return Done("服务已启动：%s", st.describe()).WithCode(0)
}

// ---------- 服务状态 ----------

var serviceStatus = &Action{
	ID: "service.status", Name: "检查服务状态", Title: "检查服务状态", Kind: model.KindRemote,
	Summary: "显示 systemctl status，并确认服务处于运行状态",
	Behavior: []string{
		"执行：systemctl status 服务名（显示原始输出）",
		"执行后：汇总运行状态、主进程、已运行时长、内存占用与重启次数",
		"判断：服务不是 active (running) 时失败，并自动显示最近日志",
	},
	Params:  []Param{serviceParam},
	Timeout: 60,
	check:   checkServiceName,
	plan: func(p *Plan) {
		p.Remote(Sh("systemctl status %s --no-pager -l -n 0", p.V.Pair("service")), "")
	},
	run: runStatus,
}

func runStatus(x *Env) Result {
	svc := x.V.Pair("service")
	x.Info("检查服务 %s 的运行状态", svc.Masked)
	st, r := showUnit(x, svc)
	if r.Err != nil {
		return Failed("%v", r.Err)
	}
	if st["LoadState"] == "not-found" {
		return unitNotFound(svc.Masked)
	}
	// 刚启动时可能仍在 activating，最多等 10 秒。
	for i := 0; i < 10 && st["ActiveState"] == "activating"; i++ {
		x.Info("服务正在启动（activating），等待中……")
		if !x.Sleep(time.Second) {
			return Failed("已取消")
		}
		st, _ = showUnit(x, svc)
	}
	x.Remote(Sh("systemctl status %s --no-pager -l -n 0", svc), RunOpts{})
	if !st.active() {
		journalTail(x, svc, 20)
		return Failed("服务没有运行：%s，结果 %s", st.describe(), st["Result"])
	}
	var parts []string
	if t := parseSystemdTime(st["ActiveEnterTimestamp"]); !t.IsZero() {
		parts = append(parts, "已运行 "+HumanDuration(time.Since(t).Round(time.Second)))
	}
	if mem, err := strconv.ParseInt(st["MemoryCurrent"], 10, 64); err == nil && mem > 0 {
		parts = append(parts, "内存 "+HumanSize(mem))
	}
	if n := st["NRestarts"]; n != "" {
		parts = append(parts, "自动重启 "+n+" 次")
	}
	summary := "服务运行正常：" + st.describe()
	if len(parts) > 0 {
		summary += "，" + strings.Join(parts, "，")
	}
	return Done("%s", summary).WithCode(0)
}

// parseSystemdTime 解析 systemctl show 的时间（showUnit 以 TZ=UTC 运行，格式如 "Wed 2026-12-16 10:14:45 UTC"）。
func parseSystemdTime(s string) time.Time {
	t, err := time.Parse("Mon 2006-01-02 15:04:05 MST", strings.TrimSpace(s))
	if err != nil {
		return time.Time{}
	}
	if name, _ := t.Zone(); name != "UTC" {
		return time.Time{}
	}
	return t
}

// ---------- 服务日志 ----------

var logErrorRe = regexp.MustCompile(`(?i)(\bfail:|\bcrit:|\berror\b|\bexception\b|unhandled|fatal)`)

var serviceLogs = &Action{
	ID: "service.logs", Name: "查看服务日志", Title: "查看服务日志", Kind: model.KindRemote,
	Summary: "显示 journalctl 中该服务最近的日志，并提示其中的错误行",
	Behavior: []string{
		"执行：journalctl -u 服务名 -n 行数 --no-pager",
		"执行后：统计疑似错误的日志行（fail:、crit:、Exception 等）并单独列出",
		"判断：只读取日志，有错误行时给出警告但不判为失败",
	},
	Params: []Param{
		serviceParam,
		{Key: "lines", Label: "显示行数", Type: TNumber, Default: "50", Min: 1, Max: 5000},
		{Key: "sinceExecution", Label: "只看本次执行以来的日志", Type: TBool, Default: "false", Help: "按执行创建时间过滤；服务器时钟不准时可能漏掉日志"},
	},
	Timeout: 60,
	check:   checkServiceName,
	plan: func(p *Plan) {
		p.Remote(logsCmd(p.V, p.Res.ExecTime()), "")
	},
	run: runLogs,
}

func logsCmd(v *Values, since time.Time) Pair {
	format := "journalctl -u %s -n " + strconv.Itoa(v.Int("lines")) + " --no-pager"
	if v.Bool("sinceExecution") && !since.IsZero() {
		format += fmt.Sprintf(" --since @%d", since.Add(-time.Minute).Unix())
	}
	return Sh(format, v.Pair("service"))
}

func runLogs(x *Env) Result {
	svc := x.V.Pair("service")
	x.Info("查看服务 %s 最近 %d 行日志", svc.Masked, x.V.Int("lines"))
	r := x.Remote(logsCmd(x.V, x.ExecTime), RunOpts{Capture: true})
	if r.Err != nil {
		return Failed("%v", r.Err)
	}
	if strings.Contains(strings.Join(r.ErrOut, "\n"), "insufficient permissions") || strings.Contains(strings.Join(r.Out, "\n"), "No journal files were opened") {
		x.Warn("登录用户无权读取完整的系统日志：请把该用户加入 systemd-journal 组（usermod -aG systemd-journal 用户名）")
	}
	if r.Code != 0 {
		return procFailure("读取日志失败", r)
	}
	var bad []string
	for _, l := range r.Out {
		if logErrorRe.MatchString(l) {
			bad = append(bad, l)
		}
	}
	lines := 0
	for _, l := range r.Out {
		if !strings.HasPrefix(l, "-- ") {
			lines++
		}
	}
	if len(bad) > 0 {
		x.Warn("其中 %d 行疑似错误：", len(bad))
		for i, l := range bad {
			if i == 10 {
				x.Warn("  ……还有 %d 行", len(bad)-10)
				break
			}
			x.Warn("  %s", l)
		}
		return Done("显示了 %d 行日志，其中 %d 行疑似错误，请检查", lines, len(bad)).WithCode(0)
	}
	return Done("显示了 %d 行日志，没有发现错误", lines).WithCode(0)
}
