// Package engine 执行引擎：按顺序逐步执行流程步骤，负责超时取消、执行前确认、
// 失败即停、日志落盘与实时推送。
package engine

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"xxdeploy/internal/actions"
	"xxdeploy/internal/check"
	"xxdeploy/internal/model"
	"xxdeploy/internal/render"
	"xxdeploy/internal/sshx"
	"xxdeploy/internal/store"
)

// Error 引擎错误，Code 对应 HTTP 状态码。
type Error struct {
	Code        int           `json:"-"`
	Message     string        `json:"error"`
	Issues      []model.Issue `json:"issues,omitempty"`
	ExecutionID string        `json:"executionId,omitempty"`
	NextStepID  string        `json:"nextStepId,omitempty"`
}

func (e *Error) Error() string { return e.Message }

func newErr(code int, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Options 引擎依赖。
type Options struct {
	Store         *store.Store
	Settings      func() model.Settings
	DefaultLogDir string
	// DefaultWorkRoot 设置中没有指定工作目录时使用（数据目录下的 work）。
	DefaultWorkRoot string
	LookupEnv       func(string) (string, bool)
}

// Engine 执行引擎。
type Engine struct {
	store           *store.Store
	hub             *Hub
	settings        func() model.Settings
	defaultLogDir   string
	defaultWorkRoot string
	lookupEnv       func(string) (string, bool)

	mu       sync.Mutex
	runs     map[string]*activeRun // 执行 ID → 运行中的循环
	pipes    map[string]string     // 流程 ID → 运行中的执行 ID
	locks    map[string]*sync.Mutex
	sessions map[string]*actions.Session // 执行 ID → 共享 SSH 会话（执行结束时关闭）

	ctx    context.Context
	stop   context.CancelFunc
	wg     sync.WaitGroup
	closed atomic.Bool
}

type activeRun struct {
	execID     string
	pipelineID string
	cancel     context.CancelFunc
	cancelled  atomic.Bool
	// auto 自动执行：每步完成后倒计时 autoDelay 再执行下一步（需要确认的步骤仍等待人工确认）。
	auto atomic.Bool

	mu        sync.Mutex
	stepID    string
	waitStep  string
	confirmCh chan bool
	autoUntil time.Time     // 倒计时截止时间
	autoNext  string        // 倒计时结束后执行的步骤
	wake      chan struct{} // 打断倒计时：立即执行或取消自动执行
	ending    bool          // 只执行一步的循环已决定结束，此时再转为自动执行需要等收尾后重新开始

	done chan struct{} // 循环收尾完成（已从运行表中移除）后关闭
}

// autoDelay 自动执行时两步之间的倒计时。
var autoDelay = 5 * time.Second

// runMode 一次启动执行多少步。
type runMode int

const (
	runOne  runMode = iota // 只执行下一步
	runAll                 // 连续执行剩余步骤（脚本使用）
	runAuto                // 自动执行：每步完成后倒计时再继续
)

// Detail 执行详情。
type Detail struct {
	Execution *model.Execution `json:"execution"`
	Pipeline  *model.Pipeline  `json:"pipeline"`
	Runs      []model.StepRun  `json:"runs"`
}

// New 创建引擎，并把上次异常退出遗留的 running 记录标记为失败。
func New(o Options) *Engine {
	ctx, stop := context.WithCancel(context.Background())
	e := &Engine{
		store:           o.Store,
		hub:             NewHub(),
		settings:        o.Settings,
		defaultLogDir:   o.DefaultLogDir,
		defaultWorkRoot: o.DefaultWorkRoot,
		lookupEnv:       o.LookupEnv,
		runs:            map[string]*activeRun{},
		pipes:           map[string]string{},
		locks:           map[string]*sync.Mutex{},
		sessions:        map[string]*actions.Session{},
		ctx:             ctx,
		stop:            stop,
	}
	if e.lookupEnv == nil {
		e.lookupEnv = os.LookupEnv
	}
	if n, err := e.store.InterruptRunning("xxdeploy 进程退出，该步骤被中断（远程结果未知，请检查目标机状态后重试）"); err != nil {
		log.Printf("恢复中断的执行失败: %v", err)
	} else if n > 0 {
		log.Printf("已将 %d 个中断的执行标记为失败", n)
	}
	return e
}

// Hub 返回事件分发器。
func (e *Engine) Hub() *Hub { return e.hub }

// session 返回执行的共享 SSH 会话，没有时新建（created 为 true）。
func (e *Engine) session(execID string) (s *actions.Session, created bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if s = e.sessions[execID]; s == nil {
		s, created = actions.NewSession(), true
		e.sessions[execID] = s
	}
	return s, created
}

// sharedStepRan 本次执行中，第 i 步之前是否已经执行过使用共享会话的步骤。
func (e *Engine) sharedStepRan(x *model.Execution, i int) bool {
	latest := e.latestRuns(x.ID)
	for j := 0; j < i; j++ {
		st := &x.Snapshot.Steps[j]
		if st.SharedSession && st.Action == model.ActionCustomRemote && latest[st.ID] != nil {
			return true
		}
	}
	return false
}

// dropSession 执行结束：关闭共享 SSH 会话，丢弃其中的目录和环境变量。
func (e *Engine) dropSession(execID string) {
	e.mu.Lock()
	s := e.sessions[execID]
	delete(e.sessions, execID)
	e.mu.Unlock()
	if s != nil {
		s.Close()
	}
}

func (e *Engine) currentSettings() model.Settings {
	s := e.settings().WithDefaults()
	if strings.TrimSpace(s.LogDir) == "" {
		s.LogDir = e.defaultLogDir
	}
	if strings.TrimSpace(s.WorkRoot) == "" {
		s.WorkRoot = e.defaultWorkRoot
	}
	return s
}

func (e *Engine) execLock(id string) *sync.Mutex {
	e.mu.Lock()
	defer e.mu.Unlock()
	l := e.locks[id]
	if l == nil {
		l = &sync.Mutex{}
		e.locks[id] = l
	}
	return l
}

// ---------- 步骤进度 ----------

func latestOf(runs []model.StepRun) map[string]*model.StepRun {
	m := map[string]*model.StepRun{}
	for i := range runs {
		r := &runs[i]
		if cur := m[r.StepID]; cur == nil || r.Attempt > cur.Attempt {
			m[r.StepID] = r
		}
	}
	return m
}

func passed(r *model.StepRun) bool {
	return r != nil && (r.Status == model.StatusSucceeded || r.Status == model.StatusSkipped || (r.Status == model.StatusFailed && r.IgnoredFailure))
}

// NextIndex 返回下一个要执行的步骤下标（第一个未完成的已启用步骤），全部完成时返回 -1。
func NextIndex(snap *model.Pipeline, latest map[string]*model.StepRun) int {
	for i := range snap.Steps {
		s := &snap.Steps[i]
		if s.Enabled && !passed(latest[s.ID]) {
			return i
		}
	}
	return -1
}

// Progress 返回已完成与总共需要执行的步骤数。
func Progress(snap *model.Pipeline, latest map[string]*model.StepRun) (done, total int) {
	for i := range snap.Steps {
		s := &snap.Steps[i]
		if !s.Enabled {
			continue
		}
		total++
		if passed(latest[s.ID]) {
			done++
		}
	}
	return
}

func (e *Engine) latestRuns(execID string) map[string]*model.StepRun {
	runs, err := e.store.ListStepRuns(execID)
	if err != nil {
		log.Printf("读取步骤记录失败: %v", err)
	}
	return latestOf(runs)
}

// decorate 填充运行时字段（运行状态、下一步、进度）。
func (e *Engine) decorate(x *model.Execution, snap *model.Pipeline, runs []model.StepRun) {
	e.mu.Lock()
	r := e.runs[x.ID]
	e.mu.Unlock()
	x.Active = r != nil
	x.WaitingStepID, x.Auto, x.AutoNextAt, x.AutoNextStepID = "", false, nil, ""
	if r != nil {
		x.Auto = r.auto.Load()
		r.mu.Lock()
		x.WaitingStepID = r.waitStep
		if !r.autoUntil.IsZero() {
			t := r.autoUntil
			x.AutoNextAt, x.AutoNextStepID = &t, r.autoNext
		}
		r.mu.Unlock()
	}
	x.NextStepID, x.DoneSteps, x.TotalSteps = "", 0, 0
	if snap != nil {
		latest := latestOf(runs)
		x.DoneSteps, x.TotalSteps = Progress(snap, latest)
		if !x.Closed {
			if i := NextIndex(snap, latest); i >= 0 {
				x.NextStepID = snap.Steps[i].ID
			}
		}
	}
}

// Decorate 对外提供运行时字段填充（列表页使用）。
func (e *Engine) Decorate(x *model.Execution) {
	var snap *model.Pipeline
	var runs []model.StepRun
	if full, err := e.store.GetExecution(x.ID, true); err == nil {
		snap = full.Snapshot
		runs, _ = e.store.ListStepRuns(x.ID)
	}
	e.decorate(x, snap, runs)
}

// ActiveCount 正在运行的执行数（包括等待确认、自动执行倒计时中的）。
func (e *Engine) ActiveCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.runs)
}

// RunningFor 返回流程正在运行的执行 ID。
func (e *Engine) RunningFor(pipelineID string) (string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	id, ok := e.pipes[pipelineID]
	return id, ok
}

// Detail 读取执行详情（与状态变更互斥，避免读到中间态）。
func (e *Engine) Detail(id string) (*Detail, error) {
	l := e.execLock(id)
	l.Lock()
	defer l.Unlock()
	return e.detailLocked(id)
}

func (e *Engine) detailLocked(id string) (*Detail, error) {
	x, err := e.store.GetExecution(id, true)
	if errors.Is(err, store.ErrNotFound) {
		return nil, newErr(404, "执行记录不存在")
	}
	if err != nil {
		return nil, err
	}
	runs, err := e.store.ListStepRuns(id)
	if err != nil {
		return nil, err
	}
	e.decorate(x, x.Snapshot, runs)
	return &Detail{Execution: x, Pipeline: x.Snapshot, Runs: runs}, nil
}

// Subscribe 订阅执行事件：在执行锁内先取快照再注册，保证事件不倒序。
func (e *Engine) Subscribe(id string) (*Sub, error) {
	l := e.execLock(id)
	l.Lock()
	defer l.Unlock()
	d, err := e.detailLocked(id)
	if err != nil {
		return nil, err
	}
	return e.hub.subscribe(id, Frame("snapshot", d)), nil
}

// publishExecState 读取当前执行状态并推送。
func (e *Engine) publishExecState(id string) {
	l := e.execLock(id)
	l.Lock()
	defer l.Unlock()
	x, err := e.store.GetExecution(id, true)
	if err != nil {
		return
	}
	runs, _ := e.store.ListStepRuns(id)
	e.decorate(x, x.Snapshot, runs)
	e.hub.Publish(id, "execution", x)
}

func (e *Engine) saveExec(x *model.Execution) {
	if err := e.store.UpdateExecution(x); err != nil {
		log.Printf("保存执行 %s 失败: %v", x.ID, err)
	}
	e.publishExecState(x.ID)
}

func (e *Engine) insertStep(r *model.StepRun) {
	l := e.execLock(r.ExecutionID)
	l.Lock()
	defer l.Unlock()
	if err := e.store.InsertStepRun(r); err != nil {
		log.Printf("保存步骤记录失败: %v", err)
	}
	e.hub.Publish(r.ExecutionID, "step", r)
}

func (e *Engine) updateStep(r *model.StepRun) {
	l := e.execLock(r.ExecutionID)
	l.Lock()
	defer l.Unlock()
	if err := e.store.UpdateStepRun(r); err != nil {
		log.Printf("更新步骤记录失败: %v", err)
	}
	e.hub.Publish(r.ExecutionID, "step", r)
}

// ---------- 创建与结束执行 ----------

func usesRemote(p *model.Pipeline) bool {
	for _, s := range p.Steps {
		if a := actions.Get(s.Action); s.Enabled && a != nil && a.Remote() {
			return true
		}
	}
	return false
}

// CreateExecution 基于流程当前配置创建执行实例（保存流程与服务器信息快照）。
func (e *Engine) CreateExecution(pipelineID, version, operator string) (*model.Execution, error) {
	if e.closed.Load() {
		return nil, newErr(503, "服务正在关闭")
	}
	p, err := e.store.GetPipeline(pipelineID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, newErr(404, "流程不存在")
	}
	if err != nil {
		return nil, err
	}
	if !p.Enabled {
		return nil, newErr(409, "流程「%s」已禁用，不能执行", p.Name)
	}
	if len(p.Steps) == 0 {
		return nil, newErr(422, "流程没有任何步骤")
	}
	if id, ok := e.RunningFor(pipelineID); ok {
		return nil, &Error{Code: 409, Message: "该流程有步骤正在执行，同一流程同一时间只允许一个执行", ExecutionID: id}
	}
	snap := p.Clone()
	if p.Target.ServerID != "" {
		srv, err := e.store.GetServer(p.Target.ServerID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return nil, newErr(422, "流程选择的服务器已被删除，请重新选择服务器")
		case err != nil:
			return nil, err
		}
		snap.Server = srv
	} else if usesRemote(p) {
		return nil, newErr(422, "流程包含在服务器上执行的步骤，但没有选择目标服务器")
	}
	repos, err := e.ReposOf(p)
	if err != nil {
		return nil, err
	}
	snap.Repos = repos
	// 同一流程只允许一个未结束的执行：未开始的旧执行自动结束，已开始的需要先继续完成或手动结束。
	open, err := e.store.OpenExecutions(pipelineID)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for i := range open {
		old := &open[i]
		n, err := e.store.CountStepRuns(old.ID)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, &Error{Code: 409, ExecutionID: old.ID,
				Message: fmt.Sprintf("该流程有一个未完成的执行（%s 创建），请继续执行完，或先结束它再新建", old.CreatedAt.Format("01-02 15:04"))}
		}
		old.Closed, old.Status, old.EndedAt = true, model.StatusCancelled, &now
		old.Note = "未开始执行，已被新的执行替代"
		if err := e.store.UpdateExecution(old); err != nil {
			return nil, err
		}
	}
	x := &model.Execution{
		ID:           model.NewExecutionID(now),
		PipelineID:   p.ID,
		PipelineName: p.Name,
		Status:       model.StatusPending,
		Version:      strings.TrimSpace(version),
		TriggeredBy:  operator,
		CreatedAt:    now,
		Snapshot:     snap,
	}
	settings := e.currentSettings()
	x.LogDir = filepath.Join(settings.LogDir, x.ID)
	if err := os.MkdirAll(x.LogDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建日志目录失败: %w", err)
	}
	if settings.WorkRoot != "" {
		x.WorkDir = filepath.ToSlash(filepath.Join(settings.WorkRoot, x.ID))
		if err := os.MkdirAll(x.WorkDir, 0o755); err != nil {
			return nil, fmt.Errorf("创建工作目录失败: %w", err)
		}
	}
	if err := e.store.CreateExecution(x); err != nil {
		return nil, err
	}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		e.cleanWorkDirs(p.ID, settings)
	}()
	return x, nil
}

// ReposOf 返回流程中启用的步骤所选择的代码仓库（不含密码）；仓库已被删除时返回错误。
func (e *Engine) ReposOf(p *model.Pipeline) ([]model.Repository, error) {
	var out []model.Repository
	seen := map[string]bool{}
	for i := range p.Steps {
		s := &p.Steps[i]
		a := actions.Get(s.Action)
		if a == nil || !s.Enabled {
			continue
		}
		id := actions.RepoID(a, s)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		r, err := e.store.GetRepo(id)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return nil, newErr(422, "步骤「%s」选择的代码仓库已被删除，请重新选择", s.Name)
		case err != nil:
			return nil, err
		}
		out = append(out, *r)
	}
	return out, nil
}

// cleanWorkDirs 每个流程只保留最近几次执行的工作目录；未结束的执行和正在使用的目录不会删除。
func (e *Engine) cleanWorkDirs(pipelineID string, s model.Settings) {
	keep := s.KeepWork()
	if keep <= 0 || s.WorkRoot == "" {
		return
	}
	list, _, err := e.store.ListExecutions(store.ExecFilter{PipelineID: pipelineID, Limit: 500})
	if err != nil {
		log.Printf("清理工作目录：读取执行记录失败: %v", err)
		return
	}
	root, err := filepath.Abs(s.WorkRoot)
	if err != nil {
		return
	}
	n := 0
	for _, x := range list {
		if x.WorkDir == "" {
			continue
		}
		n++
		if n <= keep || !x.Closed {
			continue
		}
		dir, err := filepath.Abs(filepath.FromSlash(x.WorkDir))
		// 只删除工作根目录下、以执行 ID 命名的目录
		if err != nil || filepath.Dir(dir) != root || !model.IsExecutionID(filepath.Base(dir)) || filepath.Base(dir) != x.ID {
			continue
		}
		e.mu.Lock()
		_, running := e.runs[x.ID]
		e.mu.Unlock()
		if running {
			continue
		}
		if _, err := os.Lstat(dir); err != nil {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("清理工作目录 %s 失败: %v", dir, err)
		} else {
			log.Printf("已清理较早执行的工作目录 %s（每个流程保留最近 %d 次）", dir, keep)
		}
	}
}

// Close 结束执行：之后不能再继续执行任何步骤。
func (e *Engine) Close(execID, operator string) error {
	if run := e.activeRun(execID); run != nil {
		if run.auto.Load() {
			return newErr(409, "正在自动执行，请先取消自动执行")
		}
		return newErr(409, "有步骤正在执行，请先停止")
	}
	l := e.execLock(execID)
	l.Lock()
	x, err := e.store.GetExecution(execID, true)
	if err != nil {
		l.Unlock()
		if errors.Is(err, store.ErrNotFound) {
			return newErr(404, "执行记录不存在")
		}
		return err
	}
	if x.Closed {
		l.Unlock()
		return newErr(409, "执行已经结束")
	}
	runs, _ := e.store.ListStepRuns(execID)
	done, total := Progress(x.Snapshot, latestOf(runs))
	now := time.Now()
	x.Closed, x.EndedAt = true, &now
	if x.Status != model.StatusSucceeded {
		x.Status = model.StatusCancelled
	}
	x.Note = fmt.Sprintf("%s 结束了本次执行（已完成 %d/%d 步）", operator, done, total)
	err = e.store.UpdateExecution(x)
	l.Unlock()
	if err != nil {
		return err
	}
	e.dropSession(execID)
	e.publishExecState(execID)
	return nil
}

// ---------- 执行步骤 ----------

// RunNext 执行下一步。
func (e *Engine) RunNext(execID, operator string) error { return e.start(execID, "", runOne, operator) }

// RunStep 执行指定步骤（只能是下一步）。
func (e *Engine) RunStep(execID, stepID, operator string) error {
	return e.start(execID, stepID, runOne, operator)
}

// RunFrom 从指定步骤（只能是下一步）开始连续执行剩余步骤，供脚本使用。
func (e *Engine) RunFrom(execID, stepID, operator string) error {
	return e.start(execID, stepID, runAll, operator)
}

func (e *Engine) activeRun(execID string) *activeRun {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.runs[execID]
}

// RunAuto 自动执行：立即执行下一步，之后每步成功后倒计时 autoDelay 再执行下一步，直到全部完成。
// 需要确认的步骤仍弹窗等待人工确认；步骤失败、被停止或确认时选择「暂不执行」都会结束自动执行。
// 已有步骤正在执行时，该步骤完成后转为自动执行。
func (e *Engine) RunAuto(execID, operator string) error {
	if run := e.activeRun(execID); run != nil {
		if !run.auto.Load() {
			// 手动执行中转为自动执行：与直接开始自动执行一样，先校验剩余的全部步骤
			x, err := e.store.GetExecution(execID, true)
			if err != nil {
				return err
			}
			if next := NextIndex(x.Snapshot, e.latestRuns(execID)); next >= 0 {
				if err := e.checkSteps(x.Snapshot, next, true, e.currentSettings()); err != nil {
					return err
				}
			}
		}
		run.mu.Lock()
		ending := run.ending
		if !ending {
			run.auto.Store(true)
		}
		run.mu.Unlock()
		if !ending {
			e.publishExecState(execID)
			return nil
		}
		// 这一步刚好执行完、循环正在收尾：等收尾完成后以自动执行重新开始
		select {
		case <-run.done:
		case <-time.After(10 * time.Second):
			return newErr(409, "该执行正在收尾，请稍后再试")
		}
	}
	return e.start(execID, "", runAuto, operator)
}

// StopAuto 取消自动执行：正在执行的步骤照常完成，之后不再自动继续；倒计时中则立即停止。
func (e *Engine) StopAuto(execID string) error {
	run := e.activeRun(execID)
	if run == nil {
		return newErr(409, "当前没有在自动执行")
	}
	run.auto.Store(false)
	e.wakeAuto(run)
	e.publishExecState(execID)
	return nil
}

// SkipWait 自动执行的倒计时中，立即执行下一步。
func (e *Engine) SkipWait(execID string) error {
	run := e.activeRun(execID)
	if run == nil || !e.wakeAuto(run) {
		return newErr(409, "当前没有在倒计时")
	}
	return nil
}

// wakeAuto 打断正在进行的倒计时，没有倒计时返回 false。
func (e *Engine) wakeAuto(run *activeRun) bool {
	run.mu.Lock()
	w := run.wake
	run.mu.Unlock()
	if w == nil {
		return false
	}
	select {
	case w <- struct{}{}:
	default:
	}
	return true
}

// autoWait 倒计时 autoDelay 后执行下一步；返回 false 表示自动执行已取消或执行被中断。
func (e *Engine) autoWait(ctx context.Context, run *activeRun, execID, nextID string) bool {
	w := make(chan struct{}, 1)
	run.mu.Lock()
	run.autoUntil, run.autoNext, run.wake = time.Now().Add(autoDelay), nextID, w
	run.mu.Unlock()
	e.publishExecState(execID)
	defer func() {
		run.mu.Lock()
		run.autoUntil, run.autoNext, run.wake = time.Time{}, "", nil
		run.mu.Unlock()
		e.publishExecState(execID)
	}()
	t := time.NewTimer(autoDelay)
	defer t.Stop()
	select {
	case <-t.C:
	case <-w:
	case <-ctx.Done():
		return false
	}
	return run.auto.Load() && ctx.Err() == nil
}

func (e *Engine) start(execID, stepID string, mode runMode, operator string) error {
	if e.closed.Load() {
		return newErr(503, "服务正在关闭")
	}
	x, err := e.store.GetExecution(execID, true)
	if errors.Is(err, store.ErrNotFound) {
		return newErr(404, "执行记录不存在")
	}
	if err != nil {
		return err
	}
	if x.Closed {
		if x.Status == model.StatusSucceeded {
			return newErr(409, "本次执行的所有步骤都已完成")
		}
		return newErr(409, "执行已经结束，不能继续执行")
	}
	snap := x.Snapshot
	next := NextIndex(snap, e.latestRuns(execID))
	if next < 0 {
		return newErr(409, "所有步骤都已完成")
	}
	if stepID != "" && snap.Steps[next].ID != stepID {
		if snap.StepIndex(stepID) < 0 {
			return newErr(404, "步骤 %s 不存在", stepID)
		}
		return &Error{Code: 409, NextStepID: snap.Steps[next].ID,
			Message: fmt.Sprintf("只能按顺序执行：下一步是第 %d 步「%s」", next+1, snap.Steps[next].Name)}
	}
	settings := e.currentSettings()
	if err := e.checkSteps(snap, next, mode != runOne, settings); err != nil {
		return err
	}

	e.mu.Lock()
	if _, ok := e.runs[execID]; ok {
		e.mu.Unlock()
		return newErr(409, "该执行正在运行")
	}
	if other, ok := e.pipes[x.PipelineID]; ok {
		e.mu.Unlock()
		return &Error{Code: 409, Message: "同一流程的另一个执行正在运行", ExecutionID: other}
	}
	ctx, cancel := context.WithCancel(e.ctx)
	run := &activeRun{execID: execID, pipelineID: x.PipelineID, cancel: cancel, done: make(chan struct{})}
	run.auto.Store(mode == runAuto)
	e.runs[execID] = run
	e.pipes[x.PipelineID] = execID
	e.wg.Add(1)
	e.mu.Unlock()

	go e.loop(ctx, run, x, next, mode == runAll, operator, settings)
	return nil
}

// checkSteps 执行前校验：只执行一步时校验这一步；连续 / 自动执行时校验剩余的全部步骤，避免执行到一半才发现配置错误。
func (e *Engine) checkSteps(snap *model.Pipeline, next int, rest bool, settings model.Settings) error {
	ids := []string{snap.Steps[next].ID}
	if rest {
		ids = nil
		for i := next; i < len(snap.Steps); i++ {
			if snap.Steps[i].Enabled {
				ids = append(ids, snap.Steps[i].ID)
			}
		}
	}
	issues := check.Validate(snap, settings, check.Options{StepIDs: ids, LookupEnv: e.lookupEnv, LookPath: true, Server: snap.Server})
	if errs := check.Errors(issues); len(errs) > 0 {
		return &Error{Code: 422, Message: "执行前校验未通过：" + errs[0].Message, Issues: issues}
	}
	return nil
}

// Confirm 响应执行前确认。
func (e *Engine) Confirm(execID, stepID string, approve bool) error {
	e.mu.Lock()
	run := e.runs[execID]
	e.mu.Unlock()
	if run == nil {
		return newErr(409, "执行未在运行")
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	if run.waitStep != stepID || run.confirmCh == nil {
		return newErr(409, "该步骤不在等待确认状态")
	}
	run.confirmCh <- approve
	run.confirmCh = nil
	return nil
}

// Cancel 停止正在执行的步骤：终止本地进程树，向远程命令发送终止信号。
func (e *Engine) Cancel(execID string) error {
	e.mu.Lock()
	run := e.runs[execID]
	e.mu.Unlock()
	if run == nil {
		if _, err := e.store.GetExecution(execID, false); errors.Is(err, store.ErrNotFound) {
			return newErr(404, "执行记录不存在")
		}
		return newErr(409, "当前没有正在执行的步骤")
	}
	run.mu.Lock()
	counting := run.wake != nil
	run.mu.Unlock()
	if counting {
		// 倒计时中没有正在执行的步骤：停止即取消自动执行
		return e.StopAuto(execID)
	}
	run.cancelled.Store(true)
	run.cancel()
	return nil
}

// Shutdown 取消所有运行中的执行并等待退出。
func (e *Engine) Shutdown(timeout time.Duration) {
	e.closed.Store(true)
	e.stop()
	done := make(chan struct{})
	go func() { e.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(timeout):
		log.Printf("等待执行退出超时")
	}
	e.mu.Lock()
	sessions := e.sessions
	e.sessions = map[string]*actions.Session{}
	e.mu.Unlock()
	for _, s := range sessions {
		s.Close()
	}
}

func (e *Engine) nextAttempt(execID, stepID string) int {
	n, err := e.store.NextAttempt(execID, stepID)
	if err != nil || n < 1 {
		return 1
	}
	return n
}

func (e *Engine) recordNoRun(x *model.Execution, i int, status, reason string) {
	s := &x.Snapshot.Steps[i]
	now := time.Now()
	e.insertStep(&model.StepRun{
		ExecutionID: x.ID, StepID: s.ID, StepIndex: i, StepName: s.Name, Action: s.Action,
		Attempt: e.nextAttempt(x.ID, s.ID), Status: status, Error: reason, StartedAt: &now, EndedAt: &now,
	})
}

func (e *Engine) unmetRequires(execID string, snap *model.Pipeline, s *model.Step) []string {
	if len(s.Requires) == 0 {
		return nil
	}
	latest := e.latestRuns(execID)
	var missing []string
	for _, rid := range s.Requires {
		if r := latest[rid]; r != nil && r.Status == model.StatusSucceeded {
			continue
		}
		name := rid
		if j := snap.StepIndex(rid); j >= 0 {
			name = snap.Steps[j].Name
		}
		missing = append(missing, "「"+name+"」")
	}
	return missing
}

// target 读取步骤使用的服务器：地址取执行快照（执行过程中不会被改到别的机器），
// 已信任的主机公钥与登录凭据取服务器管理中的最新配置。
func (e *Engine) target(snap *model.Pipeline, settings model.Settings) (*actions.Target, error) {
	if snap.Server == nil {
		return nil, nil
	}
	live, err := e.store.GetServer(snap.Server.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("服务器「%s」已被删除", snap.Server.Name)
	}
	if err != nil {
		return nil, err
	}
	sec, err := e.store.GetServerSecrets(live.ID)
	if err != nil {
		return nil, err
	}
	srv := *snap.Server
	srv.AuthType, srv.KeyPath, srv.SudoMode = live.AuthType, live.KeyPath, live.SudoMode
	return &actions.Target{
		Server:     &srv,
		Secrets:    sec,
		HostKey:    live.HostKey,
		KnownHosts: KnownHostsFiles(settings),
		Timeout:    time.Duration(settings.SSHConnectTimeout) * time.Second,
	}, nil
}

// repoTarget 读取步骤选择的代码仓库：地址取执行快照，密码取代码仓库管理中的最新配置。
func (e *Engine) repoTarget(snap *model.Pipeline, act *actions.Action, s *model.Step) (*actions.RepoTarget, error) {
	if act == nil {
		return nil, nil
	}
	id := actions.RepoID(act, s)
	if id == "" {
		return nil, nil
	}
	r := snap.Repo(id)
	if r == nil {
		return nil, errors.New("执行快照中没有步骤选择的代码仓库，请结束本次执行后重新发布")
	}
	sec, err := e.store.GetRepoSecrets(id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, fmt.Errorf("代码仓库「%s」已被删除", r.Name)
	case err != nil:
		return nil, fmt.Errorf("读取代码仓库「%s」的密码失败：%v", r.Name, err)
	}
	if live, err := e.store.GetRepo(id); err == nil {
		// 登录方式与用户名、私钥路径随仓库配置更新（与服务器的处理一致），地址仍用快照
		repo := *r
		repo.AuthType, repo.Username, repo.KeyPath, repo.InsecureTLS = live.AuthType, live.Username, live.KeyPath, live.InsecureTLS
		r = &repo
	}
	return &actions.RepoTarget{Repo: r, Secrets: sec}, nil
}

// KnownHostsFiles 校验主机密钥时参考的 known_hosts 文件。
func KnownHostsFiles(s model.Settings) []string {
	files := sshx.DefaultKnownHosts()
	if kh := strings.TrimSpace(s.KnownHostsFile); kh != "" {
		files = append(files, render.ExpandHome(kh))
	}
	return files
}

func (e *Engine) loop(ctx context.Context, run *activeRun, x *model.Execution, idx int, continuous bool, operator string, settings model.Settings) {
	defer e.wg.Done()
	snap := x.Snapshot
	now := time.Now()
	x.Status = model.StatusRunning
	if x.StartedAt == nil {
		x.StartedAt = &now
	}
	x.EndedAt = nil
	x.FailedStepID, x.FailedStepName, x.Note = "", "", ""
	e.saveExec(x)

	res := actions.NewResolver(snap, render.Env{Settings: settings, ExecutionID: x.ID, ExecTime: x.CreatedAt, LookupEnv: e.lookupEnv,
		Server: snap.Server, WorkDir: x.WorkDir})
	target, targetErr := e.target(snap, settings)

	var failed *model.Step
	var note string
	ran := false
	for i := idx; i < len(snap.Steps); i++ {
		s := &snap.Steps[i]
		if !s.Enabled {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		if ran {
			// 一步已经执行完：只执行一步时到此为止；自动执行时倒计时后继续。
			// 判断与标记在同一把锁内，RunAuto 不会在这之后设置一个没人看的自动执行标记。
			run.mu.Lock()
			stop := !continuous && !run.auto.Load()
			run.ending = stop
			run.mu.Unlock()
			if stop {
				break
			}
			if run.auto.Load() && !e.autoWait(ctx, run, x.ID, s.ID) {
				break
			}
		}
		ran = true
		if missing := e.unmetRequires(x.ID, snap, s); len(missing) > 0 {
			e.recordNoRun(x, i, model.StatusFailed, "前置步骤未成功："+strings.Join(missing, "、")+"。需先在本次执行中成功完成这些步骤")
			failed = s
			break
		}
		confirmNote := ""
		if s.Confirm {
			ok := e.waitConfirm(ctx, run, x.ID, s.ID)
			if ctx.Err() != nil {
				break
			}
			if !ok {
				note = fmt.Sprintf("「%s」未确认，没有执行", s.Name)
				break
			}
			confirmNote = fmt.Sprintf("执行前确认：%s 已确认执行此步骤", operator)
		}
		st := e.runStep(ctx, run, x, res, i, confirmNote, target, targetErr)
		if st == model.StatusCancelled || ctx.Err() != nil {
			break
		}
		if st == model.StatusFailed && !s.ContinueOnError {
			failed = s
			break
		}
	}
	e.finish(ctx, run, x, failed, note)
}

func (e *Engine) finish(ctx context.Context, run *activeRun, x *model.Execution, failed *model.Step, note string) {
	now := time.Now()
	l := e.execLock(x.ID)
	l.Lock()
	latest := e.latestRuns(x.ID)
	switch {
	case run.cancelled.Load():
		x.Status = model.StatusCancelled
		x.Note = "已停止正在执行的步骤，可以重试该步骤，或结束本次执行"
	case ctx.Err() != nil:
		x.Status = model.StatusCancelled
		x.Note = "xxdeploy 正在关闭，步骤被中断"
	case failed != nil:
		x.Status = model.StatusFailed
		x.FailedStepID, x.FailedStepName = failed.ID, failed.Name
	case NextIndex(x.Snapshot, latest) < 0:
		x.Status = model.StatusSucceeded
		x.Closed = true
		x.EndedAt = &now
		defer e.dropSession(x.ID)
	default:
		x.Status = model.StatusPending
		x.Note = note
	}
	// 落库与解除运行锁在执行锁内完成：读取方不会看到中间态，新的运行也不会与收尾交错。
	if err := e.store.UpdateExecution(x); err != nil {
		log.Printf("保存执行 %s 失败: %v", x.ID, err)
	}
	e.mu.Lock()
	delete(e.runs, x.ID)
	if e.pipes[x.PipelineID] == x.ID {
		delete(e.pipes, x.PipelineID)
	}
	e.mu.Unlock()
	l.Unlock()
	run.cancel()
	e.publishExecState(x.ID)
	close(run.done)
}

func (e *Engine) waitConfirm(ctx context.Context, run *activeRun, execID, stepID string) bool {
	ch := make(chan bool, 1)
	run.mu.Lock()
	run.waitStep = stepID
	run.confirmCh = ch
	run.mu.Unlock()
	e.publishExecState(execID)
	defer func() {
		run.mu.Lock()
		run.waitStep = ""
		run.confirmCh = nil
		run.mu.Unlock()
		e.publishExecState(execID)
	}()
	select {
	case ok := <-ch:
		return ok
	case <-ctx.Done():
		return false
	}
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

func whereLabel(where, server string) string {
	switch where {
	case model.KindLocal:
		return "[本机]"
	case model.KindRemote:
		return "[" + server + "]"
	}
	return "[内置]"
}

// runStep 执行一个步骤的一次尝试，返回最终状态。
func (e *Engine) runStep(ctx context.Context, run *activeRun, x *model.Execution, res *render.Resolver, i int, confirmNote string, target *actions.Target, targetErr error) string {
	s := &x.Snapshot.Steps[i]
	act := actions.Get(s.Action)
	attempt := e.nextAttempt(x.ID, s.ID)
	start := time.Now()
	r := &model.StepRun{
		ExecutionID: x.ID, StepID: s.ID, StepIndex: i, StepName: s.Name, Action: s.Action,
		Attempt: attempt, Status: model.StatusRunning, StartedAt: &start, Location: "本机",
	}
	serverName := "服务器"
	if x.Snapshot.Server != nil {
		serverName = x.Snapshot.Server.Name
	}
	var keep []string
	for _, k := range x.Snapshot.Target.KeepList() {
		if real, _, err := res.Expand(k, render.ModeRaw); err == nil && strings.TrimSpace(real) != "" {
			keep = append(keep, strings.TrimSpace(real))
		}
	}
	var vals *actions.Values
	var resolveErr error
	if act != nil {
		if act.Remote() {
			r.Location = serverName
		}
		vals, resolveErr = actions.Resolve(act, s, res)
		var lines []string
		for _, c := range actions.Commands(act, vals, s, res, keep) {
			line := whereLabel(c.Where, serverName) + " " + c.Cmd
			if c.Note != "" {
				line += "    # " + c.Note
			}
			lines = append(lines, line)
		}
		r.Command = strings.Join(lines, "\n")
	}
	secrets := res.Secrets()
	if target != nil {
		secrets = append(secrets, target.Secrets.Password, target.Secrets.Passphrase, target.Secrets.SudoPassword)
	}
	repo, repoErr := e.repoTarget(x.Snapshot, act, s)
	if repo != nil {
		secrets = append(secrets, repo.Secrets.Password)
	}
	masker := render.NewMasker(secrets)
	r.LogFile = filepath.Join(x.LogDir, fmt.Sprintf("%02d-%s-%d.jsonl", i+1, unsafeName.ReplaceAllString(s.ID, "_"), attempt))
	lw, err := newLogWriter(r.LogFile, masker, func(l model.LogLine) {
		l.StepID, l.Attempt = s.ID, attempt
		e.hub.Publish(x.ID, "log", l)
	})
	if err != nil {
		end := time.Now()
		r.Status, r.Error, r.LogFile, r.EndedAt = model.StatusFailed, "无法创建日志文件："+err.Error(), "", &end
		e.insertStep(r)
		return r.Status
	}
	run.mu.Lock()
	run.stepID = s.ID
	run.mu.Unlock()
	e.insertStep(r)
	lw.Record(map[string]any{
		"k": "meta", "stepId": s.ID, "name": s.Name, "action": s.Action, "attempt": attempt,
		"command": r.Command, "startedAt": start,
	})
	if confirmNote != "" {
		lw.Sys("%s", confirmNote)
	}

	timeoutS := 0
	if act != nil {
		timeoutS = res.StepTimeout(s, act.Timeout)
	}
	finish := func(status string, result actions.Result) string {
		end := time.Now()
		r.Status, r.ExitCode, r.Error, r.Summary = status, result.ExitCode, result.Error, result.Summary
		r.EndedAt = &end
		r.DurationMs = end.Sub(start).Milliseconds()
		r.IgnoredFailure = status == model.StatusFailed && s.ContinueOnError
		switch status {
		case model.StatusSucceeded:
			if result.Summary != "" {
				lw.Emit(model.LogOK, "✔ "+result.Summary)
			}
		case model.StatusFailed, model.StatusCancelled:
			if result.Error != "" {
				lw.Emit(model.LogFail, "✘ "+result.Error)
			}
		}
		tail := fmt.Sprintf("步骤结束：%s，耗时 %s", statusText(status), fmtDuration(end.Sub(start)))
		if result.ExitCode != nil {
			tail = fmt.Sprintf("步骤结束：%s，退出码 %d，耗时 %s", statusText(status), *result.ExitCode, fmtDuration(end.Sub(start)))
		}
		if r.IgnoredFailure {
			tail += "（已设置失败后继续）"
		}
		lw.Sys("%s", tail)
		lw.Record(map[string]any{
			"k": "end", "status": status, "exitCode": result.ExitCode, "error": result.Error, "summary": result.Summary,
			"endedAt": end, "durationMs": r.DurationMs,
		})
		lw.Close()
		r.LineCount = lw.Lines()
		e.updateStep(r)
		return status
	}

	switch {
	case act == nil:
		return finish(model.StatusFailed, actions.Failed("未知的步骤操作 %q", s.Action))
	case resolveErr != nil:
		return finish(model.StatusFailed, actions.Failed("参数解析失败：%v", resolveErr))
	case act.Remote() && targetErr != nil:
		return finish(model.StatusFailed, actions.Failed("%v", targetErr))
	case act.Remote() && target == nil:
		return finish(model.StatusFailed, actions.Failed("流程没有选择目标服务器"))
	case repoErr != nil:
		return finish(model.StatusFailed, actions.Failed("%v", repoErr))
	}

	sctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutS)*time.Second)
	defer cancel()
	env := &actions.Env{
		Ctx: sctx, Step: s, Action: act, V: vals, Res: res, Log: lw, Target: target, Repo: repo, Keep: keep,
		ExecID: x.ID, ExecTime: x.CreatedAt,
		SetVersion: func(v string) {
			if x.Version == "" && v != "" {
				x.Version = v
				e.saveExec(x)
			}
		},
	}
	// 远程步骤都使用本次执行共享的 SSH 连接，勾选了「独立 SSH 会话」的远程命令除外；
	// 目录和环境变量只在共享会话的远程命令之间传递（见 actions.SharesState）。
	if act.Remote() && (act.ID != model.ActionCustomRemote || s.SharedSession) {
		var created bool
		env.Shared, created = e.session(x.ID)
		if created && actions.SharesState(s) && e.sharedStepRan(x, i) {
			env.Warn("之前的共享步骤留下的目录和环境变量已经丢失（xxdeploy 重启过），这一步从登录时的状态开始")
		}
	}
	result := func() (res actions.Result) {
		defer env.Close()
		defer func() {
			if p := recover(); p != nil {
				log.Printf("步骤 %s 执行异常: %v", s.ID, p)
				res = actions.Failed("内部错误：%v", p)
			}
		}()
		return act.Run(env)
	}()
	switch {
	case ctx.Err() != nil:
		result.Error = "已停止：本地进程树已终止，远程命令已收到终止信号"
		return finish(model.StatusCancelled, result)
	case errors.Is(sctx.Err(), context.DeadlineExceeded):
		result.Error = fmt.Sprintf("超时（%d 秒），已终止该步骤。可在步骤设置中调大超时时间后重试", timeoutS)
		return finish(model.StatusFailed, result)
	case result.OK:
		return finish(model.StatusSucceeded, result)
	}
	return finish(model.StatusFailed, result)
}

func statusText(s string) string {
	switch s {
	case model.StatusSucceeded:
		return "成功"
	case model.StatusFailed:
		return "失败"
	case model.StatusCancelled:
		return "已停止"
	case model.StatusSkipped:
		return "已跳过"
	case model.StatusRunning:
		return "执行中"
	}
	return "等待"
}

func fmtDuration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
}
