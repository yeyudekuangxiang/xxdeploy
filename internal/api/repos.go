package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strings"
	"time"

	"xxdeploy/internal/actions"
	"xxdeploy/internal/model"
	"xxdeploy/internal/proc"
	"xxdeploy/internal/render"
	"xxdeploy/internal/store"
)

// repoInput 新建 / 编辑代码仓库的请求。密码为空表示不修改已保存的密码。
type repoInput struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	URL         string `json:"url"`
	Branch      string `json:"branch"`
	AuthType    string `json:"authType"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	KeyPath     string `json:"keyPath"`
	InsecureTLS bool   `json:"insecureTls"`
	Description string `json:"description"`
}

type repoView struct {
	model.Repository
	UsedBy []string `json:"usedBy"`
	Cached bool     `json:"cached"` // 本机已有缓存（拉取过代码）
}

var (
	svnURLRe     = regexp.MustCompile(`^(svn|svn\+ssh|http|https|file)://\S+$`)
	urlPassRe    = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*://[^/@\s]*:[^/@\s]*@`)
	branchNameRe = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
)

// repoUsage 返回各代码仓库被哪些流程使用。
func (s *Server) repoUsage() (map[string][]string, error) {
	list, err := s.store.ListPipelines()
	if err != nil {
		return nil, err
	}
	m := map[string][]string{}
	for _, p := range list {
		seen := map[string]bool{}
		for i := range p.Steps {
			a := actions.Get(p.Steps[i].Action)
			if a == nil {
				continue
			}
			if id := actions.RepoID(a, &p.Steps[i]); id != "" && !seen[id] {
				seen[id] = true
				m[id] = append(m[id], p.Name)
			}
		}
	}
	return m, nil
}

// reposFor 返回流程步骤引用的代码仓库（不存在的忽略，由校验报告）。
func (s *Server) reposFor(p *model.Pipeline) []model.Repository {
	var out []model.Repository
	seen := map[string]bool{}
	for i := range p.Steps {
		a := actions.Get(p.Steps[i].Action)
		if a == nil {
			continue
		}
		id := actions.RepoID(a, &p.Steps[i])
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if r, err := s.store.GetRepo(id); err == nil {
			out = append(out, *r)
		}
	}
	return out
}

func (s *Server) handleListRepos(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListRepos()
	if err != nil {
		writeError(w, err)
		return
	}
	used, err := s.repoUsage()
	if err != nil {
		writeError(w, err)
		return
	}
	root := s.Settings().WorkRoot
	out := make([]repoView, 0, len(list))
	for _, rp := range list {
		u := used[rp.ID]
		if u == nil {
			u = []string{}
		}
		_, statErr := os.Stat(actions.CacheDir(root, rp.ID))
		out = append(out, repoView{Repository: rp, UsedBy: u, Cached: statErr == nil})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGetRepo(w http.ResponseWriter, r *http.Request) {
	rp, err := s.store.GetRepo(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rp)
}

// defaultRepoName 由仓库地址生成名称，如 svn://host/myapp/trunk → myapp/trunk。
func defaultRepoName(u string) string {
	u = strings.TrimRight(strings.TrimSpace(u), "/")
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	} else if i := strings.Index(u, ":"); i >= 0 && !strings.Contains(u[:i], "/") {
		u = u[i+1:] // git@host:group/repo.git
	}
	parts := strings.Split(u, "/")
	last := strings.TrimSuffix(parts[len(parts)-1], ".git")
	if len(parts) >= 2 {
		switch strings.ToLower(last) {
		case "trunk", "branches", "tags":
			return parts[len(parts)-2] + "/" + last
		}
	}
	if last == "" {
		return path.Base(u)
	}
	return last
}

// buildRepo 合并请求与已保存的仓库，返回待保存的仓库与密码。
func (s *Server) buildRepo(in *repoInput, existing *model.Repository) (*model.Repository, *model.RepoSecrets, error) {
	rp := &model.Repository{}
	sec := &model.RepoSecrets{}
	if existing != nil {
		*rp = *existing
		cur, err := s.store.GetRepoSecrets(existing.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, nil, err
		}
		*sec = cur
	}
	in.URL = strings.TrimSpace(in.URL)
	in.Name = strings.TrimSpace(in.Name)
	in.Branch = strings.TrimSpace(in.Branch)
	in.Username = strings.TrimSpace(in.Username)
	switch in.Type {
	case model.RepoSVN, model.RepoGit:
	default:
		return nil, nil, fmt.Errorf("不支持的仓库类型 %q", in.Type)
	}
	switch {
	case in.URL == "":
		return nil, nil, errors.New("请填写仓库地址")
	case strings.HasPrefix(in.URL, "-") || strings.ContainsAny(in.URL, " \t\r\n"):
		return nil, nil, fmt.Errorf("仓库地址 %q 格式不正确", in.URL)
	case urlPassRe.MatchString(in.URL):
		return nil, nil, errors.New("请不要把密码写在仓库地址里，登录方式选择「账号密码」后填写到密码中（会加密保存）")
	case in.Type == model.RepoSVN && !svnURLRe.MatchString(in.URL):
		return nil, nil, errors.New("SVN 仓库地址应以 svn://、svn+ssh://、http://、https:// 或 file:// 开头")
	}
	if in.Type == model.RepoGit && in.Branch != "" && (!branchNameRe.MatchString(in.Branch) || strings.HasPrefix(in.Branch, "-")) {
		return nil, nil, fmt.Errorf("默认分支 %q 不合法", in.Branch)
	}
	if in.Type == model.RepoSVN {
		in.Branch = ""
	}
	if in.Name == "" {
		in.Name = defaultRepoName(in.URL)
	}
	rp.Name, rp.Type, rp.URL, rp.Branch = in.Name, in.Type, in.URL, in.Branch
	rp.Description = strings.TrimSpace(in.Description)
	rp.InsecureTLS = in.InsecureTLS
	rp.AuthType = in.AuthType
	if rp.AuthType == "" {
		rp.AuthType = model.RepoAuthNone
	}
	switch rp.AuthType {
	case model.RepoAuthNone:
		rp.Username, rp.KeyPath, sec.Password = "", "", ""
	case model.AuthPassword:
		if in.Username == "" {
			return nil, nil, errors.New("请填写用户名（Git 使用访问令牌时，GitLab 可填 oauth2，GitHub / Gitee 填账号名）")
		}
		if in.Password != "" {
			sec.Password = in.Password
		}
		if sec.Password == "" {
			return nil, nil, errors.New("请填写密码或访问令牌")
		}
		rp.Username, rp.KeyPath = in.Username, ""
	case model.AuthKey:
		if rp.Type != model.RepoGit {
			return nil, nil, errors.New("SVN 仓库不支持私钥登录（svn+ssh 请使用本机 SSH 配置，登录方式选择「无需认证 / 本机凭据」）")
		}
		kp := strings.TrimSpace(in.KeyPath)
		if kp == "" {
			return nil, nil, errors.New("请填写私钥文件路径")
		}
		if _, err := os.Stat(render.ExpandHome(kp)); err != nil {
			return nil, nil, fmt.Errorf("私钥文件 %s 不存在", kp)
		}
		rp.KeyPath, rp.Username, sec.Password = kp, "", ""
	default:
		return nil, nil, fmt.Errorf("不支持的登录方式 %q", rp.AuthType)
	}
	return rp, sec, nil
}

func (s *Server) repoNameTaken(name, exceptID string) (bool, error) {
	list, err := s.store.ListRepos()
	if err != nil {
		return false, err
	}
	for _, rp := range list {
		if rp.ID != exceptID && strings.EqualFold(rp.Name, name) {
			return true, nil
		}
	}
	return false, nil
}

func (s *Server) saveRepoInput(w http.ResponseWriter, in *repoInput, existing *model.Repository) {
	rp, sec, err := s.buildRepo(in, existing)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	taken, err := s.repoNameTaken(rp.Name, rp.ID)
	if err != nil {
		writeError(w, err)
		return
	}
	if taken {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": fmt.Sprintf("已有名为「%s」的代码仓库", rp.Name)})
		return
	}
	now := time.Now()
	status := http.StatusOK
	if existing == nil {
		rp.ID, rp.CreatedAt = model.NewID("repo"), now
		status = http.StatusCreated
	}
	rp.UpdatedAt = now
	if err := s.store.SaveRepo(rp, sec); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, status, rp)
}

func (s *Server) handleCreateRepo(w http.ResponseWriter, r *http.Request) {
	var in repoInput
	if err := readJSON(w, r, &in); err != nil {
		badRequest(w, "%v", err)
		return
	}
	s.saveRepoInput(w, &in, nil)
}

func (s *Server) handleUpdateRepo(w http.ResponseWriter, r *http.Request) {
	existing, err := s.store.GetRepo(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	var in repoInput
	if err := readJSON(w, r, &in); err != nil {
		badRequest(w, "%v", err)
		return
	}
	s.saveRepoInput(w, &in, existing)
}

func (s *Server) handleDeleteRepo(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	used, err := s.repoUsage()
	if err != nil {
		writeError(w, err)
		return
	}
	if names := used[id]; len(names) > 0 {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "以下流程正在使用该代码仓库，不能删除：" + strings.Join(names, "、")})
		return
	}
	if err := s.store.DeleteRepo(id); err != nil {
		writeError(w, err)
		return
	}
	// 本机缓存一并删除（只删除工作目录下 .repos 中以该 ID 命名的目录）
	if root := s.Settings().WorkRoot; root != "" && strings.HasPrefix(id, "repo_") {
		_ = os.RemoveAll(actions.CacheDir(root, id))
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleTestRepo 测试能否访问仓库：请求体为正在编辑的仓库（可未保存），密码留空时使用已保存的密码。
func (s *Server) handleTestRepo(w http.ResponseWriter, r *http.Request) {
	var in repoInput
	if err := readJSON(w, r, &in); err != nil {
		badRequest(w, "%v", err)
		return
	}
	if id := r.PathValue("id"); id != "" {
		in.ID = id
	}
	var existing *model.Repository
	if in.ID != "" {
		rp, err := s.store.GetRepo(in.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			writeError(w, err)
			return
		}
		existing = rp
		if existing != nil && in.URL == "" {
			in = repoInput{ID: existing.ID, Name: existing.Name, Type: existing.Type, URL: existing.URL, Branch: existing.Branch,
				AuthType: existing.AuthType, Username: existing.Username, KeyPath: existing.KeyPath, InsecureTLS: existing.InsecureTLS}
		}
	}
	rp, sec, err := s.buildRepo(&in, existing)
	if err != nil {
		writeJSON(w, http.StatusOK, &actions.RepoInfo{Message: err.Error(), Details: []string{}, Branches: []string{}, Tags: []string{}})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, actions.TestRepo(ctx, &actions.RepoTarget{Repo: rp, Secrets: *sec}))
}

// handleRepoProjects 列出仓库本机缓存中的 .NET 项目（拉取过一次代码后可用），供「dotnet 发布」选择项目文件。
func (s *Server) handleRepoProjects(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.store.GetRepo(id); err != nil {
		writeError(w, err)
		return
	}
	list, cached := actions.RepoProjects(s.Settings().WorkRoot, id)
	if list == nil {
		list = []actions.ProjectFile{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"cached": cached, "projects": list})
}

type toolInfo struct {
	Name    string `json:"name"`
	Found   bool   `json:"found"`
	Path    string `json:"path"`
	Version string `json:"version"`
	Hint    string `json:"hint"`
}

// handleTools 本机工具（svn / git / dotnet）是否安装及版本。
func (s *Server) handleTools(w http.ResponseWriter, r *http.Request) {
	probe := func(name, hint string, args ...string) toolInfo {
		t := toolInfo{Name: name, Hint: hint}
		p, err := exec.LookPath(name)
		if err != nil {
			return t
		}
		t.Found, t.Path = true, p
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, name, args...)
		proc.Hide(c)
		out, err := c.Output()
		if err == nil {
			t.Version = strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
		}
		return t
	}
	writeJSON(w, http.StatusOK, []toolInfo{
		probe("svn", "SVN 命令行客户端：Windows 安装 TortoiseSVN 时勾选 command line client tools，macOS 用 brew install subversion", "--version", "--quiet"),
		probe("git", "Git：https://git-scm.com/downloads", "--version"),
		probe("dotnet", ".NET SDK：https://dotnet.microsoft.com/download", "--version"),
	})
}
