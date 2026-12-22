package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"xxdeploy/internal/check"
	"xxdeploy/internal/engine"
	"xxdeploy/internal/model"
	"xxdeploy/internal/render"
	"xxdeploy/internal/sshx"
	"xxdeploy/internal/store"
)

// serverInput 新建 / 编辑服务器的请求。敏感字段为空表示不修改已保存的内容。
type serverInput struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	User        string `json:"user"`
	AuthType    string `json:"authType"`
	KeySource   string `json:"keySource"` // path | content
	KeyPath     string `json:"keyPath"`
	Description string `json:"description"`
	Password    string `json:"password"`
	KeyContent  string `json:"keyContent"`
	Passphrase  string `json:"passphrase"`
	HostKey     string `json:"hostKey"` // 测试连接后确认信任的主机公钥
	SudoMode    string `json:"sudoMode"`
	// SudoPassword 单独的 sudo 密码（SudoMode 为 custom 时），为空表示不修改。
	SudoPassword string `json:"sudoPassword"`
}

type serverView struct {
	model.Server
	UsedBy []string `json:"usedBy"`
}

var (
	hostRe = regexp.MustCompile(`^[A-Za-z0-9._:\[\]-]+$`)
	userRe = regexp.MustCompile(`^[A-Za-z0-9._][A-Za-z0-9._-]*$`)
)

func (s *Server) knownHosts() []string { return engine.KnownHostsFiles(s.Settings()) }

func (s *Server) sshTimeout() time.Duration {
	return time.Duration(s.Settings().SSHConnectTimeout) * time.Second
}

// usage 返回各服务器被哪些流程使用。
func (s *Server) usage() (map[string][]string, error) {
	list, err := s.store.ListPipelines()
	if err != nil {
		return nil, err
	}
	m := map[string][]string{}
	for _, p := range list {
		if p.Target.ServerID != "" {
			m[p.Target.ServerID] = append(m[p.Target.ServerID], p.Name)
		}
	}
	return m, nil
}

func (s *Server) handleListServers(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListServers()
	if err != nil {
		writeError(w, err)
		return
	}
	used, err := s.usage()
	if err != nil {
		writeError(w, err)
		return
	}
	out := make([]serverView, 0, len(list))
	for _, srv := range list {
		u := used[srv.ID]
		if u == nil {
			u = []string{}
		}
		out = append(out, serverView{Server: srv, UsedBy: u})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGetServer(w http.ResponseWriter, r *http.Request) {
	srv, err := s.store.GetServer(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, srv)
}

// buildServer 合并请求与已保存的服务器，返回待保存的服务器与敏感信息。
func (s *Server) buildServer(in *serverInput, existing *model.Server) (*model.Server, *model.ServerSecrets, error) {
	srv := &model.Server{}
	sec := &model.ServerSecrets{}
	if existing != nil {
		*srv = *existing
		cur, err := s.store.GetServerSecrets(existing.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, nil, err
		}
		*sec = cur
	}
	in.Host = strings.TrimSpace(in.Host)
	in.User = strings.TrimSpace(in.User)
	in.Name = strings.TrimSpace(in.Name)
	if in.Port == 0 {
		in.Port = 22
	}
	switch {
	case in.Host == "":
		return nil, nil, errors.New("请填写主机地址")
	case strings.HasPrefix(in.Host, "-") || !hostRe.MatchString(in.Host):
		return nil, nil, fmt.Errorf("主机地址 %q 格式不正确", in.Host)
	case in.Port < 1 || in.Port > 65535:
		return nil, nil, errors.New("端口应在 1-65535 之间")
	case in.User == "":
		return nil, nil, errors.New("请填写登录用户")
	case !userRe.MatchString(in.User):
		return nil, nil, fmt.Errorf("登录用户 %q 格式不正确", in.User)
	}
	if existing != nil && (existing.Host != in.Host || existing.Port != in.Port) {
		// 地址变了，原来信任的主机密钥不再适用
		srv.HostKey, srv.HostKeyFingerprint = "", ""
	}
	if in.Name == "" {
		in.Name = in.Host
	}
	srv.Name, srv.Host, srv.Port, srv.User = in.Name, in.Host, in.Port, in.User
	srv.Description = strings.TrimSpace(in.Description)
	srv.AuthType = in.AuthType
	switch in.AuthType {
	case model.AuthPassword:
		if in.Password != "" {
			sec.Password = in.Password
		}
		if sec.Password == "" {
			return nil, nil, errors.New("请填写登录密码")
		}
		sec.KeyContent, sec.Passphrase, srv.KeyPath = "", "", ""
	case model.AuthKey:
		sec.Password = ""
		if in.KeySource == "content" || (in.KeySource == "" && in.KeyContent != "") {
			if strings.TrimSpace(in.KeyContent) != "" {
				sec.KeyContent = strings.TrimSpace(in.KeyContent) + "\n"
			}
			if sec.KeyContent == "" {
				return nil, nil, errors.New("请粘贴私钥内容")
			}
			srv.KeyPath = ""
		} else {
			srv.KeyPath = strings.TrimSpace(in.KeyPath)
			sec.KeyContent = ""
			if srv.KeyPath == "" {
				return nil, nil, errors.New("请填写私钥文件路径")
			}
			if _, err := os.Stat(render.ExpandHome(srv.KeyPath)); err != nil {
				return nil, nil, fmt.Errorf("私钥文件 %s 不存在", srv.KeyPath)
			}
		}
		if in.Passphrase != "" {
			sec.Passphrase = in.Passphrase
		}
		if err := checkPrivateKey(srv, sec); err != nil {
			return nil, nil, err
		}
	case model.AuthAgent:
		sec.Password, sec.KeyContent, sec.Passphrase, srv.KeyPath = "", "", "", ""
	default:
		return nil, nil, fmt.Errorf("不支持的登录方式 %q", in.AuthType)
	}
	if hk := strings.TrimSpace(in.HostKey); hk != "" {
		fp, err := sshx.ParseTrustedKey(hk)
		if err != nil {
			return nil, nil, err
		}
		srv.HostKey, srv.HostKeyFingerprint = hk, fp
	}
	if err := applySudo(in, srv, sec); err != nil {
		return nil, nil, err
	}
	return srv, sec, nil
}

// applySudo 设置 sudo 需要密码时的处理方式。密码经标准输入交给服务器上的 sudo，不能含换行。
func applySudo(in *serverInput, srv *model.Server, sec *model.ServerSecrets) error {
	switch in.SudoMode {
	case model.SudoNoPassword:
		sec.SudoPassword = ""
	case model.SudoLogin:
		if srv.AuthType != model.AuthPassword {
			return errors.New("「使用登录密码」只能用于账号密码登录的服务器，请改选「单独的 sudo 密码」")
		}
		if strings.ContainsAny(sec.Password, "\r\n") {
			return errors.New("登录密码含有换行，不能用于 sudo")
		}
		sec.SudoPassword = ""
	case model.SudoCustom:
		if in.SudoPassword != "" {
			sec.SudoPassword = in.SudoPassword
		}
		switch {
		case sec.SudoPassword == "":
			return errors.New("请填写 sudo 密码")
		case strings.ContainsAny(sec.SudoPassword, "\r\n"):
			return errors.New("sudo 密码不能含有换行")
		}
	default:
		return fmt.Errorf("不支持的 sudo 方式 %q", in.SudoMode)
	}
	srv.SudoMode = in.SudoMode
	return nil
}

// checkPrivateKey 保存前确认私钥能解析（含私钥密码）。
func checkPrivateKey(srv *model.Server, sec *model.ServerSecrets) error {
	data := []byte(sec.KeyContent)
	if len(data) == 0 {
		b, err := os.ReadFile(render.ExpandHome(srv.KeyPath))
		if err != nil {
			return fmt.Errorf("读取私钥文件失败：%v", err)
		}
		data = b
	}
	_, err := ssh.ParsePrivateKey(data)
	var pm *ssh.PassphraseMissingError
	switch {
	case err == nil:
		sec.Passphrase = ""
		return nil
	case errors.As(err, &pm):
		if sec.Passphrase == "" {
			return errors.New("私钥已加密，请填写私钥密码")
		}
		if _, err := ssh.ParsePrivateKeyWithPassphrase(data, []byte(sec.Passphrase)); err != nil {
			return errors.New("私钥密码不正确")
		}
		return nil
	}
	return fmt.Errorf("无法解析私钥（支持 OpenSSH / PEM 格式）：%v", err)
}

func (s *Server) nameTaken(name, exceptID string) (bool, error) {
	list, err := s.store.ListServers()
	if err != nil {
		return false, err
	}
	for _, srv := range list {
		if srv.ID != exceptID && strings.EqualFold(srv.Name, name) {
			return true, nil
		}
	}
	return false, nil
}

func (s *Server) saveServerInput(w http.ResponseWriter, in *serverInput, existing *model.Server) {
	srv, sec, err := s.buildServer(in, existing)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	taken, err := s.nameTaken(srv.Name, srv.ID)
	if err != nil {
		writeError(w, err)
		return
	}
	if taken {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": fmt.Sprintf("已有名为「%s」的服务器", srv.Name)})
		return
	}
	now := time.Now()
	status := http.StatusOK
	if existing == nil {
		srv.ID, srv.CreatedAt = model.NewID("srv"), now
		status = http.StatusCreated
	}
	srv.UpdatedAt = now
	if err := s.store.SaveServer(srv, sec); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, status, srv)
}

func (s *Server) handleCreateServer(w http.ResponseWriter, r *http.Request) {
	var in serverInput
	if err := readJSON(w, r, &in); err != nil {
		badRequest(w, "%v", err)
		return
	}
	s.saveServerInput(w, &in, nil)
}

func (s *Server) handleUpdateServer(w http.ResponseWriter, r *http.Request) {
	existing, err := s.store.GetServer(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	var in serverInput
	if err := readJSON(w, r, &in); err != nil {
		badRequest(w, "%v", err)
		return
	}
	s.saveServerInput(w, &in, existing)
}

func (s *Server) handleDeleteServer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	used, err := s.usage()
	if err != nil {
		writeError(w, err)
		return
	}
	if names := used[id]; len(names) > 0 {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "以下流程正在使用该服务器，不能删除：" + strings.Join(names, "、")})
		return
	}
	if err := s.store.DeleteServer(id); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleTestServer 测试连接：请求体为正在编辑的服务器（可未保存），密码等留空时使用已保存的内容。
func (s *Server) handleTestServer(w http.ResponseWriter, r *http.Request) {
	var in serverInput
	if err := readJSON(w, r, &in); err != nil {
		badRequest(w, "%v", err)
		return
	}
	var existing *model.Server
	if id := r.PathValue("id"); id != "" {
		in.ID = id
	}
	if in.ID != "" {
		srv, err := s.store.GetServer(in.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			writeError(w, err)
			return
		}
		existing = srv
		if existing != nil && in.Host == "" {
			// 只传了 ID：按已保存的配置测试
			in = serverInput{ID: existing.ID, Name: existing.Name, Host: existing.Host, Port: existing.Port, User: existing.User,
				AuthType: existing.AuthType, KeyPath: existing.KeyPath, SudoMode: existing.SudoMode}
			if existing.HasKeyContent {
				in.KeySource = "content"
			}
		}
	}
	srv, sec, err := s.buildServer(&in, existing)
	if err != nil {
		writeJSON(w, http.StatusOK, &check.ServerTest{Message: err.Error(), Results: []model.CheckResult{}})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.sshTimeout()+60*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, check.TestServer(ctx, &check.Remote{Server: srv, Secrets: *sec, KnownHosts: s.knownHosts(), Timeout: s.sshTimeout()}))
}

// handleTrustServer 信任测试连接时显示的主机公钥。
func (s *Server) handleTrustServer(w http.ResponseWriter, r *http.Request) {
	srv, err := s.store.GetServer(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	var req struct {
		HostKey string `json:"hostKey"`
	}
	if err := readJSON(w, r, &req); err != nil {
		badRequest(w, "%v", err)
		return
	}
	fp, err := sshx.ParseTrustedKey(req.HostKey)
	if err != nil {
		badRequest(w, "%v", err)
		return
	}
	srv.HostKey, srv.HostKeyFingerprint, srv.UpdatedAt = strings.TrimSpace(req.HostKey), fp, time.Now()
	if err := s.store.SaveServer(srv, nil); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, srv)
}

// remoteFor 返回流程所选服务器的连接信息（未选择时返回 nil）。
func (s *Server) remoteFor(p *model.Pipeline) (*check.Remote, error) {
	if p.Target.ServerID == "" {
		return nil, nil
	}
	srv, err := s.store.GetServer(p.Target.ServerID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sec, err := s.store.GetServerSecrets(srv.ID)
	if err != nil {
		return nil, err
	}
	return &check.Remote{Server: srv, Secrets: sec, KnownHosts: s.knownHosts(), Timeout: s.sshTimeout()}, nil
}

// serverOf 返回流程所选服务器（不含敏感信息）。
func (s *Server) serverOf(p *model.Pipeline) *model.Server {
	if p.Target.ServerID == "" {
		return nil
	}
	srv, err := s.store.GetServer(p.Target.ServerID)
	if err != nil {
		return nil
	}
	return srv
}
