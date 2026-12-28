package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"xxdeploy/internal/actions"
	"xxdeploy/internal/model"
	"xxdeploy/internal/secret"
	"xxdeploy/internal/store"
)

type apiFixture struct {
	t   *testing.T
	dir string
	st  *store.Store
	srv *Server
	h   http.Handler
}

func openStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	box, err := secret.Open(filepath.Join(dir, "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "t.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func newAPIWith(t *testing.T, dir string, st *store.Store) *apiFixture {
	t.Helper()
	srv, err := New(Config{Store: st, DataDir: dir, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	srv.SetAddr("127.0.0.1:5080")
	t.Cleanup(func() { srv.Close(); st.Close() })
	return &apiFixture{t: t, dir: dir, st: st, srv: srv, h: srv.Handler()}
}

func newAPI(t *testing.T) *apiFixture {
	dir := t.TempDir()
	return newAPIWith(t, dir, openStore(t, dir))
}

// fakeDesktop 记录桌面版能力的调用。
type fakeDesktop struct {
	saveTo    string // SaveFile 返回的路径，空表示用户取消
	saveNames []string
	urls      []string
	paths     []string
}

func (d *fakeDesktop) SaveFile(name string) (string, error) {
	d.saveNames = append(d.saveNames, name)
	return d.saveTo, nil
}
func (d *fakeDesktop) OpenURL(u string) error  { d.urls = append(d.urls, u); return nil }
func (d *fakeDesktop) OpenPath(p string) error { d.paths = append(d.paths, p); return nil }

func newDesktopAPI(t *testing.T, d *fakeDesktop) *apiFixture {
	t.Helper()
	dir := t.TempDir()
	st := openStore(t, dir)
	srv, err := New(Config{Store: st, DataDir: dir, Version: "test", Desktop: d})
	if err != nil {
		t.Fatal(err)
	}
	srv.SetAddr("127.0.0.1:5080")
	t.Cleanup(func() { srv.Close(); st.Close() })
	return &apiFixture{t: t, dir: dir, st: st, srv: srv, h: srv.Handler()}
}

func (f *apiFixture) do(method, path string, body any, mod func(*http.Request)) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != nil {
		switch b := body.(type) {
		case string:
			rd = strings.NewReader(b)
		default:
			data, _ := json.Marshal(b)
			rd = bytes.NewReader(data)
		}
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:5080"+path, rd)
	req.Header.Set("Authorization", "Bearer "+f.srv.Token())
	if mod != nil {
		mod(req)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return v
}

func TestSecurityGuards(t *testing.T) {
	f := newAPI(t)
	if rec := f.do("GET", "/api/pipelines", nil, func(r *http.Request) { r.Header.Del("Authorization") }); rec.Code != 401 {
		t.Fatalf("no token: %d", rec.Code)
	}
	if rec := f.do("GET", "/api/pipelines", nil, func(r *http.Request) { r.Host = "evil.example.com:5080" }); rec.Code != 403 {
		t.Fatalf("dns rebinding host: %d", rec.Code)
	}
	if rec := f.do("POST", "/api/pipelines", "{}", func(r *http.Request) { r.Header.Set("Origin", "https://evil.example.com") }); rec.Code != 403 {
		t.Fatalf("cross origin: %d", rec.Code)
	}
	if rec := f.do("POST", "/api/pipelines", "{}", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }); rec.Code != 403 {
		t.Fatalf("sec-fetch-site: %d", rec.Code)
	}
	rec := f.do("GET", "/api/auth/enter?token="+f.srv.Token(), nil, func(r *http.Request) { r.Header.Del("Authorization") })
	if rec.Code != 302 || !strings.Contains(rec.Header().Get("Set-Cookie"), "SameSite=Strict") || !strings.Contains(rec.Header().Get("Set-Cookie"), "HttpOnly") {
		t.Fatalf("enter: %d %s", rec.Code, rec.Header().Get("Set-Cookie"))
	}
	cookie := rec.Result().Cookies()[0]
	if rec := f.do("GET", "/api/pipelines", nil, func(r *http.Request) { r.Header.Del("Authorization"); r.AddCookie(cookie) }); rec.Code != 200 {
		t.Fatalf("cookie auth: %d", rec.Code)
	}
	if rec := f.do("PUT", "/api/settings", model.Settings{ListenAddr: "0.0.0.0:5080"}, nil); rec.Code != 422 {
		t.Fatalf("listen 0.0.0.0: %d %s", rec.Code, rec.Body.String())
	}
}

func TestServerSudoPassword(t *testing.T) {
	f := newAPI(t)
	base := map[string]any{"name": "app02", "host": "10.0.0.20", "port": 2222, "user": "ops", "authType": "password", "password": "Login-Pa55"}
	with := func(kv ...any) map[string]any {
		m := map[string]any{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}
	// 使用登录密码
	rec := f.do("POST", "/api/servers", with("sudoMode", "login"), nil)
	srv := decode[model.Server](t, rec)
	if rec.Code != 201 || srv.SudoMode != model.SudoLogin || srv.HasSudoPassword {
		t.Fatalf("login mode: %d %s", rec.Code, rec.Body.String())
	}
	if sec, _ := f.st.GetServerSecrets(srv.ID); srv.SudoPassword(sec) != "Login-Pa55" {
		t.Fatal("sudo password should be the login password")
	}
	// 「使用登录密码」不能用于私钥 / 本机密钥登录
	if rec := f.do("PUT", "/api/servers/"+srv.ID, with("authType", "agent", "sudoMode", "login"), nil); rec.Code != 422 || !strings.Contains(rec.Body.String(), "只能用于账号密码登录") {
		t.Fatalf("login mode with agent: %d %s", rec.Code, rec.Body.String())
	}
	// 单独的 sudo 密码：必填，不返回，加密保存；留空表示不修改
	if rec := f.do("PUT", "/api/servers/"+srv.ID, with("sudoMode", "custom"), nil); rec.Code != 422 || !strings.Contains(rec.Body.String(), "请填写 sudo 密码") {
		t.Fatalf("custom without password: %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.do("PUT", "/api/servers/"+srv.ID, with("sudoMode", "custom", "sudoPassword", "a\nb"), nil); rec.Code != 422 {
		t.Fatalf("newline in sudo password: %d", rec.Code)
	}
	rec = f.do("PUT", "/api/servers/"+srv.ID, with("authType", "agent", "sudoMode", "custom", "sudoPassword", "Sudo-Pa55 w0rd"), nil)
	if upd := decode[model.Server](t, rec); rec.Code != 200 || upd.SudoMode != model.SudoCustom || !upd.HasSudoPassword || strings.Contains(rec.Body.String(), "Sudo-Pa55") {
		t.Fatalf("custom: %d %s", rec.Code, rec.Body.String())
	}
	rec = f.do("PUT", "/api/servers/"+srv.ID, with("authType", "agent", "sudoMode", "custom"), nil)
	if upd := decode[model.Server](t, rec); rec.Code != 200 || !upd.HasSudoPassword {
		t.Fatalf("keep sudo password: %d %s", rec.Code, rec.Body.String())
	}
	if sec, _ := f.st.GetServerSecrets(srv.ID); sec.SudoPassword != "Sudo-Pa55 w0rd" || sec.Password != "" {
		t.Fatalf("secrets %+v", sec)
	}
	raw, _ := os.ReadFile(filepath.Join(f.dir, "t.db"))
	wal, _ := os.ReadFile(filepath.Join(f.dir, "t.db-wal"))
	if bytes.Contains(raw, []byte("Sudo-Pa55")) || bytes.Contains(wal, []byte("Sudo-Pa55")) {
		t.Fatal("sudo password stored in plain text")
	}
	if got := decode[model.Server](t, f.do("GET", "/api/servers/"+srv.ID, nil, nil)); !got.HasSudoPassword || got.SudoMode != model.SudoCustom {
		t.Fatalf("get %+v", got)
	}
	// 改回免密：清除 sudo 密码
	rec = f.do("PUT", "/api/servers/"+srv.ID, with("authType", "agent", "sudoMode", ""), nil)
	if upd := decode[model.Server](t, rec); rec.Code != 200 || upd.HasSudoPassword || upd.SudoMode != "" {
		t.Fatalf("back to passwordless: %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.do("PUT", "/api/servers/"+srv.ID, with("sudoMode", "always"), nil); rec.Code != 422 {
		t.Fatalf("unknown sudo mode: %d", rec.Code)
	}
}

func TestServersCRUD(t *testing.T) {
	f := newAPI(t)
	rec := f.do("POST", "/api/servers", map[string]any{"name": "app01", "host": "10.0.0.10", "port": 22, "user": "deploy", "authType": "password"}, nil)
	if rec.Code != 422 || !strings.Contains(rec.Body.String(), "请填写登录密码") {
		t.Fatalf("missing password: %d %s", rec.Code, rec.Body.String())
	}
	rec = f.do("POST", "/api/servers", map[string]any{"name": "app01", "host": "10.0.0.10", "port": 22, "user": "deploy", "authType": "password", "password": "Pa55-w0rd"}, nil)
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "Pa55") {
		t.Fatal("password returned by API")
	}
	srv := decode[model.Server](t, rec)
	if !srv.HasPassword || srv.ID == "" {
		t.Fatalf("server %+v", srv)
	}
	if sec, _ := f.st.GetServerSecrets(srv.ID); sec.Password != "Pa55-w0rd" {
		t.Fatal("password not stored")
	}
	raw, _ := os.ReadFile(filepath.Join(f.dir, "t.db"))
	wal, _ := os.ReadFile(filepath.Join(f.dir, "t.db-wal"))
	if bytes.Contains(raw, []byte("Pa55-w0rd")) || bytes.Contains(wal, []byte("Pa55-w0rd")) {
		t.Fatal("password stored in plain text")
	}
	if rec := f.do("POST", "/api/servers", map[string]any{"name": "APP01", "host": "10.0.0.11", "user": "deploy", "authType": "agent"}, nil); rec.Code != 422 {
		t.Fatalf("duplicate name: %d", rec.Code)
	}
	// 信任主机公钥，再修改端口：信任被清除；不填密码表示保留原密码
	hostKey := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"
	if rec := f.do("POST", "/api/servers/"+srv.ID+"/trust", map[string]string{"hostKey": hostKey}, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "SHA256:") {
		t.Fatalf("trust: %d %s", rec.Code, rec.Body.String())
	}
	rec = f.do("PUT", "/api/servers/"+srv.ID, map[string]any{"name": "app01", "host": "10.0.0.10", "port": 2222, "user": "deploy", "authType": "password"}, nil)
	upd := decode[model.Server](t, rec)
	if rec.Code != 200 || upd.HostKey != "" || !upd.HasPassword {
		t.Fatalf("update: %d %+v", rec.Code, upd)
	}
	// 改为本机密钥登录：密码被清除
	rec = f.do("PUT", "/api/servers/"+srv.ID, map[string]any{"name": "app01", "host": "10.0.0.10", "port": 2222, "user": "deploy", "authType": "agent"}, nil)
	if upd := decode[model.Server](t, rec); upd.HasPassword {
		t.Fatal("password should be cleared")
	}
	// 私钥路径不存在
	if rec := f.do("PUT", "/api/servers/"+srv.ID, map[string]any{"name": "app01", "host": "10.0.0.10", "user": "deploy", "authType": "key", "keyPath": "/nope/id"}, nil); rec.Code != 422 {
		t.Fatalf("bad key path: %d", rec.Code)
	}
	// 连接测试：端口不通时返回原因而不是报错
	rec = f.do("POST", "/api/servers/test", map[string]any{"host": "127.0.0.1", "port": 1, "user": "deploy", "authType": "password", "password": "x"}, nil)
	if res := decode[map[string]any](t, rec); rec.Code != 200 || res["ok"] != false || !strings.Contains(res["message"].(string), "被拒绝") {
		t.Fatalf("test: %d %s", rec.Code, rec.Body.String())
	}
	// 被流程使用时不能删除
	p := model.Pipeline{Name: "uses", Target: model.Target{ServerID: srv.ID}}
	if rec := f.do("POST", "/api/pipelines", p, nil); rec.Code != 201 {
		t.Fatalf("create pipeline: %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.do("DELETE", "/api/servers/"+srv.ID, nil, nil); rec.Code != 409 || !strings.Contains(rec.Body.String(), "uses") {
		t.Fatalf("delete used: %d %s", rec.Code, rec.Body.String())
	}
	list := decode[[]serverView](t, f.do("GET", "/api/servers", nil, nil))
	if len(list) != 1 || len(list[0].UsedBy) != 1 {
		t.Fatalf("list %+v", list)
	}
}

func TestReposCRUD(t *testing.T) {
	f := newAPI(t)
	for _, c := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"type": "svn", "url": "svn://h/r", "authType": "password", "username": "u"}, "请填写密码"},
		{map[string]any{"type": "svn", "url": "https://u:p@h/r", "authType": "none"}, "不要把密码写在仓库地址里"},
		{map[string]any{"type": "svn", "url": "h/r", "authType": "none"}, "SVN 仓库地址应以"},
		{map[string]any{"type": "git", "url": "--upload-pack=x", "authType": "none"}, "格式不正确"},
		{map[string]any{"type": "git", "url": "git@h:g/r.git", "authType": "key", "keyPath": "/nope/id"}, "不存在"},
		{map[string]any{"type": "svn", "url": "svn://h/r", "authType": "key", "keyPath": "/etc/hosts"}, "不支持私钥"},
	} {
		if rec := f.do("POST", "/api/repositories", c.body, nil); rec.Code != 422 || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%v: %d %s", c.body, rec.Code, rec.Body.String())
		}
	}
	rec := f.do("POST", "/api/repositories", map[string]any{"name": "web", "type": "git", "url": "https://git.example.com/team/web.git",
		"branch": "main", "authType": "password", "username": "oauth2", "password": "glpat-SECRET"}, nil)
	if rec.Code != 201 || strings.Contains(rec.Body.String(), "glpat") {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	repo := decode[model.Repository](t, rec)
	if !repo.HasPassword || !strings.HasPrefix(repo.ID, "repo_") {
		t.Fatalf("repo %+v", repo)
	}
	if sec, _ := f.st.GetRepoSecrets(repo.ID); sec.Password != "glpat-SECRET" {
		t.Fatal("password not stored")
	}
	if rec := f.do("POST", "/api/repositories", map[string]any{"name": "WEB", "type": "svn", "url": "svn://h/x", "authType": "none"}, nil); rec.Code != 422 {
		t.Fatalf("duplicate name: %d", rec.Code)
	}
	// 不填密码表示保留；改为无需认证时清除
	rec = f.do("PUT", "/api/repositories/"+repo.ID, map[string]any{"name": "web", "type": "git", "url": repo.URL, "authType": "password", "username": "oauth2"}, nil)
	if upd := decode[model.Repository](t, rec); rec.Code != 200 || !upd.HasPassword {
		t.Fatalf("update keep password: %d %+v", rec.Code, upd)
	}
	rec = f.do("PUT", "/api/repositories/"+repo.ID, map[string]any{"name": "web", "type": "git", "url": repo.URL, "authType": "none"}, nil)
	if upd := decode[model.Repository](t, rec); upd.HasPassword || upd.Username != "" {
		t.Fatalf("update none: %+v", upd)
	}
	// 测试连接：本机 Git 仓库
	if _, err := exec.LookPath("git"); err == nil {
		dir := t.TempDir()
		for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"-c", "user.name=t", "-c", "user.email=t@e", "commit", "-q", "--allow-empty", "-m", "init"}} {
			if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
		}
		res := decode[actions.RepoInfo](t, f.do("POST", "/api/repositories/test", map[string]any{"type": "git", "url": dir, "authType": "none"}, nil))
		if !res.OK || res.DefaultBranch != "main" {
			t.Fatalf("test git: %+v", res)
		}
	}
	// 被流程使用时不能删除；删除时清除本机缓存
	step := actions.NewStep("git.checkout")
	step.Params["repo"] = repo.ID
	if rec := f.do("POST", "/api/pipelines", model.Pipeline{Name: "uses-repo", Steps: []model.Step{step}}, nil); rec.Code != 201 {
		t.Fatalf("create pipeline: %d", rec.Code)
	}
	list := decode[[]repoView](t, f.do("GET", "/api/repositories", nil, nil))
	if len(list) != 1 || len(list[0].UsedBy) != 1 || list[0].Cached {
		t.Fatalf("list %+v", list)
	}
	if rec := f.do("DELETE", "/api/repositories/"+repo.ID, nil, nil); rec.Code != 409 || !strings.Contains(rec.Body.String(), "uses-repo") {
		t.Fatalf("delete used: %d %s", rec.Code, rec.Body.String())
	}
	other := decode[model.Repository](t, f.do("POST", "/api/repositories", map[string]any{"type": "svn", "url": "svn://h/other/trunk", "authType": "none"}, nil))
	cache := filepath.Join(f.dir, "work", ".repos", other.ID)
	os.MkdirAll(cache, 0o755)
	if rec := f.do("DELETE", "/api/repositories/"+other.ID, nil, nil); rec.Code != 200 {
		t.Fatalf("delete: %d", rec.Code)
	}
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatal("cache not removed")
	}
	// 工具检测
	tools := decode[[]toolInfo](t, f.do("GET", "/api/tools", nil, nil))
	if len(tools) != 3 || tools[0].Name != "svn" {
		t.Fatalf("tools %+v", tools)
	}
}

func TestPipelineLifecycle(t *testing.T) {
	f := newAPI(t)
	srv := decode[model.Server](t, f.do("POST", "/api/servers", map[string]any{"name": "app01", "host": "10.0.0.10", "user": "deploy", "authType": "agent"}, nil))
	rec := f.do("POST", "/api/pipelines?template=linux-dotnet", nil, nil)
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	p := decode[model.Pipeline](t, rec)
	if len(p.Steps) < 10 || p.Steps[0].Action != "svn.checkout" || p.Steps[0].Output != "WorkProject" {
		t.Fatalf("steps %+v", p.Steps)
	}
	repo := decode[model.Repository](t, f.do("POST", "/api/repositories", map[string]any{"type": "svn", "url": "svn://svn.example.com/myapp/trunk",
		"authType": "password", "username": "deployer", "password": "Svn-Pa55"}, nil))
	if repo.Name != "myapp/trunk" {
		t.Fatalf("repo %+v", repo)
	}
	p.Steps[0].Params["repo"] = repo.ID
	p.Target.ServerID = srv.ID
	p.Description = "edited"
	if rec := f.do("PUT", "/api/pipelines/"+p.ID, p, nil); rec.Code != 200 {
		t.Fatalf("update: %d %s", rec.Code, rec.Body.String())
	}
	bad := p
	bad.Target.ServerID = "srv_missing"
	if rec := f.do("PUT", "/api/pipelines/"+p.ID, bad, nil); rec.Code != 422 {
		t.Fatalf("bad server ref: %d", rec.Code)
	}
	list := decode[[]pipelineSummary](t, f.do("GET", "/api/pipelines", nil, nil))
	if len(list) != 1 || list[0].Server == nil || list[0].Server.Name != "app01" || list[0].Description != "edited" {
		t.Fatalf("list %+v", list)
	}
	acts := decode[[]map[string]any](t, f.do("GET", "/api/actions", nil, nil))
	if len(acts) < 6 {
		t.Fatalf("actions %d", len(acts))
	}
	v := decode[map[string]any](t, f.do("POST", "/api/pipelines/"+p.ID+"/validate", nil, nil))
	if _, ok := v["issues"]; !ok {
		t.Fatalf("validate %v", v)
	}
	dr := decode[map[string][]map[string]any](t, f.do("POST", "/api/pipelines/"+p.ID+"/dry-run", nil, nil))
	if len(dr["items"]) != len(p.Steps) || len(dr["items"][0]["commands"].([]any)) == 0 {
		t.Fatalf("dry-run %v", dr["items"][0])
	}
	// 导出（附带服务器信息、不含凭据）再导入
	exp := f.do("GET", "/api/pipelines/"+p.ID+"/export", nil, nil)
	if !strings.Contains(exp.Header().Get("Content-Disposition"), "attachment") || !strings.Contains(exp.Body.String(), `"servers"`) ||
		!strings.Contains(exp.Body.String(), "svn://svn.example.com/myapp/trunk") || strings.Contains(exp.Body.String(), "Svn-Pa55") {
		t.Fatal("export")
	}
	imp := f.do("POST", "/api/pipelines/import", exp.Body.String(), nil)
	res := decode[struct {
		Count     int              `json:"count"`
		Pipelines []model.Pipeline `json:"pipelines"`
		Warnings  []string         `json:"warnings"`
	}](t, imp)
	if imp.Code != 200 || res.Count != 1 || res.Pipelines[0].Target.ServerID != srv.ID || !strings.Contains(res.Pipelines[0].Name, "导入") {
		t.Fatalf("import %d %+v", imp.Code, res)
	}
	// 导入到没有该服务器的环境：按导出的信息新建服务器并提示补充凭据
	g := newAPI(t)
	imp = g.do("POST", "/api/pipelines/import", exp.Body.String(), nil)
	res = decode[struct {
		Count     int              `json:"count"`
		Pipelines []model.Pipeline `json:"pipelines"`
		Warnings  []string         `json:"warnings"`
	}](t, imp)
	if res.Count != 1 || res.Pipelines[0].Target.ServerID == "" || len(res.Warnings) != 2 || !strings.Contains(res.Warnings[1], "补充密码") {
		t.Fatalf("import elsewhere %+v", res)
	}
	if rid := res.Pipelines[0].Steps[0].Params["repo"]; rid == "" || rid == repo.ID {
		t.Fatalf("imported repository not mapped: %q", rid)
	}
	if r2, err := g.st.GetRepo(res.Pipelines[0].Steps[0].Params["repo"]); err != nil || r2.URL != repo.URL || r2.HasPassword {
		t.Fatalf("imported repository %+v %v", r2, err)
	}
	// 复制、删除
	cp := decode[model.Pipeline](t, f.do("POST", "/api/pipelines/"+p.ID+"/copy", nil, nil))
	if cp.ID == p.ID || !strings.HasSuffix(cp.Name, "副本") {
		t.Fatalf("copy %+v", cp.Name)
	}
	if rec := f.do("DELETE", "/api/pipelines/"+cp.ID, nil, nil); rec.Code != 200 {
		t.Fatalf("delete %d", rec.Code)
	}
	// 创建执行：快照中带服务器信息；只能按顺序执行
	rec = f.do("POST", "/api/executions", map[string]string{"pipelineId": p.ID, "version": "r100"}, nil)
	if rec.Code != 201 {
		t.Fatalf("create exec %d %s", rec.Code, rec.Body.String())
	}
	x := decode[model.Execution](t, rec)
	if x.WorkDir != filepath.ToSlash(filepath.Join(f.dir, "work", x.ID)) {
		t.Fatalf("work dir %q", x.WorkDir)
	}
	drec := f.do("GET", "/api/executions/"+x.ID, nil, nil)
	detail := decode[struct {
		Execution model.Execution `json:"execution"`
		Pipeline  model.Pipeline  `json:"pipeline"`
	}](t, drec)
	if detail.Pipeline.Server == nil || detail.Pipeline.Server.Host != "10.0.0.10" || detail.Execution.NextStepID != "checkout" ||
		len(detail.Pipeline.Repos) != 1 || detail.Pipeline.Repos[0].ID != repo.ID || strings.Contains(drec.Body.String(), "Svn-Pa55") {
		t.Fatalf("detail %+v", detail.Execution)
	}
	rec = f.do("POST", "/api/executions/"+x.ID+"/run-step/stop", nil, nil)
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "只能按顺序执行") || !strings.Contains(rec.Body.String(), `"nextStepId":"checkout"`) {
		t.Fatalf("run-step out of order: %d %s", rec.Code, rec.Body.String())
	}
	hist := decode[struct {
		Items []model.Execution `json:"items"`
		Total int               `json:"total"`
	}](t, f.do("GET", "/api/executions?open=1&pipelineId="+p.ID, nil, nil))
	if hist.Total != 1 || hist.Items[0].ID != x.ID || hist.Items[0].Version != "r100" {
		t.Fatalf("history %+v", hist)
	}
	// 自动执行：没有在运行时取消自动执行 / 跳过倒计时返回 409
	for _, path := range []string{"/auto-stop", "/auto-skip"} {
		if rec := f.do("POST", "/api/executions/"+x.ID+path, nil, nil); rec.Code != 409 {
			t.Fatalf("%s idle: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	if rec := f.do("POST", "/api/executions/"+x.ID+"/close", nil, nil); rec.Code != 200 {
		t.Fatalf("close %d %s", rec.Code, rec.Body.String())
	}
	for _, path := range []string{"/run-next", "/run-auto"} {
		if rec := f.do("POST", "/api/executions/"+x.ID+path, nil, nil); rec.Code != 409 {
			t.Fatalf("%s after close %d", path, rec.Code)
		}
	}
}

func TestLegacyMigration(t *testing.T) {
	dir := t.TempDir()
	st := openStore(t, dir)
	now := time.Now()
	old := &model.Pipeline{
		ID: "p_old", Name: "旧流程", Enabled: true, CreatedAt: now, UpdatedAt: now,
		Target: model.Target{Host: "10.1.1.1", Port: 2222, User: "deploy", KeyRef: "k1", AppDir: "/var/www/a", ServiceName: "a.service", Keep: "appsettings.json"},
		// 已有名为 appdir 的变量（不区分大小写）：迁移出的应用目录变量改名为 AppDir2
		Variables: []model.Variable{{Name: "appdir", Value: "x", Source: model.SourcePlain}},
		Steps: []model.Step{
			{ID: "s1", Name: "远程", Type: "ssh", Enabled: true, Command: "cd {{ Target.AppDir|raw }} && uptime", RemoteTimeout: true},
			{ID: "s2", Name: "上传", Type: "scp", Enabled: true, LocalPath: "/tmp/a", RemotePath: "{{Target.AppDir}}/b"},
			{ID: "s3", Name: "解压", Action: "remote.extract", Enabled: true, Params: map[string]string{"package": "/tmp/p.tgz", "stage": "/tmp/s"}},
			{ID: "s4", Name: "覆盖", Action: "remote.deploy", Enabled: true, Params: map[string]string{"stage": "/tmp/s", "appDir": "{{Target.AppDir}}"}},
		},
	}
	if err := st.SavePipeline(old); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "id_old")
	os.WriteFile(keyFile, []byte("x"), 0o600)
	st.SaveSettings(model.Settings{Credentials: []model.Credential{
		{Name: "k1", Type: model.CredSSHKey, KeyPath: keyFile},
		{Name: "svn", Type: model.CredSecret, EnvVar: "SVN_PASS"},
	}})
	f := newAPIWith(t, dir, st)
	p, err := st.GetPipeline("p_old")
	if err != nil {
		t.Fatal(err)
	}
	if p.Target.ServerID == "" || p.Target.Host != "" || p.Steps[0].Action != model.ActionCustomRemote || p.Steps[1].Action != model.ActionUpload {
		t.Fatalf("pipeline not migrated: %+v", p)
	}
	// 1.0.3 及以前流程级的应用目录、服务名、保留文件：变为流程变量和步骤参数，引用随之改名
	vars := map[string]string{}
	for _, v := range p.Variables {
		vars[v.Name] = v.Value
	}
	if p.Target.AppDir != "" || p.Target.ServiceName != "" || p.Target.Keep != "" || vars["AppDir2"] != "/var/www/a" || vars["ServiceName"] != "a.service" || vars["appdir"] != "x" {
		t.Fatalf("target not migrated: %+v %v", p.Target, vars)
	}
	if got := []string{p.Steps[0].Params["command"], p.Steps[1].Params["remote"], p.Steps[2].Params["keep"], p.Steps[3].Params["appDir"], p.Steps[3].Params["service"]}; !reflect.DeepEqual(got,
		[]string{"cd {{AppDir2|raw}} && uptime", "{{AppDir2}}/b", "appsettings.json", "{{AppDir2}}", "{{ServiceName}}"}) {
		t.Fatalf("references not migrated: %q", got)
	}
	again := p.Clone()
	again.Normalize()
	if a, b := jsonOf(t, again), jsonOf(t, p); a != b {
		t.Fatalf("migration should be idempotent:\n%s\n%s", a, b)
	}
	// 迁移后的流程在接口中不再带有旧字段
	if rec := f.do("GET", "/api/pipelines/p_old", nil, nil); !strings.Contains(rec.Body.String(), `"target":{"serverId":"`+p.Target.ServerID+`"}`) || strings.Contains(rec.Body.String(), "Target.AppDir") {
		t.Fatalf("api still returns legacy target: %s", rec.Body.String())
	}
	srv, err := st.GetServer(p.Target.ServerID)
	if err != nil || srv.Host != "10.1.1.1" || srv.Port != 2222 || srv.AuthType != model.AuthKey || srv.KeyPath != keyFile {
		t.Fatalf("server %+v %v", srv, err)
	}
	if creds := f.srv.Settings().Credentials; len(creds) != 1 || creds[0].Name != "svn" {
		t.Fatalf("credentials %+v", creds)
	}
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestStaticFallbackWithoutBuild(t *testing.T) {
	f := newAPI(t)
	rec := f.do("GET", "/pipelines/abc", nil, nil)
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "前端尚未构建") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if rec := f.do("GET", "/api/nope", nil, nil); rec.Code != 404 {
		t.Fatalf("api 404: %d", rec.Code)
	}
}

// TestDesktopEndpoints 桌面版：另存为（进程内取得原接口的内容，写入保存对话框选择的位置）、打开浏览器 / 目录；浏览器版没有这些接口。
func TestDesktopEndpoints(t *testing.T) {
	web := newAPI(t)
	if rec := web.do("POST", "/api/desktop/save", map[string]string{"url": "/api/pipelines/export"}, nil); rec.Code != 404 {
		t.Fatalf("browser edition save: %d", rec.Code)
	}
	if v := decode[map[string]any](t, web.do("GET", "/api/auth/check", nil, nil)); v["desktop"] != false {
		t.Fatalf("browser auth check %v", v)
	}

	d := &fakeDesktop{}
	f := newDesktopAPI(t, d)
	if v := decode[map[string]any](t, f.do("GET", "/api/auth/check", nil, nil)); v["desktop"] != true {
		t.Fatalf("desktop auth check %v", v)
	}
	// 桌面版监听随机端口：设置中的监听地址不同也不提示重启
	info := decode[struct {
		Info map[string]any `json:"info"`
	}](t, f.do("GET", "/api/settings", nil, nil)).Info
	if info["desktop"] != true || info["restartRequired"] != false {
		t.Fatalf("settings info %v", info)
	}

	p := decode[model.Pipeline](t, f.do("POST", "/api/pipelines?template=linux-dotnet", nil, nil))
	dest := filepath.Join(t.TempDir(), "导出.json")
	d.saveTo = dest
	rec := f.do("POST", "/api/desktop/save", map[string]string{"url": "/api/pipelines/" + p.ID + "/export"}, nil)
	res := decode[map[string]any](t, rec)
	if rec.Code != 200 || res["ok"] != true || res["path"] != dest {
		t.Fatalf("save %d %v", rec.Code, res)
	}
	b, err := os.ReadFile(dest)
	if err != nil || !strings.Contains(string(b), `"pipelines"`) || !strings.Contains(string(b), p.ID) {
		t.Fatalf("saved file %q %v", b, err)
	}
	if len(d.saveNames) != 1 || !strings.HasSuffix(d.saveNames[0], ".json") || !strings.Contains(d.saveNames[0], p.Name) {
		t.Fatalf("default file name %v", d.saveNames)
	}
	// 取消保存
	d.saveTo = ""
	if res := decode[map[string]any](t, f.do("POST", "/api/desktop/save", map[string]string{"url": "/api/pipelines/export"}, nil)); res["cancelled"] != true {
		t.Fatalf("cancel %v", res)
	}
	// 原接口的错误原样返回，不弹保存对话框
	n := len(d.saveNames)
	if rec := f.do("POST", "/api/desktop/save", map[string]string{"url": "/api/pipelines/p_missing/export"}, nil); rec.Code != 404 || len(d.saveNames) != n {
		t.Fatalf("missing pipeline: %d %s", rec.Code, rec.Body.String())
	}
	// 只允许保存日志与导出，不能借此请求其他接口或外部地址
	for _, u := range []string{"http://example.com/api/pipelines/export", "//example.com/api/pipelines/export", "/api/settings",
		"/api/desktop/save", "/api/executions/x/stream", "/api/pipelines/../settings", "pipelines/export"} {
		if rec := f.do("POST", "/api/desktop/save", map[string]string{"url": u}, nil); rec.Code != 400 {
			t.Fatalf("save %q: %d %s", u, rec.Code, rec.Body.String())
		}
	}
	// 未登录不能调用
	if rec := f.do("POST", "/api/desktop/open-browser", nil, func(r *http.Request) { r.Header.Del("Authorization") }); rec.Code != 401 {
		t.Fatalf("unauthenticated open-browser: %d", rec.Code)
	}

	if rec := f.do("POST", "/api/desktop/open-browser", nil, nil); rec.Code != 200 || len(d.urls) != 1 ||
		!strings.HasPrefix(d.urls[0], "http://127.0.0.1:5080/api/auth/enter?token=") {
		t.Fatalf("open-browser %d %v", rec.Code, d.urls)
	}
	if rec := f.do("POST", "/api/desktop/open-folder", map[string]string{"dir": "data"}, nil); rec.Code != 200 || len(d.paths) != 1 || d.paths[0] != f.dir {
		t.Fatalf("open-folder %d %v", rec.Code, d.paths)
	}
	if rec := f.do("POST", "/api/desktop/open-folder", map[string]string{"dir": "/etc"}, nil); rec.Code != 400 {
		t.Fatalf("open-folder arbitrary: %d", rec.Code)
	}
}
