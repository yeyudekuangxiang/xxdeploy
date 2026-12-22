package engine

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"xxdeploy/internal/actions"
	"xxdeploy/internal/model"
	"xxdeploy/internal/store"
)

// LogPage 一页日志。
type LogPage struct {
	Lines   []model.LogLine `json:"lines"`
	Next    int             `json:"next"`
	HasMore bool            `json:"hasMore"`
}

var linePrefix = []byte(`{"k":"line"`)

// eachLine 逐行读取日志文件中的输出行。fn 返回 false 时停止。
func eachLine(path string, fn func(rec *lineRec) bool) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 256*1024), 8*1024*1024)
	for sc.Scan() {
		b := sc.Bytes()
		if !bytes.HasPrefix(b, linePrefix) {
			continue
		}
		var rec lineRec
		if json.Unmarshal(b, &rec) != nil {
			continue
		}
		if !fn(&rec) {
			break
		}
	}
	return sc.Err()
}

// ReadLines 读取某个步骤尝试从第 from 行开始的日志。
func (e *Engine) ReadLines(execID, stepID string, attempt, from, limit int) (*LogPage, error) {
	r, err := e.store.GetStepRun(execID, stepID, attempt)
	if errors.Is(err, store.ErrNotFound) {
		return nil, newErr(404, "步骤执行记录不存在")
	}
	if err != nil {
		return nil, err
	}
	if from < 1 {
		from = 1
	}
	if limit <= 0 || limit > 20000 {
		limit = 5000
	}
	page := &LogPage{Lines: []model.LogLine{}, Next: from}
	if r.LogFile == "" {
		return page, nil
	}
	err = eachLine(r.LogFile, func(rec *lineRec) bool {
		if rec.N < from {
			return true
		}
		if len(page.Lines) >= limit {
			page.HasMore = true
			return false
		}
		page.Lines = append(page.Lines, model.LogLine{StepID: stepID, Attempt: r.Attempt, N: rec.N, T: rec.T, S: rec.S, M: rec.M})
		return true
	})
	page.Next = from + len(page.Lines)
	return page, err
}

var statusLabels = map[string]string{
	model.StatusPending:   "等待",
	model.StatusRunning:   "执行中",
	model.StatusSucceeded: "成功",
	model.StatusFailed:    "失败",
	model.StatusCancelled: "已停止",
	model.StatusSkipped:   "已跳过",
}

// kindLabels 日志行类型在导出文本中的标记。
var kindLabels = map[string]string{
	model.LogOut:  "输出",
	model.LogErr:  "stderr",
	model.LogSys:  "命令",
	model.LogInfo: "说明",
	model.LogOK:   "成功",
	model.LogWarn: "警告",
	model.LogFail: "失败",
}

func kindLabel(k string) string {
	if l, ok := kindLabels[k]; ok {
		return l
	}
	return k
}

func fmtTS(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.Format("2006-01-02 15:04:05")
}

// WriteText 把执行日志导出为纯文本。stepID 为空表示整次执行；attempt<=0 表示全部尝试。
func (e *Engine) WriteText(w io.Writer, execID, stepID string, attempt int) error {
	x, err := e.store.GetExecution(execID, false)
	if errors.Is(err, store.ErrNotFound) {
		return newErr(404, "执行记录不存在")
	}
	if err != nil {
		return err
	}
	runs, err := e.store.ListStepRuns(execID)
	if err != nil {
		return err
	}
	bw := bufio.NewWriter(w)
	defer bw.Flush()
	state := statusLabels[x.Status]
	if !x.Closed && x.Status != model.StatusRunning {
		state += "（未结束）"
	}
	fmt.Fprintf(bw, "发布执行日志\n执行 ID：%s\n流程：%s\n版本标识：%s\n触发人：%s\n状态：%s\n创建：%s  开始：%s  结束：%s\n",
		x.ID, x.PipelineName, orDash(x.Version), orDash(x.TriggeredBy), state,
		fmtTS(&x.CreatedAt), fmtTS(x.StartedAt), fmtTS(x.EndedAt))
	if x.FailedStepName != "" {
		fmt.Fprintf(bw, "失败步骤：%s\n", x.FailedStepName)
	}
	if x.Note != "" {
		fmt.Fprintf(bw, "备注：%s\n", x.Note)
	}
	for _, r := range runs {
		if stepID != "" && r.StepID != stepID {
			continue
		}
		if attempt > 0 && r.Attempt != attempt {
			continue
		}
		fmt.Fprintf(bw, "\n==================== [%02d] %s（%s）第 %d 次 · %s ====================\n",
			r.StepIndex+1, r.StepName, actions.Label(r.Action), r.Attempt, statusLabels[r.Status])
		if r.Location != "" {
			fmt.Fprintf(bw, "执行位置：%s\n", r.Location)
		}
		if r.Command != "" {
			fmt.Fprintf(bw, "命令：\n  %s\n", strings.ReplaceAll(r.Command, "\n", "\n  "))
		}
		if r.RemoteCommand != "" {
			fmt.Fprintf(bw, "远程命令：%s\n", r.RemoteCommand)
		}
		fmt.Fprintf(bw, "开始：%s  结束：%s\n", fmtTS(r.StartedAt), fmtTS(r.EndedAt))
		if r.LogFile != "" {
			if err := eachLine(r.LogFile, func(rec *lineRec) bool {
				fmt.Fprintf(bw, "%s [%s] %s\n", rec.T.Local().Format("15:04:05.000"), kindLabel(rec.S), rec.M)
				return true
			}); err != nil {
				fmt.Fprintf(bw, "（读取日志失败：%v）\n", err)
			}
		}
		exit := "-"
		if r.ExitCode != nil {
			exit = fmt.Sprint(*r.ExitCode)
		}
		fmt.Fprintf(bw, "结果：%s  退出码：%s  耗时：%s\n", statusLabels[r.Status], exit, fmtDuration(time.Duration(r.DurationMs)*time.Millisecond))
		if r.Summary != "" {
			fmt.Fprintf(bw, "摘要：%s\n", r.Summary)
		}
		if r.Error != "" {
			fmt.Fprintf(bw, "原因：%s\n", r.Error)
		}
	}
	return nil
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
