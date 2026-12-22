package api

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
)

const cookieName = "xxdeploy_session"

// auth 本地访问令牌：首次启动生成并保存在数据目录，权限 0600。
type auth struct {
	mu    sync.RWMutex
	path  string
	token string
}

func newAuth(path string) (*auth, error) {
	a := &auth{path: path}
	b, err := os.ReadFile(path)
	switch {
	case err == nil && len(strings.TrimSpace(string(b))) >= 32:
		a.token = strings.TrimSpace(string(b))
	case err == nil || errors.Is(err, os.ErrNotExist):
		if _, err := a.rotate(); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("读取令牌文件失败: %w", err)
	}
	return a, nil
}

func (a *auth) get() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.token
}

func (a *auth) rotate() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(b)
	if err := os.WriteFile(a.path, []byte(tok+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("保存令牌失败: %w", err)
	}
	a.mu.Lock()
	a.token = tok
	a.mu.Unlock()
	return tok, nil
}

func (a *auth) valid(tok string) bool {
	cur := a.get()
	return tok != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(cur)) == 1
}

// check 接受 Cookie 或 Authorization: Bearer。
func (a *auth) check(r *http.Request) bool {
	if c, err := r.Cookie(cookieName); err == nil && a.valid(c.Value) {
		return true
	}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return a.valid(strings.TrimPrefix(h, "Bearer "))
	}
	return false
}

func setSessionCookie(w http.ResponseWriter, tok string) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    tok,
		Path:     "/",
		MaxAge:   30 * 24 * 3600,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) handleAuthCheck(w http.ResponseWriter, r *http.Request) {
	if !s.auth.check(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "operator": s.operator(), "version": s.cfg.Version, "desktop": s.cfg.Desktop != nil})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if err := readJSON(w, r, &req); err != nil {
		badRequest(w, "%v", err)
		return
	}
	tok := strings.TrimSpace(req.Token)
	if !s.auth.valid(tok) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "令牌不正确"})
		return
	}
	setSessionCookie(w, tok)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleEnter 处理启动时打印的登录链接：写入 Cookie 后跳转首页，避免令牌留在地址栏。
func (s *Server) handleEnter(w http.ResponseWriter, r *http.Request) {
	tok := r.URL.Query().Get("token")
	if !s.auth.valid(tok) {
		http.Redirect(w, r, "/login?invalid=1", http.StatusFound)
		return
	}
	setSessionCookie(w, tok)
	http.Redirect(w, r, "/", http.StatusFound)
}

func (s *Server) handleRotate(w http.ResponseWriter, r *http.Request) {
	tok, err := s.auth.rotate()
	if err != nil {
		writeError(w, err)
		return
	}
	setSessionCookie(w, tok)
	writeJSON(w, http.StatusOK, map[string]string{"token": tok, "loginUrl": s.LoginURL()})
}
