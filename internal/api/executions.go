package api

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"xxdeploy/internal/check"
	"xxdeploy/internal/model"
	"xxdeploy/internal/store"
)

func (s *Server) handleListExecutions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	f := store.ExecFilter{PipelineID: q.Get("pipelineId"), Status: q.Get("status"), Limit: limit, Offset: offset}
	switch q.Get("open") {
	case "1", "true":
		v := true
		f.Open = &v
	case "0", "false":
		v := false
		f.Open = &v
	}
	items, total, err := s.store.ListExecutions(f)
	if err != nil {
		writeError(w, err)
		return
	}
	for i := range items {
		s.engine.Decorate(&items[i])
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
}

func (s *Server) handleCreateExecution(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PipelineID string `json:"pipelineId"`
		Version    string `json:"version"`
	}
	if err := readJSON(w, r, &req); err != nil {
		badRequest(w, "%v", err)
		return
	}
	if req.PipelineID == "" {
		badRequest(w, "缺少 pipelineId")
		return
	}
	if utf8.RuneCountInString(req.Version) > 100 {
		badRequest(w, "版本标识过长")
		return
	}
	x, err := s.engine.CreateExecution(req.PipelineID, req.Version, s.operator())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, x)
}

func (s *Server) handleGetExecution(w http.ResponseWriter, r *http.Request) {
	d, err := s.engine.Detail(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) accepted(w http.ResponseWriter, err error) {
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

// handleRunNext 执行下一步（页面只提供这一种执行方式）。
func (s *Server) handleRunNext(w http.ResponseWriter, r *http.Request) {
	s.accepted(w, s.engine.RunNext(r.PathValue("id"), s.operator()))
}

// handleRunStep 执行指定步骤，只能是下一步。
func (s *Server) handleRunStep(w http.ResponseWriter, r *http.Request) {
	s.accepted(w, s.engine.RunStep(r.PathValue("id"), r.PathValue("stepId"), s.operator()))
}

// handleRunFrom 从下一步开始连续执行剩余步骤（供脚本使用）。
func (s *Server) handleRunFrom(w http.ResponseWriter, r *http.Request) {
	s.accepted(w, s.engine.RunFrom(r.PathValue("id"), r.PathValue("stepId"), s.operator()))
}

// handleRunAuto 自动执行：立即执行下一步，之后每步完成后倒计时 5 秒继续（需要确认的步骤仍等待确认）。
func (s *Server) handleRunAuto(w http.ResponseWriter, r *http.Request) {
	s.accepted(w, s.engine.RunAuto(r.PathValue("id"), s.operator()))
}

// handleStopAuto 取消自动执行：当前步骤完成后不再继续。
func (s *Server) handleStopAuto(w http.ResponseWriter, r *http.Request) {
	s.accepted(w, s.engine.StopAuto(r.PathValue("id")))
}

// handleSkipWait 跳过倒计时，立即执行下一步。
func (s *Server) handleSkipWait(w http.ResponseWriter, r *http.Request) {
	s.accepted(w, s.engine.SkipWait(r.PathValue("id")))
}

func (s *Server) handleClose(w http.ResponseWriter, r *http.Request) {
	if err := s.engine.Close(r.PathValue("id"), s.operator()); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleConfirm(w http.ResponseWriter, r *http.Request) {
	var req struct {
		StepID  string `json:"stepId"`
		Approve bool   `json:"approve"`
	}
	if err := readJSON(w, r, &req); err != nil {
		badRequest(w, "%v", err)
		return
	}
	if err := s.engine.Confirm(r.PathValue("id"), req.StepID, req.Approve); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	if err := s.engine.Cancel(r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	q := r.URL.Query()
	stepID := q.Get("stepId")
	attempt, _ := strconv.Atoi(q.Get("attempt"))
	if q.Get("download") != "" {
		name := "xxdeploy-" + id
		if stepID != "" {
			name += "-" + stepID
		}
		if _, err := s.store.GetExecution(id, false); err != nil {
			writeError(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", attachmentName(name+".log"))
		if err := s.engine.WriteText(w, id, stepID, attempt); err != nil {
			fmt.Fprintf(w, "\n导出失败：%v\n", err)
		}
		return
	}
	if stepID == "" {
		badRequest(w, "缺少 stepId")
		return
	}
	from, _ := strconv.Atoi(q.Get("from"))
	limit, _ := strconv.Atoi(q.Get("limit"))
	page, err := s.engine.ReadLines(id, stepID, attempt, from, limit)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// handlePreview 按执行快照与真实执行 ID 解析各步骤命令，用于执行前展示。
func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	x, err := s.store.GetExecution(r.PathValue("id"), true)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": check.DryRunIn(x.Snapshot, s.Settings(), s.lookupEnv, x.Snapshot.Server, x.ID, x.CreatedAt, x.WorkDir)})
}

// handleStream SSE 实时推送：首帧为 snapshot，之后为 execution/step/log 事件。
func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "不支持流式响应"})
		return
	}
	sub, err := s.engine.Subscribe(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	defer s.engine.Hub().Unsubscribe(sub)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	io.WriteString(w, "retry: 1500\n\n")
	fl.Flush()

	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.done:
			return
		case <-ping.C:
			io.WriteString(w, ": ping\n\n")
			fl.Flush()
		case frame, ok := <-sub.C:
			if !ok {
				return // 缓冲已满被断开，浏览器会自动重连并补齐
			}
			w.Write(frame)
			// 合并已就绪的帧后统一 flush，降低大量输出时的开销。
			for n := 0; n < 512; n++ {
				select {
				case f, ok := <-sub.C:
					if !ok {
						fl.Flush()
						return
					}
					w.Write(f)
					continue
				default:
				}
				break
			}
			fl.Flush()
		}
	}
}

// ---------- 设置 ----------

type credentialStatus struct {
	Name   string `json:"name"`
	Ready  bool   `json:"ready"`
	Detail string `json:"detail"`
}

func (s *Server) credentialStatus(st model.Settings) []credentialStatus {
	out := []credentialStatus{}
	for _, c := range st.Credentials {
		cs := credentialStatus{Name: c.Name}
		switch c.Type {
		case model.CredSecret:
			if v, ok := s.lookupEnv(c.EnvVar); ok && v != "" {
				cs.Ready, cs.Detail = true, "环境变量 "+c.EnvVar+" 已设置"
			} else {
				cs.Detail = "环境变量 " + c.EnvVar + " 未设置（设置后需重启 xxdeploy）"
			}
		default:
			cs.Detail = "未知类型"
		}
		out = append(out, cs)
	}
	return out
}

func (s *Server) settingsResponse() map[string]any {
	st := s.Settings()
	s.settingsMu.RLock()
	saved := s.settings.WithDefaults()
	s.settingsMu.RUnlock()
	return map[string]any{
		"settings":    saved,
		"credentials": s.credentialStatus(st),
		"info": map[string]any{
			"dataDir":           s.cfg.DataDir,
			"defaultLogDir":     s.DefaultLogDir(),
			"effectiveLogDir":   st.LogDir,
			"defaultWorkRoot":   s.DefaultWorkRoot(),
			"effectiveWorkRoot": st.WorkRoot,
			"keepWorkDirs":      st.KeepWork(),
			"listenAddr":        s.listenAddr(),
			"version":           s.cfg.Version,
			"operator":          s.operator(),
			// 桌面版每次启动自动选择空闲端口，监听地址设置只对浏览器版生效
			"desktop":         s.cfg.Desktop != nil,
			"restartRequired": s.cfg.Desktop == nil && saved.ListenAddr != s.listenAddr(),
		},
	}
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.settingsResponse())
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var st model.Settings
	if err := readJSON(w, r, &st); err != nil {
		badRequest(w, "%v", err)
		return
	}
	st = st.WithDefaults()
	st.ListenAddr = strings.TrimSpace(st.ListenAddr)
	st.LogDir = strings.TrimSpace(st.LogDir)
	st.WorkRoot = strings.TrimSpace(st.WorkRoot)
	if err := validateSettings(&st); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	if err := s.store.SaveSettings(st); err != nil {
		writeError(w, err)
		return
	}
	s.settingsMu.Lock()
	s.settings = st
	s.settingsMu.Unlock()
	writeJSON(w, http.StatusOK, s.settingsResponse())
}
