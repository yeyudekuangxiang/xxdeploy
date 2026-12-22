package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"xxdeploy/internal/actions"
	"xxdeploy/internal/check"
	"xxdeploy/internal/model"
	"xxdeploy/internal/store"
	"xxdeploy/internal/templates"
)

type execBrief struct {
	ID         string    `json:"id"`
	Status     string    `json:"status"`
	Version    string    `json:"version"`
	CreatedAt  time.Time `json:"createdAt"`
	DoneSteps  int       `json:"doneSteps"`
	TotalSteps int       `json:"totalSteps"`
}

type pipelineSummary struct {
	ID                 string        `json:"id"`
	Name               string        `json:"name"`
	Description        string        `json:"description"`
	Enabled            bool          `json:"enabled"`
	Target             model.Target  `json:"target"`
	Server             *model.Server `json:"server"`
	StepCount          int           `json:"stepCount"`
	EnabledStepCount   int           `json:"enabledStepCount"`
	CreatedAt          time.Time     `json:"createdAt"`
	UpdatedAt          time.Time     `json:"updatedAt"`
	LastExecution      *execBrief    `json:"lastExecution"`
	OpenExecution      *execBrief    `json:"openExecution"`
	RunningExecutionID string        `json:"runningExecutionId"`
}

func (s *Server) summarize(p *model.Pipeline, latest map[string]model.Execution, servers map[string]*model.Server) pipelineSummary {
	sum := pipelineSummary{
		ID: p.ID, Name: p.Name, Description: p.Description, Enabled: p.Enabled, Target: p.Target,
		Server: servers[p.Target.ServerID], StepCount: len(p.Steps), CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}
	for _, st := range p.Steps {
		if st.Enabled {
			sum.EnabledStepCount++
		}
	}
	if x, ok := latest[p.ID]; ok {
		sum.LastExecution = &execBrief{ID: x.ID, Status: x.Status, Version: x.Version, CreatedAt: x.CreatedAt}
	}
	if open, err := s.store.OpenExecutions(p.ID); err == nil && len(open) > 0 {
		x := open[0]
		s.engine.Decorate(&x)
		sum.OpenExecution = &execBrief{ID: x.ID, Status: x.Status, Version: x.Version, CreatedAt: x.CreatedAt, DoneSteps: x.DoneSteps, TotalSteps: x.TotalSteps}
	}
	if id, ok := s.engine.RunningFor(p.ID); ok {
		sum.RunningExecutionID = id
	}
	return sum
}

func (s *Server) serverMap() (map[string]*model.Server, error) {
	list, err := s.store.ListServers()
	if err != nil {
		return nil, err
	}
	m := map[string]*model.Server{}
	for i := range list {
		m[list[i].ID] = &list[i]
	}
	return m, nil
}

func (s *Server) handleListPipelines(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListPipelines()
	if err != nil {
		writeError(w, err)
		return
	}
	latest, err := s.store.LatestExecutions()
	if err != nil {
		writeError(w, err)
		return
	}
	servers, err := s.serverMap()
	if err != nil {
		writeError(w, err)
		return
	}
	out := make([]pipelineSummary, 0, len(list))
	for i := range list {
		out = append(out, s.summarize(&list[i], latest, servers))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGetPipeline(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetPipeline(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// prepareNew 为新流程分配 ID 与时间戳。
func prepareNew(p *model.Pipeline) {
	now := time.Now()
	p.ID = model.NewID("p")
	p.CreatedAt, p.UpdatedAt = now, now
	p.Server, p.Repos = nil, nil
	if strings.TrimSpace(p.Name) == "" {
		p.Name = "未命名流程"
	}
	p.Normalize()
}

func (s *Server) checkServerRef(p *model.Pipeline) error {
	if p.Target.ServerID == "" {
		return nil
	}
	if _, err := s.store.GetServer(p.Target.ServerID); errors.Is(err, store.ErrNotFound) {
		return errors.New("选择的服务器不存在，请重新选择")
	} else if err != nil {
		return err
	}
	return nil
}

func (s *Server) handleCreatePipeline(w http.ResponseWriter, r *http.Request) {
	var p *model.Pipeline
	if tid := r.URL.Query().Get("template"); tid != "" {
		t := templates.Get(tid)
		if t == nil {
			badRequest(w, "模板 %s 不存在", tid)
			return
		}
		p = t.Pipeline
	} else {
		p = &model.Pipeline{}
		if err := readJSON(w, r, p); err != nil {
			badRequest(w, "%v", err)
			return
		}
	}
	prepareNew(p)
	if err := s.checkServerRef(p); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	if err := s.store.SavePipeline(p); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) handleUpdatePipeline(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	old, err := s.store.GetPipeline(id)
	if err != nil {
		writeError(w, err)
		return
	}
	var p model.Pipeline
	if err := readJSON(w, r, &p); err != nil {
		badRequest(w, "%v", err)
		return
	}
	p.ID, p.CreatedAt, p.UpdatedAt, p.Server, p.Repos = old.ID, old.CreatedAt, time.Now(), nil, nil
	if strings.TrimSpace(p.Name) == "" {
		badRequest(w, "流程名称不能为空")
		return
	}
	p.Normalize()
	if err := s.checkServerRef(&p); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	if err := s.store.SavePipeline(&p); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, &p)
}

func (s *Server) handleDeletePipeline(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if execID, ok := s.engine.RunningFor(id); ok {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "流程有步骤正在执行，不能删除", "executionId": execID})
		return
	}
	if err := s.store.DeletePipeline(id); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleCopyPipeline(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetPipeline(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	c := p.Clone()
	c.Name = p.Name + " - 副本"
	prepareNew(c)
	if err := s.store.SavePipeline(c); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (s *Server) handleTemplates(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, templates.List())
}

func (s *Server) handleActions(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, actions.Tools())
}

// ---------- 导入导出 ----------

const exportFormat = "xxdeploy-pipelines"

// exportServer 导出时附带的服务器信息（不含密码、私钥与主机密钥）。
type exportServer struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	AuthType string `json:"authType"`
	KeyPath  string `json:"keyPath,omitempty"`
}

// exportRepo 导出时附带的代码仓库信息（不含密码）。
type exportRepo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	URL         string `json:"url"`
	Branch      string `json:"branch,omitempty"`
	AuthType    string `json:"authType"`
	Username    string `json:"username,omitempty"`
	KeyPath     string `json:"keyPath,omitempty"`
	InsecureTLS bool   `json:"insecureTls,omitempty"`
}

type exportDoc struct {
	Format       string           `json:"format"`
	Version      int              `json:"version"`
	ExportedAt   time.Time        `json:"exportedAt"`
	Pipelines    []model.Pipeline `json:"pipelines"`
	Servers      []exportServer   `json:"servers"`
	Repositories []exportRepo     `json:"repositories"`
}

func (s *Server) writeExport(w http.ResponseWriter, name string, list []model.Pipeline) {
	servers := []exportServer{}
	repos := []exportRepo{}
	seen := map[string]bool{}
	for i, p := range list {
		if id := p.Target.ServerID; id != "" && !seen[id] {
			seen[id] = true
			if srv, err := s.store.GetServer(id); err == nil {
				servers = append(servers, exportServer{srv.ID, srv.Name, srv.Host, srv.Port, srv.User, srv.AuthType, srv.KeyPath})
			}
		}
		for _, rp := range s.reposFor(&list[i]) {
			if !seen[rp.ID] {
				seen[rp.ID] = true
				repos = append(repos, exportRepo{rp.ID, rp.Name, rp.Type, rp.URL, rp.Branch, rp.AuthType, rp.Username, rp.KeyPath, rp.InsecureTLS})
			}
		}
	}
	w.Header().Set("Content-Disposition", attachmentName(name))
	writeJSON(w, http.StatusOK, exportDoc{Format: exportFormat, Version: 3, ExportedAt: time.Now(), Pipelines: list, Servers: servers, Repositories: repos})
}

// mapImportedRepo 把导入文件中引用的代码仓库对应到本机：同 ID → 同类型同地址 → 新建（不含密码）。
func (s *Server) mapImportedRepo(id string, infos []exportRepo, created map[string]string, warnings *[]string) (string, error) {
	if _, err := s.store.GetRepo(id); err == nil {
		return id, nil
	}
	if nid, ok := created[id]; ok {
		return nid, nil
	}
	var info *exportRepo
	for i := range infos {
		if infos[i].ID == id {
			info = &infos[i]
		}
	}
	if info == nil {
		*warnings = append(*warnings, "有步骤引用的代码仓库在本机不存在，已清空，请在步骤中重新选择")
		return "", nil
	}
	list, err := s.store.ListRepos()
	if err != nil {
		return "", err
	}
	for _, rp := range list {
		if rp.Type == info.Type && strings.TrimRight(rp.URL, "/") == strings.TrimRight(info.URL, "/") {
			created[id] = rp.ID
			return rp.ID, nil
		}
	}
	now := time.Now()
	rp := &model.Repository{ID: model.NewID("repo"), Name: info.Name, Type: info.Type, URL: info.URL, Branch: info.Branch,
		AuthType: info.AuthType, Username: info.Username, KeyPath: info.KeyPath, InsecureTLS: info.InsecureTLS,
		Description: "导入流程时创建", CreatedAt: now, UpdatedAt: now}
	if rp.Type != model.RepoGit {
		rp.Type = model.RepoSVN
	}
	if rp.AuthType == "" {
		rp.AuthType = model.RepoAuthNone
	}
	if taken, _ := s.repoNameTaken(rp.Name, ""); taken {
		rp.Name += "（导入）"
	}
	if err := s.store.SaveRepo(rp, &model.RepoSecrets{}); err != nil {
		return "", err
	}
	created[id] = rp.ID
	msg := fmt.Sprintf("已创建代码仓库「%s」（%s）", rp.Name, rp.URL)
	if rp.AuthType == model.AuthPassword {
		msg += "，请到「代码仓库」页面补充密码并测试连接"
	}
	*warnings = append(*warnings, msg)
	return rp.ID, nil
}

func (s *Server) handleExportOne(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetPipeline(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	s.writeExport(w, p.Name+".xxdeploy.json", []model.Pipeline{*p})
}

func (s *Server) handleExportAll(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListPipelines()
	if err != nil {
		writeError(w, err)
		return
	}
	s.writeExport(w, "xxdeploy-流程导出-"+time.Now().Format("20060102-150405")+".json", list)
}

// parseImport 支持导出文件、流程数组、单个流程三种格式。
func parseImport(body []byte) ([]model.Pipeline, *exportDoc, error) {
	doc := &exportDoc{}
	trimmed := strings.TrimSpace(string(body))
	if strings.HasPrefix(trimmed, "[") {
		var list []model.Pipeline
		if err := json.Unmarshal(body, &list); err != nil {
			return nil, nil, err
		}
		return list, doc, nil
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(body, &probe); err != nil {
		return nil, nil, err
	}
	if _, ok := probe["pipelines"]; ok {
		if err := json.Unmarshal(body, doc); err != nil {
			return nil, nil, err
		}
		return doc.Pipelines, doc, nil
	}
	if _, ok := probe["steps"]; ok {
		var p model.Pipeline
		if err := json.Unmarshal(body, &p); err != nil {
			return nil, nil, err
		}
		return []model.Pipeline{p}, doc, nil
	}
	return nil, nil, errors.New("无法识别的文件格式：需要 xxdeploy 导出文件或流程 JSON")
}

// mapImportedServer 把导入文件中引用的服务器对应到本机：同 ID → 同地址 → 新建（不含凭据）。
func (s *Server) mapImportedServer(id string, infos []exportServer, created map[string]string, warnings *[]string) (string, error) {
	if _, err := s.store.GetServer(id); err == nil {
		return id, nil
	}
	if nid, ok := created[id]; ok {
		return nid, nil
	}
	var info *exportServer
	for i := range infos {
		if infos[i].ID == id {
			info = &infos[i]
		}
	}
	if info == nil {
		*warnings = append(*warnings, "有流程引用的服务器在本机不存在，已清空，请重新选择服务器")
		return "", nil
	}
	list, err := s.store.ListServers()
	if err != nil {
		return "", err
	}
	for _, srv := range list {
		if strings.EqualFold(srv.Host, info.Host) && srv.Port == info.Port && srv.User == info.User {
			created[id] = srv.ID
			return srv.ID, nil
		}
	}
	now := time.Now()
	srv := &model.Server{ID: model.NewID("srv"), Name: info.Name, Host: info.Host, Port: info.Port, User: info.User,
		AuthType: info.AuthType, KeyPath: info.KeyPath, Description: "导入流程时创建", CreatedAt: now, UpdatedAt: now}
	// 粘贴的私钥与密码不会导出：没有私钥文件路径时改为本机密钥登录，由用户补充。
	if srv.AuthType == "" || (srv.AuthType == model.AuthKey && srv.KeyPath == "") {
		srv.AuthType = model.AuthAgent
	}
	if taken, _ := s.nameTaken(srv.Name, ""); taken {
		srv.Name += "（导入）"
	}
	if err := s.store.SaveServer(srv, &model.ServerSecrets{}); err != nil {
		return "", err
	}
	created[id] = srv.ID
	*warnings = append(*warnings, fmt.Sprintf("已创建服务器「%s」（%s），请到「服务器」页面补充登录凭据并测试连接", srv.Name, srv.Address()))
	return srv.ID, nil
}

func (s *Server) handleImport(w http.ResponseWriter, r *http.Request) {
	var raw json.RawMessage
	if err := readJSON(w, r, &raw); err != nil {
		badRequest(w, "%v", err)
		return
	}
	list, doc, err := parseImport(raw)
	if err != nil {
		badRequest(w, "导入失败：%v", err)
		return
	}
	if len(list) == 0 {
		badRequest(w, "文件中没有流程")
		return
	}
	existing, err := s.store.ListPipelines()
	if err != nil {
		writeError(w, err)
		return
	}
	names := map[string]bool{}
	for _, p := range existing {
		names[p.Name] = true
	}
	warnings := []string{}
	createdServers := map[string]string{}
	createdRepos := map[string]string{}
	legacy := map[string]string{}
	settings := s.Settings()
	var created []model.Pipeline
	for i := range list {
		p := &list[i]
		prepareNew(p)
		for _, st := range p.Steps {
			if actions.Get(st.Action) == nil {
				badRequest(w, "流程「%s」的步骤「%s」使用了不支持的操作 %q", p.Name, st.Name, st.Action)
				return
			}
		}
		switch {
		case p.HasLegacyTarget():
			id, err := s.serverForLegacy(p.Target, settings, legacy)
			if err != nil {
				writeError(w, err)
				return
			}
			p.Target.ServerID = id
			p.Target.Host, p.Target.Port, p.Target.User, p.Target.KeyRef = "", 0, "", ""
		case p.Target.ServerID != "":
			id, err := s.mapImportedServer(p.Target.ServerID, doc.Servers, createdServers, &warnings)
			if err != nil {
				writeError(w, err)
				return
			}
			p.Target.ServerID = id
		}
		for k := range p.Steps {
			st := &p.Steps[k]
			rp := actions.Get(st.Action).RepoParam()
			if rp == nil || strings.TrimSpace(st.Params[rp.Key]) == "" {
				continue
			}
			id, err := s.mapImportedRepo(strings.TrimSpace(st.Params[rp.Key]), doc.Repositories, createdRepos, &warnings)
			if err != nil {
				writeError(w, err)
				return
			}
			st.Params[rp.Key] = id
		}
		base := p.Name
		for n := 1; names[p.Name]; n++ {
			p.Name = fmt.Sprintf("%s（导入%d）", base, n)
		}
		names[p.Name] = true
		created = append(created, *p)
	}
	for i := range created {
		if err := s.store.SavePipeline(&created[i]); err != nil {
			writeError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": len(created), "pipelines": created, "warnings": warnings})
}

// ---------- 校验 / 试运行 / 预检 ----------

// pipelineForCheck 优先使用请求体中的草稿，否则读取已保存的流程。
func (s *Server) pipelineForCheck(w http.ResponseWriter, r *http.Request) (*model.Pipeline, bool) {
	var draft model.Pipeline
	has, err := readOptionalJSON(w, r, &draft)
	if err != nil {
		badRequest(w, "%v", err)
		return nil, false
	}
	if has {
		draft.Normalize()
		draft.Server = nil
		draft.Repos = s.reposFor(&draft)
		return &draft, true
	}
	id := r.PathValue("id")
	if id == "" {
		badRequest(w, "缺少流程内容")
		return nil, false
	}
	p, err := s.store.GetPipeline(id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "流程不存在"})
		return nil, false
	}
	if err != nil {
		writeError(w, err)
		return nil, false
	}
	p.Repos = s.reposFor(p)
	return p, true
}

func (s *Server) handleValidate(w http.ResponseWriter, r *http.Request) {
	p, ok := s.pipelineForCheck(w, r)
	if !ok {
		return
	}
	issues := check.Validate(p, s.Settings(), check.Options{LookupEnv: s.lookupEnv, LookPath: true, Server: s.serverOf(p)})
	if issues == nil {
		issues = []model.Issue{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": len(check.Errors(issues)) == 0, "issues": issues})
}

func (s *Server) handleDryRun(w http.ResponseWriter, r *http.Request) {
	p, ok := s.pipelineForCheck(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": check.DryRun(p, s.Settings(), s.lookupEnv, s.serverOf(p))})
}

func (s *Server) handlePreflight(w http.ResponseWriter, r *http.Request) {
	p, ok := s.pipelineForCheck(w, r)
	if !ok {
		return
	}
	rem, err := s.remoteFor(p)
	if err != nil {
		writeError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.sshTimeout()+90*time.Second)
	defer cancel()
	results := check.Preflight(ctx, p, s.Settings(), s.lookupEnv, rem, s.store.GetRepoSecrets)
	ok = true
	for _, c := range results {
		if c.Status == "fail" {
			ok = false
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": ok, "results": results})
}
