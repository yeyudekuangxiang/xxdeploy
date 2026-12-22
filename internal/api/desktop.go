package api

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Desktop 桌面版提供的本机能力。浏览器版为 nil，对应的接口返回 404。
//
// 桌面版的窗口加载的就是本机服务的页面（与浏览器版完全相同），
// 只有网页里做不到的事情（保存文件对话框、用系统浏览器打开）通过这里交给原生实现。
type Desktop interface {
	// SaveFile 弹出保存文件对话框，返回用户选择的路径；用户取消时返回空字符串。
	SaveFile(defaultName string) (string, error)
	// OpenURL 用系统默认浏览器打开链接。
	OpenURL(url string) error
	// OpenPath 用系统文件管理器（访达 / 资源管理器）打开目录。
	OpenPath(dir string) error
}

// 可以通过「另存为」保存的接口：执行日志与流程导出。
var savablePath = regexp.MustCompile(`^/api/(executions/[^/]+/logs|pipelines/export|pipelines/[^/]+/export)$`)

func (s *Server) desktopOnly(w http.ResponseWriter) bool {
	if s.cfg.Desktop == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "仅桌面版可用"})
		return false
	}
	return true
}

// handleDesktopSave 桌面版下载：网页视图不能处理附件下载，改为在服务端取得同样的内容，
// 弹出系统的保存对话框，写入用户选择的位置。
func (s *Server) handleDesktopSave(w http.ResponseWriter, r *http.Request) {
	if !s.desktopOnly(w) {
		return
	}
	var req struct {
		URL string `json:"url"`
	}
	if err := readJSON(w, r, &req); err != nil {
		badRequest(w, "%v", err)
		return
	}
	u, err := url.Parse(strings.TrimSpace(req.URL))
	if err != nil || u.Scheme != "" || u.Host != "" || !savablePath.MatchString(u.Path) {
		badRequest(w, "不支持保存该地址：%s", req.URL)
		return
	}

	tmp, err := os.CreateTemp("", "xxdeploy-save-*")
	if err != nil {
		writeError(w, err)
		return
	}
	defer func() {
		tmp.Close()
		os.Remove(tmp.Name())
	}()
	// 以同一个登录身份在进程内请求原接口，响应写入临时文件（日志可能很大，不放内存）
	inner, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u.RequestURI(), nil)
	if err != nil {
		badRequest(w, "%v", err)
		return
	}
	inner.Host = r.Host
	for _, h := range []string{"Cookie", "Authorization"} {
		if v := r.Header.Get(h); v != "" {
			inner.Header.Set(h, v)
		}
	}
	rec := &fileRecorder{header: http.Header{}, f: tmp}
	s.mux.ServeHTTP(rec, inner)
	if rec.status == 0 {
		rec.status = http.StatusOK
	}
	if rec.err != nil {
		writeError(w, fmt.Errorf("读取内容失败：%w", rec.err))
		return
	}
	if rec.status != http.StatusOK {
		// 原样返回原接口的错误（JSON）
		if _, err := tmp.Seek(0, io.SeekStart); err == nil {
			w.Header().Set("Content-Type", rec.header.Get("Content-Type"))
			w.WriteHeader(rec.status)
			io.Copy(w, io.LimitReader(tmp, 64<<10))
		}
		return
	}

	name := "xxdeploy.txt"
	if _, params, err := mime.ParseMediaType(rec.header.Get("Content-Disposition")); err == nil && params["filename"] != "" {
		name = filepath.Base(params["filename"])
	}
	dest, err := s.cfg.Desktop.SaveFile(name)
	if err != nil {
		writeError(w, fmt.Errorf("打开保存对话框失败：%w", err))
		return
	}
	if dest == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "cancelled": true})
		return
	}
	if err := copyFileTo(tmp, dest); err != nil {
		writeError(w, fmt.Errorf("保存到 %s 失败：%w", dest, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": dest})
}

func copyFileTo(src *os.File, dest string) error {
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, src); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// fileRecorder 把进程内请求的响应写入文件。
type fileRecorder struct {
	header http.Header
	status int
	f      *os.File
	err    error
}

func (r *fileRecorder) Header() http.Header { return r.header }

func (r *fileRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
}

func (r *fileRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.f.Write(p)
	if err != nil && r.err == nil {
		r.err = err
	}
	return n, err
}

// handleDesktopOpenBrowser 在系统浏览器中打开当前页面（带登录令牌），与桌面窗口共用同一个服务。
func (s *Server) handleDesktopOpenBrowser(w http.ResponseWriter, r *http.Request) {
	if !s.desktopOnly(w) {
		return
	}
	if err := s.cfg.Desktop.OpenURL(s.LoginURL()); err != nil {
		writeError(w, fmt.Errorf("打开浏览器失败：%w", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleDesktopOpenFolder 在访达 / 资源管理器中打开数据目录、日志目录或工作目录。
func (s *Server) handleDesktopOpenFolder(w http.ResponseWriter, r *http.Request) {
	if !s.desktopOnly(w) {
		return
	}
	var req struct {
		Dir string `json:"dir"`
	}
	if err := readJSON(w, r, &req); err != nil {
		badRequest(w, "%v", err)
		return
	}
	st := s.Settings()
	var dir string
	switch req.Dir {
	case "data":
		dir = s.cfg.DataDir
	case "logs":
		dir = st.LogDir
	case "work":
		dir = st.WorkRoot
	default:
		badRequest(w, "未知目录：%s", req.Dir)
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeError(w, err)
		return
	}
	if err := s.cfg.Desktop.OpenPath(dir); err != nil {
		writeError(w, errors.Join(fmt.Errorf("打开目录 %s 失败", dir), err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": dir})
}
