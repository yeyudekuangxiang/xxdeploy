package engine

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"xxdeploy/internal/model"
	"xxdeploy/internal/render"
)

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07]*\x07`)

// lineRec 日志文件中的行记录。字段顺序固定，读取时用前缀快速过滤。
type lineRec struct {
	K string    `json:"k"`
	N int       `json:"n"`
	T time.Time `json:"t"`
	S string    `json:"s"`
	M string    `json:"m"`
}

// logWriter 把步骤日志按行写入 JSONL 文件并实时推送（实现 actions.Logger）。
type logWriter struct {
	mu     sync.Mutex
	f      *os.File
	n      int
	masker *render.Masker
	onLine func(model.LogLine)
	closed bool
	werr   bool
}

func newLogWriter(path string, masker *render.Masker, onLine func(model.LogLine)) (*logWriter, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	return &logWriter{f: f, masker: masker, onLine: onLine}, nil
}

func (w *logWriter) writeLocked(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	b = append(b, '\n')
	if _, err := w.f.Write(b); err != nil && !w.werr {
		w.werr = true
		log.Printf("写入日志文件失败: %v", err)
	}
}

// Record 写入 meta/end 等结构化记录。
func (w *logWriter) Record(v any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed {
		w.writeLocked(v)
	}
}

// Mask 敏感信息脱敏。
func (w *logWriter) Mask(s string) string { return w.masker.Mask(s) }

// Emit 写入一行日志（去掉 ANSI 控制符并脱敏）。
func (w *logWriter) Emit(stream, text string) {
	text = w.masker.Mask(ansiRe.ReplaceAllString(text, ""))
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	w.n++
	ln := model.LogLine{N: w.n, T: time.Now(), S: stream, M: text}
	w.writeLocked(lineRec{K: "line", N: ln.N, T: ln.T, S: ln.S, M: ln.M})
	if w.onLine != nil {
		w.onLine(ln)
	}
}

// Sys 写入系统信息（可多行）。
func (w *logWriter) Sys(format string, args ...any) {
	w.emitLines(model.LogSys, fmt.Sprintf(format, args...))
}

func (w *logWriter) emitLines(stream, text string) {
	for _, line := range strings.Split(text, "\n") {
		w.Emit(stream, line)
	}
}

// Lines 已写入行数。
func (w *logWriter) Lines() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.n
}

// Close 关闭文件。
func (w *logWriter) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed {
		w.closed = true
		_ = w.f.Close()
	}
}
