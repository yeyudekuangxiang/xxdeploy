// Package api 提供本地 HTTP 接口、SSE 推送、鉴权与前端静态资源。
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"xxdeploy/internal/engine"
	"xxdeploy/internal/model"
	"xxdeploy/internal/store"
)

// Config 服务配置。
type Config struct {
	Store   *store.Store
	DataDir string
	Dev     bool
	Static  fs.FS
	Version string
	// Desktop 桌面版提供的本机能力（保存对话框、打开浏览器）；浏览器版为 nil。
	Desktop Desktop
	// LookupEnv 测试时可替换环境变量来源。
	LookupEnv func(string) (string, bool)
}

// Server HTTP 服务。
type Server struct {
	cfg       Config
	store     *store.Store
	engine    *engine.Engine
	auth      *auth
	lookupEnv func(string) (string, bool)

	settingsMu sync.RWMutex
	settings   model.Settings

	addr      atomic.Value // 实际监听地址
	done      chan struct{}
	closeOnce sync.Once

	mux *http.ServeMux // 路由（不含中间件），桌面版保存文件时在进程内请求原接口
}

// New 创建服务（含执行引擎）。
func New(cfg Config) (*Server, error) {
	st, err := cfg.Store.GetSettings()
	if err != nil {
		return nil, fmt.Errorf("读取设置失败: %w", err)
	}
	a, err := newAuth(filepath.Join(cfg.DataDir, "token"))
	if err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, store: cfg.Store, auth: a, settings: st, done: make(chan struct{}), lookupEnv: cfg.LookupEnv}
	if s.lookupEnv == nil {
		s.lookupEnv = os.LookupEnv
	}
	s.addr.Store(st.ListenAddr)
	if err := s.migrateLegacy(); err != nil {
		return nil, fmt.Errorf("迁移旧版数据失败: %w", err)
	}
	s.engine = engine.New(engine.Options{
		Store:           cfg.Store,
		Settings:        s.Settings,
		DefaultLogDir:   s.DefaultLogDir(),
		DefaultWorkRoot: s.DefaultWorkRoot(),
		LookupEnv:       s.lookupEnv,
	})
	s.mux = s.routes()
	return s, nil
}

// Engine 返回执行引擎（测试用）。
func (s *Server) Engine() *engine.Engine { return s.engine }

// ActiveExecutions 正在运行的执行数（步骤执行中、等待确认或自动执行倒计时中）。桌面版退出前用来提示。
func (s *Server) ActiveExecutions() int { return s.engine.ActiveCount() }

// DefaultLogDir 默认日志目录。
func (s *Server) DefaultLogDir() string { return filepath.Join(s.cfg.DataDir, "logs") }

// DefaultWorkRoot 默认工作目录：每次执行在其下建立独立的目录。
func (s *Server) DefaultWorkRoot() string { return filepath.Join(s.cfg.DataDir, "work") }

// Settings 返回当前设置。
func (s *Server) Settings() model.Settings {
	s.settingsMu.RLock()
	defer s.settingsMu.RUnlock()
	st := s.settings.WithDefaults()
	if strings.TrimSpace(st.LogDir) == "" {
		st.LogDir = s.DefaultLogDir()
	}
	if strings.TrimSpace(st.WorkRoot) == "" {
		st.WorkRoot = s.DefaultWorkRoot()
	}
	return st
}

// SetAddr 记录实际监听地址（用于 Host 校验与登录链接）。
func (s *Server) SetAddr(addr string) { s.addr.Store(addr) }

func (s *Server) listenAddr() string { return s.addr.Load().(string) }

// Addr 实际监听地址。
func (s *Server) Addr() string { return s.listenAddr() }

// Token 当前访问令牌。
func (s *Server) Token() string { return s.auth.get() }

// LoginURL 带令牌的登录链接。
func (s *Server) LoginURL() string {
	return fmt.Sprintf("http://%s/api/auth/enter?token=%s", s.listenAddr(), url.QueryEscape(s.auth.get()))
}

// Close 停止所有执行、断开 SSE。
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		close(s.done)
		s.engine.Shutdown(15 * time.Second)
	})
}

func (s *Server) operator() string {
	if n := strings.TrimSpace(s.Settings().OperatorName); n != "" {
		return n
	}
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "本机用户"
}

// Handler 返回完整的 HTTP 处理链。
func (s *Server) Handler() http.Handler {
	return s.securityHeaders(s.hostCheck(s.apiGuard(s.mux)))
}

func (s *Server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	// 鉴权
	mux.HandleFunc("GET /api/auth/check", s.handleAuthCheck)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("GET /api/auth/enter", s.handleEnter)
	mux.HandleFunc("POST /api/auth/rotate", s.handleRotate)
	// 流程
	mux.HandleFunc("GET /api/pipelines", s.handleListPipelines)
	mux.HandleFunc("POST /api/pipelines", s.handleCreatePipeline)
	mux.HandleFunc("GET /api/pipelines/export", s.handleExportAll)
	mux.HandleFunc("POST /api/pipelines/import", s.handleImport)
	mux.HandleFunc("POST /api/pipelines/validate", s.handleValidate)
	mux.HandleFunc("POST /api/pipelines/dry-run", s.handleDryRun)
	mux.HandleFunc("POST /api/pipelines/preflight", s.handlePreflight)
	mux.HandleFunc("GET /api/pipelines/{id}", s.handleGetPipeline)
	mux.HandleFunc("PUT /api/pipelines/{id}", s.handleUpdatePipeline)
	mux.HandleFunc("DELETE /api/pipelines/{id}", s.handleDeletePipeline)
	mux.HandleFunc("POST /api/pipelines/{id}/copy", s.handleCopyPipeline)
	mux.HandleFunc("GET /api/pipelines/{id}/export", s.handleExportOne)
	mux.HandleFunc("POST /api/pipelines/{id}/validate", s.handleValidate)
	mux.HandleFunc("POST /api/pipelines/{id}/dry-run", s.handleDryRun)
	mux.HandleFunc("POST /api/pipelines/{id}/preflight", s.handlePreflight)
	mux.HandleFunc("GET /api/templates", s.handleTemplates)
	mux.HandleFunc("GET /api/actions", s.handleActions)
	// 服务器
	mux.HandleFunc("GET /api/servers", s.handleListServers)
	mux.HandleFunc("POST /api/servers", s.handleCreateServer)
	mux.HandleFunc("POST /api/servers/test", s.handleTestServer)
	mux.HandleFunc("GET /api/servers/{id}", s.handleGetServer)
	mux.HandleFunc("PUT /api/servers/{id}", s.handleUpdateServer)
	mux.HandleFunc("DELETE /api/servers/{id}", s.handleDeleteServer)
	mux.HandleFunc("POST /api/servers/{id}/test", s.handleTestServer)
	mux.HandleFunc("POST /api/servers/{id}/trust", s.handleTrustServer)
	// 代码仓库
	mux.HandleFunc("GET /api/repositories", s.handleListRepos)
	mux.HandleFunc("POST /api/repositories", s.handleCreateRepo)
	mux.HandleFunc("POST /api/repositories/test", s.handleTestRepo)
	mux.HandleFunc("GET /api/repositories/{id}", s.handleGetRepo)
	mux.HandleFunc("PUT /api/repositories/{id}", s.handleUpdateRepo)
	mux.HandleFunc("DELETE /api/repositories/{id}", s.handleDeleteRepo)
	mux.HandleFunc("POST /api/repositories/{id}/test", s.handleTestRepo)
	mux.HandleFunc("GET /api/repositories/{id}/projects", s.handleRepoProjects)
	mux.HandleFunc("GET /api/tools", s.handleTools)
	// 执行
	mux.HandleFunc("GET /api/executions", s.handleListExecutions)
	mux.HandleFunc("POST /api/executions", s.handleCreateExecution)
	mux.HandleFunc("GET /api/executions/{id}", s.handleGetExecution)
	mux.HandleFunc("POST /api/executions/{id}/run-next", s.handleRunNext)
	mux.HandleFunc("POST /api/executions/{id}/run-step/{stepId}", s.handleRunStep)
	mux.HandleFunc("POST /api/executions/{id}/run-from/{stepId}", s.handleRunFrom)
	mux.HandleFunc("POST /api/executions/{id}/run-auto", s.handleRunAuto)
	mux.HandleFunc("POST /api/executions/{id}/auto-stop", s.handleStopAuto)
	mux.HandleFunc("POST /api/executions/{id}/auto-skip", s.handleSkipWait)
	mux.HandleFunc("POST /api/executions/{id}/confirm", s.handleConfirm)
	mux.HandleFunc("POST /api/executions/{id}/cancel", s.handleCancel)
	mux.HandleFunc("POST /api/executions/{id}/close", s.handleClose)
	mux.HandleFunc("GET /api/executions/{id}/logs", s.handleLogs)
	mux.HandleFunc("GET /api/executions/{id}/stream", s.handleStream)
	mux.HandleFunc("GET /api/executions/{id}/preview", s.handlePreview)
	// 设置
	mux.HandleFunc("GET /api/settings", s.handleGetSettings)
	mux.HandleFunc("PUT /api/settings", s.handlePutSettings)
	// 桌面版（浏览器版返回 404）
	mux.HandleFunc("POST /api/desktop/save", s.handleDesktopSave)
	mux.HandleFunc("POST /api/desktop/open-browser", s.handleDesktopOpenBrowser)
	mux.HandleFunc("POST /api/desktop/open-folder", s.handleDesktopOpenFolder)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "接口不存在"})
	})
	mux.HandleFunc("/", s.handleStatic)
	return mux
}

// ---------- 中间件 ----------

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		if !s.cfg.Dev {
			h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		}
		next.ServeHTTP(w, r)
	})
}

func isLoopbackHost(host string) bool {
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// allowedHost 校验 Host/Origin 中的主机：必须是回环地址且端口与监听端口一致（开发模式不校验端口）。
func (s *Server) allowedHost(hostport string) bool {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host, port = hostport, ""
	}
	if !isLoopbackHost(host) {
		return false
	}
	if s.cfg.Dev {
		return true
	}
	_, lport, err := net.SplitHostPort(s.listenAddr())
	if err != nil {
		return false
	}
	return port == lport
}

// hostCheck 防 DNS 重绑定：只接受回环地址的 Host 头。
func (s *Server) hostCheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.allowedHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// apiGuard 对 /api/ 做跨站来源校验与令牌鉴权。
func (s *Server) apiGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if site := r.Header.Get("Sec-Fetch-Site"); site == "cross-site" {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "拒绝跨站请求"})
				return
			}
			if origin := r.Header.Get("Origin"); origin != "" {
				u, err := url.Parse(origin)
				if err != nil || !s.allowedHost(u.Host) {
					writeJSON(w, http.StatusForbidden, map[string]string{"error": "拒绝跨站请求"})
					return
				}
			}
		}
		switch r.URL.Path {
		case "/api/auth/login", "/api/auth/enter", "/api/auth/check":
			next.ServeHTTP(w, r)
			return
		}
		if !s.auth.check(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "未登录或令牌已失效"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---------- 静态资源 ----------

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.cfg.Static == nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, "前端尚未构建：请在 web 目录执行 npm install && npm run build 后重新编译 xxdeploy。\n")
		return
	}
	p := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if p == "" {
		p = "index.html"
	}
	if fi, err := fs.Stat(s.cfg.Static, p); err != nil || fi.IsDir() {
		if path.Ext(p) != "" && p != "index.html" {
			http.NotFound(w, r)
			return
		}
		p = "index.html" // 前端路由回退
	}
	if strings.HasPrefix(p, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeFileFS(w, r, s.cfg.Static, p)
}

// ---------- JSON 工具 ----------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		log.Printf("写响应失败: %v", err)
	}
}

func writeError(w http.ResponseWriter, err error) {
	var ee *engine.Error
	switch {
	case errors.As(err, &ee):
		writeJSON(w, ee.Code, ee)
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "记录不存在"})
	default:
		log.Printf("内部错误: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
}

func badRequest(w http.ResponseWriter, format string, args ...any) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf(format, args...)})
}

const maxBody = 10 << 20

func readJSON(w http.ResponseWriter, r *http.Request, v any) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		return fmt.Errorf("读取请求失败: %w", err)
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("JSON 格式错误: %w", err)
	}
	return nil
}

// readOptionalJSON 读取可选请求体，返回是否存在。
func readOptionalJSON(w http.ResponseWriter, r *http.Request, v any) (bool, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		return false, fmt.Errorf("读取请求失败: %w", err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return false, nil
	}
	if err := json.Unmarshal(body, v); err != nil {
		return false, fmt.Errorf("JSON 格式错误: %w", err)
	}
	return true, nil
}

// attachmentName 生成支持中文的下载文件名头。
func attachmentName(name string) string {
	ascii := strings.Map(func(r rune) rune {
		if r < 128 && r != '"' && r != '\\' && r > 31 {
			return r
		}
		return '_'
	}, name)
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, ascii, url.PathEscape(name))
}
