// Package store 基于 SQLite 持久化流程、服务器、执行记录与设置。
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"xxdeploy/internal/model"
	"xxdeploy/internal/secret"
)

// ErrNotFound 记录不存在。
var ErrNotFound = errors.New("记录不存在")

// Store 数据访问层。
type Store struct {
	db  *sql.DB
	box *secret.Box
}

// baseSchema v0.1 的表结构；之后的变更都通过 migrations 追加，兼容旧数据库。
const baseSchema = `
CREATE TABLE IF NOT EXISTS pipelines (
	id          TEXT PRIMARY KEY,
	name        TEXT NOT NULL,
	data        TEXT NOT NULL,
	created_at  TEXT NOT NULL,
	updated_at  TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS executions (
	id               TEXT PRIMARY KEY,
	pipeline_id      TEXT NOT NULL,
	pipeline_name    TEXT NOT NULL,
	status           TEXT NOT NULL,
	version          TEXT NOT NULL DEFAULT '',
	triggered_by     TEXT NOT NULL DEFAULT '',
	note             TEXT NOT NULL DEFAULT '',
	failed_step_id   TEXT NOT NULL DEFAULT '',
	failed_step_name TEXT NOT NULL DEFAULT '',
	snapshot         TEXT NOT NULL,
	log_dir          TEXT NOT NULL,
	created_at       TEXT NOT NULL,
	started_at       TEXT,
	ended_at         TEXT
);
CREATE INDEX IF NOT EXISTS idx_exec_pipeline ON executions(pipeline_id, created_at);
CREATE INDEX IF NOT EXISTS idx_exec_created ON executions(created_at);
CREATE TABLE IF NOT EXISTS step_runs (
	id               INTEGER PRIMARY KEY AUTOINCREMENT,
	execution_id     TEXT NOT NULL REFERENCES executions(id) ON DELETE CASCADE,
	step_id          TEXT NOT NULL,
	step_index       INTEGER NOT NULL,
	step_name        TEXT NOT NULL,
	step_type        TEXT NOT NULL,
	attempt          INTEGER NOT NULL,
	status           TEXT NOT NULL,
	command          TEXT NOT NULL DEFAULT '',
	remote_command   TEXT NOT NULL DEFAULT '',
	exit_code        INTEGER,
	error            TEXT NOT NULL DEFAULT '',
	ignored_failure  INTEGER NOT NULL DEFAULT 0,
	started_at       TEXT,
	ended_at         TEXT,
	duration_ms      INTEGER NOT NULL DEFAULT 0,
	line_count       INTEGER NOT NULL DEFAULT 0,
	log_file         TEXT NOT NULL DEFAULT '',
	UNIQUE(execution_id, step_id, attempt)
);
CREATE INDEX IF NOT EXISTS idx_step_runs_exec ON step_runs(execution_id, id);
CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

// migrations 按顺序执行，PRAGMA user_version 记录已执行到第几个。
var migrations = []string{
	// v0.2：服务器管理、逐步执行（执行可保持未结束状态）、步骤结果摘要。
	`CREATE TABLE servers (
		id          TEXT PRIMARY KEY,
		name        TEXT NOT NULL,
		data        TEXT NOT NULL,
		secret      TEXT NOT NULL DEFAULT '',
		created_at  TEXT NOT NULL,
		updated_at  TEXT NOT NULL
	);
	ALTER TABLE executions ADD COLUMN closed INTEGER NOT NULL DEFAULT 0;
	UPDATE executions SET closed = 1;
	CREATE INDEX idx_exec_open ON executions(pipeline_id, closed);
	ALTER TABLE step_runs ADD COLUMN summary TEXT NOT NULL DEFAULT '';
	ALTER TABLE step_runs ADD COLUMN location TEXT NOT NULL DEFAULT '';`,
	// v0.3：代码仓库管理、每次执行独立的工作目录。
	`CREATE TABLE repositories (
		id          TEXT PRIMARY KEY,
		name        TEXT NOT NULL,
		data        TEXT NOT NULL,
		secret      TEXT NOT NULL DEFAULT '',
		created_at  TEXT NOT NULL,
		updated_at  TEXT NOT NULL
	);
	ALTER TABLE executions ADD COLUMN work_dir TEXT NOT NULL DEFAULT '';`,
}

// Open 打开（或创建）数据库，并执行未完成的迁移。
func Open(path string, box *secret.Box) (*Store, error) {
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// 单连接串行化写入，避免 database is locked。
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(baseSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("初始化数据库失败: %w", err)
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, box: box}, nil
}

func migrate(db *sql.DB) error {
	var ver int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&ver); err != nil {
		return err
	}
	for i := ver; i < len(migrations); i++ {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("数据库迁移 %d 失败: %w", i+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Close 关闭数据库。
func (s *Store) Close() error { return s.db.Close() }

func fmtTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func fmtTimePtr(t *time.Time) sql.NullString {
	if t == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: fmtTime(*t), Valid: true}
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t.Local()
}

func parseTimePtr(ns sql.NullString) *time.Time {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	t := parseTime(ns.String)
	return &t
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---------- Pipelines ----------

// ListPipelines 返回全部流程（按更新时间倒序）。
func (s *Store) ListPipelines() ([]model.Pipeline, error) {
	rows, err := s.db.Query(`SELECT data FROM pipelines ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Pipeline{}
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var p model.Pipeline
		if err := json.Unmarshal([]byte(data), &p); err != nil {
			return nil, err
		}
		p.Normalize()
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetPipeline 按 ID 读取流程。
func (s *Store) GetPipeline(id string) (*model.Pipeline, error) {
	var data string
	err := s.db.QueryRow(`SELECT data FROM pipelines WHERE id = ?`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var p model.Pipeline
	if err := json.Unmarshal([]byte(data), &p); err != nil {
		return nil, err
	}
	p.Normalize()
	return &p, nil
}

// SavePipeline 新建或更新流程。
func (s *Store) SavePipeline(p *model.Pipeline) error {
	cp := *p
	cp.Server = nil // 服务器信息只出现在执行快照中
	data, err := json.Marshal(&cp)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO pipelines (id, name, data, created_at, updated_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name = excluded.name, data = excluded.data, updated_at = excluded.updated_at`,
		p.ID, p.Name, string(data), fmtTime(p.CreatedAt), fmtTime(p.UpdatedAt))
	return err
}

// DeletePipeline 删除流程（执行历史保留）。
func (s *Store) DeletePipeline(id string) error {
	res, err := s.db.Exec(`DELETE FROM pipelines WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------- Servers ----------

// ListServers 返回全部服务器（按名称排序，不含敏感信息）。
func (s *Store) ListServers() ([]model.Server, error) {
	rows, err := s.db.Query(`SELECT data FROM servers ORDER BY name COLLATE NOCASE, created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Server{}
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var srv model.Server
		if err := json.Unmarshal([]byte(data), &srv); err != nil {
			return nil, err
		}
		out = append(out, srv)
	}
	return out, rows.Err()
}

// GetServer 读取服务器（不含敏感信息）。
func (s *Store) GetServer(id string) (*model.Server, error) {
	var data string
	err := s.db.QueryRow(`SELECT data FROM servers WHERE id = ?`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var srv model.Server
	if err := json.Unmarshal([]byte(data), &srv); err != nil {
		return nil, err
	}
	return &srv, nil
}

// GetServerSecrets 解密读取服务器的敏感信息。
func (s *Store) GetServerSecrets(id string) (model.ServerSecrets, error) {
	var enc string
	err := s.db.QueryRow(`SELECT secret FROM servers WHERE id = ?`, id).Scan(&enc)
	if errors.Is(err, sql.ErrNoRows) {
		return model.ServerSecrets{}, ErrNotFound
	}
	if err != nil {
		return model.ServerSecrets{}, err
	}
	var sec model.ServerSecrets
	if enc == "" {
		return sec, nil
	}
	if s.box == nil {
		return sec, secret.ErrDecrypt
	}
	plain, err := s.box.Open(enc)
	if err != nil {
		return sec, err
	}
	if err := json.Unmarshal(plain, &sec); err != nil {
		return sec, secret.ErrDecrypt
	}
	return sec, nil
}

// SaveServer 新建或更新服务器；sec 为 nil 时保留原有敏感信息。
func (s *Store) SaveServer(srv *model.Server, sec *model.ServerSecrets) error {
	if sec == nil {
		cur, err := s.GetServerSecrets(srv.ID)
		switch {
		case errors.Is(err, ErrNotFound):
			cur = model.ServerSecrets{}
		case err != nil:
			return err
		}
		sec = &cur
	}
	srv.HasPassword = sec.Password != ""
	srv.HasKeyContent = sec.KeyContent != ""
	srv.HasPassphrase = sec.Passphrase != ""
	srv.HasSudoPassword = sec.SudoPassword != ""
	var enc string
	if *sec != (model.ServerSecrets{}) {
		if s.box == nil {
			return errors.New("未初始化加密密钥，无法保存敏感信息")
		}
		plain, err := json.Marshal(sec)
		if err != nil {
			return err
		}
		if enc, err = s.box.Seal(plain); err != nil {
			return err
		}
	}
	data, err := json.Marshal(srv)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO servers (id, name, data, secret, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name = excluded.name, data = excluded.data, secret = excluded.secret, updated_at = excluded.updated_at`,
		srv.ID, srv.Name, string(data), enc, fmtTime(srv.CreatedAt), fmtTime(srv.UpdatedAt))
	return err
}

// ---------- Repositories ----------

// ListRepos 返回全部代码仓库（按名称排序，不含敏感信息）。
func (s *Store) ListRepos() ([]model.Repository, error) {
	rows, err := s.db.Query(`SELECT data FROM repositories ORDER BY name COLLATE NOCASE, created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Repository{}
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var r model.Repository
		if err := json.Unmarshal([]byte(data), &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetRepo 读取代码仓库（不含敏感信息）。
func (s *Store) GetRepo(id string) (*model.Repository, error) {
	var data string
	err := s.db.QueryRow(`SELECT data FROM repositories WHERE id = ?`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var r model.Repository
	if err := json.Unmarshal([]byte(data), &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// GetRepoSecrets 解密读取代码仓库的密码。
func (s *Store) GetRepoSecrets(id string) (model.RepoSecrets, error) {
	var enc string
	err := s.db.QueryRow(`SELECT secret FROM repositories WHERE id = ?`, id).Scan(&enc)
	if errors.Is(err, sql.ErrNoRows) {
		return model.RepoSecrets{}, ErrNotFound
	}
	if err != nil {
		return model.RepoSecrets{}, err
	}
	var sec model.RepoSecrets
	if enc == "" {
		return sec, nil
	}
	if s.box == nil {
		return sec, secret.ErrDecrypt
	}
	plain, err := s.box.Open(enc)
	if err != nil {
		return sec, err
	}
	if err := json.Unmarshal(plain, &sec); err != nil {
		return sec, secret.ErrDecrypt
	}
	return sec, nil
}

// SaveRepo 新建或更新代码仓库；sec 为 nil 时保留原有密码。
func (s *Store) SaveRepo(r *model.Repository, sec *model.RepoSecrets) error {
	if sec == nil {
		cur, err := s.GetRepoSecrets(r.ID)
		switch {
		case errors.Is(err, ErrNotFound):
			cur = model.RepoSecrets{}
		case err != nil:
			return err
		}
		sec = &cur
	}
	r.HasPassword = sec.Password != ""
	var enc string
	if *sec != (model.RepoSecrets{}) {
		if s.box == nil {
			return errors.New("未初始化加密密钥，无法保存敏感信息")
		}
		plain, err := json.Marshal(sec)
		if err != nil {
			return err
		}
		if enc, err = s.box.Seal(plain); err != nil {
			return err
		}
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO repositories (id, name, data, secret, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name = excluded.name, data = excluded.data, secret = excluded.secret, updated_at = excluded.updated_at`,
		r.ID, r.Name, string(data), enc, fmtTime(r.CreatedAt), fmtTime(r.UpdatedAt))
	return err
}

// DeleteRepo 删除代码仓库。
func (s *Store) DeleteRepo(id string) error {
	res, err := s.db.Exec(`DELETE FROM repositories WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteServer 删除服务器。
func (s *Store) DeleteServer(id string) error {
	res, err := s.db.Exec(`DELETE FROM servers WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------- Executions ----------

const execCols = `id, pipeline_id, pipeline_name, status, closed, version, triggered_by, note, failed_step_id, failed_step_name, log_dir, work_dir, created_at, started_at, ended_at`

type scanner interface{ Scan(dest ...any) error }

func scanExecution(sc scanner) (*model.Execution, error) {
	var e model.Execution
	var created string
	var closed int
	var started, ended sql.NullString
	if err := sc.Scan(&e.ID, &e.PipelineID, &e.PipelineName, &e.Status, &closed, &e.Version, &e.TriggeredBy, &e.Note,
		&e.FailedStepID, &e.FailedStepName, &e.LogDir, &e.WorkDir, &created, &started, &ended); err != nil {
		return nil, err
	}
	e.Closed = closed != 0
	e.CreatedAt = parseTime(created)
	e.StartedAt = parseTimePtr(started)
	e.EndedAt = parseTimePtr(ended)
	return &e, nil
}

// CreateExecution 新建执行记录（含流程快照）。
func (s *Store) CreateExecution(e *model.Execution) error {
	snap, err := json.Marshal(e.Snapshot)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO executions (id, pipeline_id, pipeline_name, status, closed, version, triggered_by, note,
		failed_step_id, failed_step_name, snapshot, log_dir, work_dir, created_at, started_at, ended_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ID, e.PipelineID, e.PipelineName, e.Status, boolInt(e.Closed), e.Version, e.TriggeredBy, e.Note,
		e.FailedStepID, e.FailedStepName, string(snap), e.LogDir, e.WorkDir, fmtTime(e.CreatedAt),
		fmtTimePtr(e.StartedAt), fmtTimePtr(e.EndedAt))
	return err
}

// UpdateExecution 更新执行状态字段（快照不变）。
func (s *Store) UpdateExecution(e *model.Execution) error {
	_, err := s.db.Exec(`UPDATE executions SET status = ?, closed = ?, version = ?, note = ?, failed_step_id = ?, failed_step_name = ?,
		started_at = ?, ended_at = ? WHERE id = ?`,
		e.Status, boolInt(e.Closed), e.Version, e.Note, e.FailedStepID, e.FailedStepName,
		fmtTimePtr(e.StartedAt), fmtTimePtr(e.EndedAt), e.ID)
	return err
}

// GetExecution 读取执行记录；withSnapshot 为真时同时解析流程快照。
func (s *Store) GetExecution(id string, withSnapshot bool) (*model.Execution, error) {
	row := s.db.QueryRow(`SELECT `+execCols+`, snapshot FROM executions WHERE id = ?`, id)
	var snap string
	e, err := scanExecution(scanFunc(func(dest ...any) error {
		return row.Scan(append(dest, &snap)...)
	}))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if withSnapshot {
		var p model.Pipeline
		if err := json.Unmarshal([]byte(snap), &p); err != nil {
			return nil, fmt.Errorf("解析流程快照失败: %w", err)
		}
		p.Normalize()
		e.Snapshot = &p
	}
	return e, nil
}

type scanFunc func(dest ...any) error

func (f scanFunc) Scan(dest ...any) error { return f(dest...) }

// ExecFilter 执行历史查询条件。
type ExecFilter struct {
	PipelineID string
	Status     string
	Open       *bool // 只查未结束（true）或已结束（false）的执行
	Limit      int
	Offset     int
}

// ListExecutions 分页查询执行历史（按创建时间倒序）。
func (s *Store) ListExecutions(f ExecFilter) ([]model.Execution, int, error) {
	var where []string
	var args []any
	if f.PipelineID != "" {
		where = append(where, "pipeline_id = ?")
		args = append(args, f.PipelineID)
	}
	if f.Status != "" {
		where = append(where, "status = ?")
		args = append(args, f.Status)
	}
	if f.Open != nil {
		where = append(where, "closed = ?")
		args = append(args, boolInt(!*f.Open))
	}
	cond := ""
	if len(where) > 0 {
		cond = " WHERE " + strings.Join(where, " AND ")
	}
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM executions`+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 20
	}
	rows, err := s.db.Query(`SELECT `+execCols+` FROM executions`+cond+` ORDER BY created_at DESC LIMIT ? OFFSET ?`,
		append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []model.Execution{}
	for rows.Next() {
		e, err := scanExecution(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *e)
	}
	return out, total, rows.Err()
}

// OpenExecutions 返回流程中未结束的执行（按创建时间倒序）。
func (s *Store) OpenExecutions(pipelineID string) ([]model.Execution, error) {
	open := true
	list, _, err := s.ListExecutions(ExecFilter{PipelineID: pipelineID, Open: &open, Limit: 500})
	return list, err
}

// LatestExecutions 返回每个流程最近一次执行。
func (s *Store) LatestExecutions() (map[string]model.Execution, error) {
	rows, err := s.db.Query(`SELECT ` + execCols + ` FROM executions e
		WHERE created_at = (SELECT MAX(created_at) FROM executions WHERE pipeline_id = e.pipeline_id)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]model.Execution{}
	for rows.Next() {
		e, err := scanExecution(rows)
		if err != nil {
			return nil, err
		}
		out[e.PipelineID] = *e
	}
	return out, rows.Err()
}

// InterruptRunning 服务启动时把遗留的 running 状态标记为失败（执行保持未结束，可重试）。
func (s *Store) InterruptRunning(note string) (int, error) {
	now := fmtTime(time.Now())
	if _, err := s.db.Exec(`UPDATE step_runs SET status = ?, error = ?, ended_at = ? WHERE status = ?`,
		model.StatusFailed, note, now, model.StatusRunning); err != nil {
		return 0, err
	}
	res, err := s.db.Exec(`UPDATE executions SET status = ?, note = ? WHERE status = ?`,
		model.StatusFailed, note, model.StatusRunning)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ---------- Step runs ----------

const stepCols = `id, execution_id, step_id, step_index, step_name, step_type, location, attempt, status, command, remote_command,
	exit_code, error, summary, ignored_failure, started_at, ended_at, duration_ms, line_count, log_file`

func scanStepRun(sc scanner) (*model.StepRun, error) {
	var r model.StepRun
	var exit sql.NullInt64
	var ignored int
	var started, ended sql.NullString
	if err := sc.Scan(&r.ID, &r.ExecutionID, &r.StepID, &r.StepIndex, &r.StepName, &r.Action, &r.Location, &r.Attempt, &r.Status,
		&r.Command, &r.RemoteCommand, &exit, &r.Error, &r.Summary, &ignored, &started, &ended, &r.DurationMs, &r.LineCount, &r.LogFile); err != nil {
		return nil, err
	}
	if exit.Valid {
		c := int(exit.Int64)
		r.ExitCode = &c
	}
	r.IgnoredFailure = ignored != 0
	r.StartedAt = parseTimePtr(started)
	r.EndedAt = parseTimePtr(ended)
	return &r, nil
}

func nullInt(p *int) sql.NullInt64 {
	if p == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: int64(*p), Valid: true}
}

// InsertStepRun 新增步骤执行记录，回填自增 ID。
func (s *Store) InsertStepRun(r *model.StepRun) error {
	res, err := s.db.Exec(`INSERT INTO step_runs (execution_id, step_id, step_index, step_name, step_type, location, attempt, status,
		command, remote_command, exit_code, error, summary, ignored_failure, started_at, ended_at, duration_ms, line_count, log_file)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ExecutionID, r.StepID, r.StepIndex, r.StepName, r.Action, r.Location, r.Attempt, r.Status,
		r.Command, r.RemoteCommand, nullInt(r.ExitCode), r.Error, r.Summary, boolInt(r.IgnoredFailure),
		fmtTimePtr(r.StartedAt), fmtTimePtr(r.EndedAt), r.DurationMs, r.LineCount, r.LogFile)
	if err != nil {
		return err
	}
	r.ID, _ = res.LastInsertId()
	return nil
}

// UpdateStepRun 更新步骤执行结果。
func (s *Store) UpdateStepRun(r *model.StepRun) error {
	_, err := s.db.Exec(`UPDATE step_runs SET status = ?, command = ?, remote_command = ?, exit_code = ?, error = ?, summary = ?,
		ignored_failure = ?, started_at = ?, ended_at = ?, duration_ms = ?, line_count = ?, log_file = ? WHERE id = ?`,
		r.Status, r.Command, r.RemoteCommand, nullInt(r.ExitCode), r.Error, r.Summary, boolInt(r.IgnoredFailure),
		fmtTimePtr(r.StartedAt), fmtTimePtr(r.EndedAt), r.DurationMs, r.LineCount, r.LogFile, r.ID)
	return err
}

// ListStepRuns 返回某次执行的全部步骤尝试（按发生顺序）。
func (s *Store) ListStepRuns(execID string) ([]model.StepRun, error) {
	rows, err := s.db.Query(`SELECT `+stepCols+` FROM step_runs WHERE execution_id = ? ORDER BY id`, execID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.StepRun{}
	for rows.Next() {
		r, err := scanStepRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// GetStepRun 读取指定尝试；attempt<=0 表示最近一次。
func (s *Store) GetStepRun(execID, stepID string, attempt int) (*model.StepRun, error) {
	var row *sql.Row
	if attempt > 0 {
		row = s.db.QueryRow(`SELECT `+stepCols+` FROM step_runs WHERE execution_id = ? AND step_id = ? AND attempt = ?`, execID, stepID, attempt)
	} else {
		row = s.db.QueryRow(`SELECT `+stepCols+` FROM step_runs WHERE execution_id = ? AND step_id = ? ORDER BY attempt DESC LIMIT 1`, execID, stepID)
	}
	r, err := scanStepRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// NextAttempt 返回步骤下一次尝试序号。
func (s *Store) NextAttempt(execID, stepID string) (int, error) {
	var n sql.NullInt64
	err := s.db.QueryRow(`SELECT MAX(attempt) FROM step_runs WHERE execution_id = ? AND step_id = ?`, execID, stepID).Scan(&n)
	if err != nil {
		return 0, err
	}
	return int(n.Int64) + 1, nil
}

// CountStepRuns 返回执行的步骤记录数。
func (s *Store) CountStepRuns(execID string) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM step_runs WHERE execution_id = ?`, execID).Scan(&n)
	return n, err
}

// ---------- Settings ----------

const settingsKey = "settings"

// GetSettings 读取设置（不存在时返回默认值）。
func (s *Store) GetSettings() (model.Settings, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, settingsKey).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Settings{}.WithDefaults(), nil
	}
	if err != nil {
		return model.Settings{}, err
	}
	var st model.Settings
	if err := json.Unmarshal([]byte(v), &st); err != nil {
		return model.Settings{}, err
	}
	return st.WithDefaults(), nil
}

// SaveSettings 保存设置。
func (s *Store) SaveSettings(st model.Settings) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		settingsKey, string(data))
	return err
}
