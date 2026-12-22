package api

import (
	"fmt"
	"log"
	"strings"
	"time"

	"xxdeploy/internal/model"
)

// serverForLegacy 为 v0.1 在流程中直接填写的主机找到（或创建）对应的服务器。
func (s *Server) serverForLegacy(t model.Target, settings model.Settings, created map[string]string) (string, error) {
	port := t.Port
	if port == 0 {
		port = 22
	}
	key := fmt.Sprintf("%s@%s:%d", t.User, strings.TrimSpace(t.Host), port)
	if id, ok := created[key]; ok {
		return id, nil
	}
	list, err := s.store.ListServers()
	if err != nil {
		return "", err
	}
	for _, srv := range list {
		if strings.EqualFold(srv.Host, strings.TrimSpace(t.Host)) && srv.Port == port && srv.User == t.User {
			created[key] = srv.ID
			return srv.ID, nil
		}
	}
	now := time.Now()
	srv := &model.Server{
		ID: model.NewID("srv"), Name: strings.TrimSpace(t.Host), Host: strings.TrimSpace(t.Host), Port: port, User: t.User,
		AuthType: model.AuthAgent, Description: "由旧版流程配置自动迁移", CreatedAt: now, UpdatedAt: now,
	}
	if port != 22 {
		srv.Name = fmt.Sprintf("%s:%d", srv.Host, port)
	}
	for _, other := range list {
		if strings.EqualFold(other.Name, srv.Name) {
			srv.Name += "（迁移）"
			break
		}
	}
	if c := settings.FindCredential(t.KeyRef); c != nil && c.Type == model.CredSSHKey && c.KeyPath != "" {
		srv.AuthType, srv.KeyPath = model.AuthKey, c.KeyPath
	}
	if err := s.store.SaveServer(srv, &model.ServerSecrets{}); err != nil {
		return "", err
	}
	created[key] = srv.ID
	return srv.ID, nil
}

// migrateLegacy 启动时把 v0.1 的数据迁移到新结构：流程中的主机 → 服务器管理，步骤 → 预置操作。
func (s *Server) migrateLegacy() error {
	pipes, err := s.store.ListPipelines()
	if err != nil {
		return err
	}
	settings := s.Settings()
	created := map[string]string{}
	n := 0
	for i := range pipes {
		p := &pipes[i]
		if !p.HasLegacyTarget() {
			continue
		}
		id, err := s.serverForLegacy(p.Target, settings, created)
		if err != nil {
			return err
		}
		p.Target.ServerID = id
		p.Target.Host, p.Target.Port, p.Target.User, p.Target.KeyRef = "", 0, "", ""
		if err := s.store.SavePipeline(p); err != nil {
			return err
		}
		n++
	}
	// 旧版 SSH 私钥凭据已迁移到服务器，设置中只保留密文凭据。
	var keep []model.Credential
	dropped := 0
	for _, c := range settings.Credentials {
		if c.Type == model.CredSSHKey {
			dropped++
			continue
		}
		keep = append(keep, c)
	}
	if dropped > 0 {
		s.settingsMu.Lock()
		st := s.settings
		st.Credentials = keep
		if err := s.store.SaveSettings(st); err != nil {
			s.settingsMu.Unlock()
			return err
		}
		s.settings = st
		s.settingsMu.Unlock()
	}
	if n > 0 || dropped > 0 {
		log.Printf("已迁移旧版数据：%d 个流程的目标主机转为服务器管理，%d 个 SSH 私钥凭据并入服务器", n, dropped)
	}
	return nil
}
