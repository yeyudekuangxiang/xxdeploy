package actions

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"

	"xxdeploy/internal/model"
	"xxdeploy/internal/sshx"
)

var healthHTTP = &Action{
	ID: "health.http", Name: "HTTP 健康检查", Title: "健康检查", Kind: model.KindRemote,
	Summary: "从服务器本机请求应用的健康检查地址，确认应用已经能正常响应",
	Behavior: []string{
		"执行：经 SSH 连接从服务器本机发出 HTTP 请求（目标机不需要安装 curl）",
		"应用刚启动时可能还没开始监听：按设定的次数和间隔重试，并显示每次请求的结果",
		"判断：返回期望的状态码（且包含期望内容）视为成功；全部重试失败时失败",
	},
	Params: []Param{
		{Key: "url", Label: "检查地址", Type: TText, Default: "http://127.0.0.1:5000/health", Required: true, Help: "在服务器上访问的地址，通常是本机地址"},
		{Key: "expectStatus", Label: "期望状态码", Type: TNumber, Default: "200", Min: 100, Max: 599},
		{Key: "expectBody", Label: "响应需包含", Type: TText, Placeholder: "可选，如 ok 或 Healthy"},
		{Key: "retries", Label: "最多请求次数", Type: TNumber, Default: "15", Min: 1, Max: 600},
		{Key: "interval", Label: "重试间隔（秒）", Type: TNumber, Default: "2", Min: 1, Max: 300},
	},
	Timeout: 150,
	check: func(c *Check) {
		u, err := url.Parse(c.V.Get("url"))
		if c.V.Get("url") != "" && (err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "") {
			c.Error("params.url", "的检查地址应为 http:// 或 https:// 开头的完整地址")
		}
	},
	plan: func(p *Plan) {
		p.Builtin(fmt.Sprintf("GET %s（经 SSH 连接从服务器本机请求，最多 %d 次，间隔 %d 秒）", p.V.Masked("url"), p.V.Int("retries"), p.V.Int("interval")))
	},
	run: runHealth,
}

func describeHTTPErr(err error) string {
	msg := err.Error()
	var ue *url.Error
	if errors.As(err, &ue) {
		msg = ue.Err.Error()
	}
	switch {
	case strings.Contains(msg, "连接被拒绝"), strings.Contains(msg, "connection refused"):
		return "连接被拒绝（应用可能还在启动）"
	case strings.Contains(msg, "Timeout"), strings.Contains(msg, "timeout"), strings.Contains(msg, "deadline"):
		return "请求超时"
	case strings.Contains(msg, "EOF"):
		return "连接被应用关闭"
	}
	return msg
}

func runHealth(x *Env) Result {
	target := x.V.Get("url")
	expect := x.V.Int("expectStatus")
	body := x.V.Get("expectBody")
	retries, interval := x.V.Int("retries"), time.Duration(x.V.Int("interval"))*time.Second
	x.Info("健康检查：在服务器 %s上请求 %s，期望 HTTP %d%s", x.TargetLabel(), x.V.Masked("url"), expect, containsNote(body))
	c, err := x.Conn()
	if err != nil {
		return Failed("%v", err)
	}
	client := c.HTTPClient(5 * time.Second)
	useCurl := false
	last := ""
	for i := 1; i <= retries; i++ {
		var status int
		var text string
		var dur time.Duration
		var reqErr error
		if !useCurl {
			start := time.Now()
			resp, err := client.Get(target)
			dur = time.Since(start)
			if errors.Is(err, sshx.ErrForwardingProhibited) {
				if !x.Has("curl") {
					return Failed("服务器禁止 SSH 端口转发，且目标机没有 curl，无法进行健康检查")
				}
				x.Warn("服务器禁止 SSH 端口转发，改用目标机上的 curl 请求")
				useCurl = true
				i--
				continue
			}
			if err != nil {
				reqErr = err
			} else {
				b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
				resp.Body.Close()
				status, text = resp.StatusCode, string(b)
			}
		} else {
			status, text, dur, reqErr = curlOnce(x, target)
		}
		text = strings.TrimSpace(text)
		switch {
		case reqErr != nil:
			last = describeHTTPErr(reqErr)
		case status != expect:
			last = fmt.Sprintf("HTTP %d（期望 %d）%s", status, expect, bodyNote(text))
		case body != "" && !strings.Contains(text, body):
			last = fmt.Sprintf("HTTP %d，但响应中没有「%s」%s", status, body, bodyNote(text))
		default:
			return Done("健康检查通过（第 %d 次请求）：HTTP %d，耗时 %dms%s", i, status, dur.Milliseconds(), bodyNote(text)).WithCode(0)
		}
		if i < retries {
			x.Info("第 %d/%d 次：%s，%d 秒后重试", i, retries, last, int(interval.Seconds()))
			if !x.Sleep(interval) {
				return Failed("已取消")
			}
		} else {
			x.Info("第 %d/%d 次：%s", i, retries, last)
		}
	}
	return Failed("健康检查失败：%d 次请求都没有通过，最后一次：%s", retries, last)
}

func containsNote(body string) string {
	if body == "" {
		return ""
	}
	return "，响应需包含「" + body + "」"
}

func bodyNote(text string) string {
	if text == "" {
		return ""
	}
	text = strings.Join(strings.Fields(text), " ")
	if len([]rune(text)) > 120 {
		text = string([]rune(text)[:120]) + "…"
	}
	return "，响应：" + text
}

// curlOnce 在目标机上用 curl 请求一次（服务器禁止端口转发时使用）。
func curlOnce(x *Env, target string) (int, string, time.Duration, error) {
	start := time.Now()
	r := x.Remote(Sh("curl -sS --max-time 5 -w '\\n__XXDEPLOY_HTTP__%%{http_code}' %s", P(target)), RunOpts{Capture: true, Silent: true})
	dur := time.Since(start)
	if r.Err != nil {
		return 0, "", dur, r.Err
	}
	out := strings.Join(r.Out, "\n")
	i := strings.LastIndex(out, "__XXDEPLOY_HTTP__")
	if r.Code != 0 || i < 0 {
		msg := lastLine(r.ErrOut)
		if strings.Contains(msg, "Connection refused") || strings.Contains(msg, "Failed to connect") {
			return 0, "", dur, errors.New("连接被拒绝")
		}
		return 0, "", dur, fmt.Errorf("curl 失败：%s", msg)
	}
	code, _ := strconv.Atoi(strings.TrimSpace(out[i+len("__XXDEPLOY_HTTP__"):]))
	return code, out[:i], dur, nil
}
