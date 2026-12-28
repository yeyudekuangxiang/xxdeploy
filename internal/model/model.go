// Package model 定义发布编排器的核心实体与状态常量。
package model

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 步骤位置。
const (
	KindLocal  = "local"  // 在本机执行
	KindRemote = "remote" // 在目标服务器执行
)

// 旧版（v0.1）步骤类型，仅用于读取旧数据时转换。
const (
	legacyLocal = "local"
	legacySCP   = "scp"
	legacySSH   = "ssh"
)

// 自定义步骤与上传步骤的操作 ID（旧数据转换时使用，其余操作定义在 actions 包）。
const (
	ActionCustomLocal  = "custom.local"
	ActionCustomRemote = "custom.remote"
	ActionUpload       = "upload.file"
)

// 执行与步骤状态。
const (
	StatusPending   = "pending"
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
	StatusSkipped   = "skipped"
)

// 变量来源。
const (
	SourcePlain      = "plain"      // 明文值
	SourceEnv        = "env"        // value 为环境变量名
	SourceCredential = "credential" // value 为凭据引用名
)

// 凭据类型。
const (
	CredSSHKey = "ssh_key" // 旧版：SSH 私钥（已迁移到服务器管理）
	CredSecret = "secret"  // 通过环境变量提供的密文
)

// 服务器登录方式。
const (
	AuthPassword = "password" // 账号密码
	AuthKey      = "key"      // 私钥（文件或粘贴内容）
	AuthAgent    = "agent"    // 本机 ssh-agent 或 ~/.ssh 默认密钥
)

// sudo 方式：服务器上的 sudo 需要密码时，是否由 xxdeploy 自动输入。
const (
	SudoNoPassword = ""       // 只用免密 sudo（sudo -n），需要服务器上配置 sudoers 的 NOPASSWD
	SudoLogin      = "login"  // 自动输入登录密码（仅账号密码登录）
	SudoCustom     = "custom" // 自动输入单独保存的 sudo 密码
)

// Server 目标服务器（在“服务器”页面统一管理，流程中只引用 ID）。
type Server struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	User        string `json:"user"`
	AuthType    string `json:"authType"`
	KeyPath     string `json:"keyPath"`
	Description string `json:"description"`
	// SudoMode sudo 需要密码时的处理方式（SudoNoPassword / SudoLogin / SudoCustom）。
	SudoMode string `json:"sudoMode"`
	// HostKey 已信任的主机公钥（authorized_keys 格式）；为空时按系统 known_hosts 校验。
	HostKey            string    `json:"hostKey"`
	HostKeyFingerprint string    `json:"hostKeyFingerprint"`
	CreatedAt          time.Time `json:"createdAt"`
	UpdatedAt          time.Time `json:"updatedAt"`

	// 只读：是否已保存对应的敏感信息（内容本身从不返回）。
	HasPassword     bool `json:"hasPassword"`
	HasKeyContent   bool `json:"hasKeyContent"`
	HasPassphrase   bool `json:"hasPassphrase"`
	HasSudoPassword bool `json:"hasSudoPassword"`
}

// SudoPassword sudo 需要密码时自动输入的密码；为空表示只用免密 sudo。
func (s *Server) SudoPassword(sec ServerSecrets) string {
	if s == nil {
		return ""
	}
	switch s.SudoMode {
	case SudoLogin:
		if s.AuthType == AuthPassword {
			return sec.Password
		}
	case SudoCustom:
		return sec.SudoPassword
	}
	return ""
}

// Address 返回 user@host:port 形式的地址。
func (s *Server) Address() string {
	if s == nil {
		return ""
	}
	addr := s.Host
	if s.User != "" {
		addr = s.User + "@" + addr
	}
	if s.Port != 0 && s.Port != 22 {
		addr += ":" + strconv.Itoa(s.Port)
	}
	return addr
}

// Label 返回“名称（地址）”。
func (s *Server) Label() string {
	if s == nil {
		return ""
	}
	if s.Name == "" || s.Name == s.Host {
		return s.Address()
	}
	return s.Name + "（" + s.Address() + "）"
}

// ServerSecrets 服务器的敏感信息，加密保存在本地。
type ServerSecrets struct {
	Password     string `json:"password,omitempty"`
	KeyContent   string `json:"keyContent,omitempty"`
	Passphrase   string `json:"passphrase,omitempty"`
	SudoPassword string `json:"sudoPassword,omitempty"` // SudoCustom 时使用
}

// 代码仓库类型。
const (
	RepoSVN = "svn"
	RepoGit = "git"
)

// 代码仓库登录方式（AuthPassword、AuthKey 与服务器共用）。
const (
	RepoAuthNone = "none" // 不需要认证，或使用本机已有的凭据（svn 缓存、git 凭据管理器、ssh-agent）
)

// Repository 代码仓库（在“代码仓库”页面统一管理，拉取代码步骤中只引用 ID）。
type Repository struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"` // svn | git
	URL  string `json:"url"`
	// Branch Git 默认分支（拉取步骤未指定时使用）；为空时使用远程仓库的默认分支。
	Branch   string `json:"branch"`
	AuthType string `json:"authType"` // none | password | key（仅 Git SSH）
	Username string `json:"username"`
	KeyPath  string `json:"keyPath"`
	// InsecureTLS 忽略 HTTPS 证书错误（内网自签名证书）。
	InsecureTLS bool      `json:"insecureTls"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`

	// 只读：是否已保存密码（内容本身从不返回）。
	HasPassword bool `json:"hasPassword"`
}

// TypeLabel 仓库类型的展示名称。
func (r *Repository) TypeLabel() string {
	if r.Type == RepoGit {
		return "Git"
	}
	return "SVN"
}

// RepoSecrets 代码仓库的敏感信息，加密保存在本地。
type RepoSecrets struct {
	Password string `json:"password,omitempty"`
}

// Pipeline 发布流程。
type Pipeline struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Enabled     bool       `json:"enabled"`
	Target      Target     `json:"target"`
	Variables   []Variable `json:"variables"`
	Steps       []Step     `json:"steps"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`

	// Server 创建执行时记录的服务器信息快照（不含敏感信息），仅出现在执行快照中。
	Server *Server `json:"server,omitempty"`
	// Repos 步骤引用的代码仓库（不含敏感信息）：执行快照中记录，校验、试运行时临时附加，不随流程保存。
	Repos []Repository `json:"repos,omitempty"`
}

// Repo 按 ID 查找附加的代码仓库。
func (p *Pipeline) Repo(id string) *Repository {
	for i := range p.Repos {
		if p.Repos[i].ID == id {
			return &p.Repos[i]
		}
	}
	return nil
}

// Target 流程的目标服务器。应用目录、服务名、保留文件在各步骤的参数中设置。
type Target struct {
	ServerID string `json:"serverId"`

	// 旧版字段（1.0.3 及以前在流程中配置），读取时由 migrateTarget 移到流程变量和步骤参数。
	AppDir      string `json:"appDir,omitempty"`
	ServiceName string `json:"serviceName,omitempty"`
	Keep        string `json:"keep,omitempty"`

	// 旧版字段（v0.1 直接在流程中配置主机），读取后迁移到服务器管理。
	Host   string `json:"host,omitempty"`
	Port   int    `json:"port,omitempty"`
	User   string `json:"user,omitempty"`
	KeyRef string `json:"keyRef,omitempty"`
}

// Variable 流程变量。
type Variable struct {
	Name        string `json:"name"`
	Value       string `json:"value"`
	Source      string `json:"source"`
	Secret      bool   `json:"secret"`
	Description string `json:"description"`
}

// EnvVar 旧版本地命令附加的环境变量。
type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Step 流程步骤：选择一个预置操作（Action）并填写参数。
type Step struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Action      string            `json:"action"`
	Params      map[string]string `json:"params"`
	Enabled     bool              `json:"enabled"`
	Description string            `json:"description,omitempty"`
	// Output 步骤产生的变量名（如 WorkProject、PublishDir），后续步骤可直接选择；为空表示不产生变量。
	Output string `json:"output,omitempty"`

	TimeoutSec      int      `json:"timeoutSec"`
	ContinueOnError bool     `json:"continueOnError"`
	Confirm         bool     `json:"confirm"`
	Requires        []string `json:"requires,omitempty"`
	// SharedSession 远程步骤是否使用本次执行共享的 SSH 连接（页面上勾选「独立 SSH 会话」即为 false），见 UsesSharedSSH。
	// 不设置时：远程命令为独立（1.0.1 及以前创建的步骤；页面上新建时设为 true），预置的远程操作为共享。
	SharedSession *bool `json:"sharedSession,omitempty"`
	// 仅自定义命令使用：成功退出码、版本提取正则。
	SuccessCodes   []int  `json:"successCodes,omitempty"`
	VersionPattern string `json:"versionPattern,omitempty"`

	// 旧版字段（v0.1），读取后转换为 Action + Params。
	Type          string   `json:"type,omitempty"`
	FileName      string   `json:"fileName,omitempty"`
	Args          string   `json:"args,omitempty"`
	WorkDir       string   `json:"workDir,omitempty"`
	Env           []EnvVar `json:"env,omitempty"`
	LocalPath     string   `json:"localPath,omitempty"`
	RemotePath    string   `json:"remotePath,omitempty"`
	Command       string   `json:"command,omitempty"`
	RemoteTimeout bool     `json:"remoteTimeout,omitempty"`
}

// Param 读取步骤参数。
func (s *Step) Param(key string) string { return s.Params[key] }

// UsesSharedSSH 远程步骤是否使用本次执行共享的 SSH 连接：设置了 SharedSession 时按设置，
// 否则远程命令为独立（保持 1.0.1 及以前的行为），预置的远程操作为共享。只对远程步骤有意义。
func (s *Step) UsesSharedSSH() bool {
	if s.SharedSession != nil {
		return *s.SharedSession
	}
	return s.Action != ActionCustomRemote
}

// OKCodes 返回视为成功的退出码，默认 [0]。
func (s *Step) OKCodes() []int {
	if len(s.SuccessCodes) == 0 {
		return []int{0}
	}
	return s.SuccessCodes
}

// IsOK 判断退出码是否视为成功。
func (s *Step) IsOK(code int) bool {
	for _, c := range s.OKCodes() {
		if c == code {
			return true
		}
	}
	return false
}

// convertLegacy 把 v0.1 的步骤字段转换为操作与参数。
func (s *Step) convertLegacy() {
	if s.Action != "" || s.Type == "" {
		return
	}
	switch s.Type {
	case legacyLocal:
		s.Action = ActionCustomLocal
		var env []string
		for _, e := range s.Env {
			if strings.TrimSpace(e.Name) != "" {
				env = append(env, strings.TrimSpace(e.Name)+"="+e.Value)
			}
		}
		s.Params = map[string]string{"file": s.FileName, "args": s.Args, "workDir": s.WorkDir, "env": strings.Join(env, "\n")}
	case legacySSH:
		s.Action = ActionCustomRemote
		s.Params = map[string]string{"command": s.Command, "workDir": s.WorkDir, "remoteTimeout": strconv.FormatBool(s.RemoteTimeout)}
	case legacySCP:
		s.Action = ActionUpload
		s.Params = map[string]string{"local": s.LocalPath, "remote": s.RemotePath, "mkdir": "false", "verify": "false"}
	default:
		s.Action = s.Type
	}
	s.Type, s.FileName, s.Args, s.WorkDir, s.Env = "", "", "", "", nil
	s.LocalPath, s.RemotePath, s.Command, s.RemoteTimeout = "", "", "", false
}

// StepIndex 返回步骤下标，不存在返回 -1。
func (p *Pipeline) StepIndex(id string) int {
	for i := range p.Steps {
		if p.Steps[i].ID == id {
			return i
		}
	}
	return -1
}

// HasLegacyTarget 是否仍使用旧版的主机字段（需要迁移到服务器管理）。
func (p *Pipeline) HasLegacyTarget() bool {
	return p.Target.ServerID == "" && strings.TrimSpace(p.Target.Host) != ""
}

// Normalize 补齐默认值，保证切片非 nil、步骤 ID 存在，并转换旧版步骤。
func (p *Pipeline) Normalize() {
	if p.Variables == nil {
		p.Variables = []Variable{}
	}
	if p.Steps == nil {
		p.Steps = []Step{}
	}
	for i := range p.Variables {
		v := &p.Variables[i]
		v.Name = strings.TrimSpace(v.Name)
		if v.Source == "" {
			v.Source = SourcePlain
		}
	}
	for i := range p.Steps {
		s := &p.Steps[i]
		s.convertLegacy()
		if strings.TrimSpace(s.ID) == "" {
			s.ID = NewID("s")
		}
		if s.Params == nil {
			s.Params = map[string]string{}
		}
	}
	p.migrateTarget()
}

// legacyTargetRef 1.0.3 及以前的内置变量 {{Target.AppDir}}、{{Target.ServiceName}}（可带过滤器，如 {{Target.AppDir|raw}}）。
var legacyTargetRef = regexp.MustCompile(`\{\{\s*Target\.(AppDir|ServiceName)\s*(?:\|\s*([A-Za-z]+)\s*)?\}\}`)

// plainRef 整个值只是一个变量引用，如 {{AppDir}}。
var plainRef = regexp.MustCompile(`^\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}$`)

// migrateTarget 把 1.0.3 及以前流程级的应用目录、服务名、保留文件移到流程变量和步骤参数（1.0.4 起在步骤中设置）：
//   - 应用目录、服务名改为流程变量 AppDir、ServiceName（重名时加序号），{{Target.AppDir}} 等引用改为引用这些变量。
//     只改变量名、不把值直接写进步骤：远程命令中的变量会按 shell 规则转义，本地命令的参数先切分再替换变量，
//     直接写入值可能改变命令的含义（例如值中含有空格）；
//   - 保留文件写入「解压到暂存目录」步骤；「覆盖到应用目录」原来检查流程中的服务是否已停止，改为检查本步骤的服务名。
//
// 结果与原来完全相同；没有旧字段、也没有旧引用时什么都不做，可以重复调用。
func (p *Pipeline) migrateTarget() {
	t := &p.Target
	used := map[string]bool{}
	scan := func(s string) {
		for _, m := range legacyTargetRef.FindAllStringSubmatch(s, -1) {
			used[m[1]] = true
		}
	}
	for _, s := range p.Steps {
		for _, v := range s.Params {
			scan(v)
		}
	}
	for _, v := range p.Variables {
		scan(v.Value)
	}
	scan(t.AppDir)
	scan(t.ServiceName)
	if t.AppDir == "" && t.ServiceName == "" && strings.TrimSpace(t.Keep) == "" && len(used) == 0 {
		return
	}

	taken := map[string]bool{}
	for _, v := range p.Variables {
		taken[strings.ToLower(v.Name)] = true
	}
	for _, s := range p.Steps {
		if s.Output != "" {
			taken[strings.ToLower(s.Output)] = true
		}
	}
	// 每个旧字段对应的变量名：字段值本身就是对某个变量的引用时直接用那个变量，否则新建变量
	names := map[string]string{}
	var added []Variable
	for _, f := range []struct{ field, value, desc string }{
		{"AppDir", t.AppDir, "应用目录（由流程中原来的「应用目录」迁移而来）"},
		{"ServiceName", t.ServiceName, "服务名（由流程中原来的「服务名」迁移而来）"},
	} {
		if f.value == "" && !used[f.field] {
			continue
		}
		if m := plainRef.FindStringSubmatch(f.value); m != nil && taken[strings.ToLower(m[1])] {
			names[f.field] = m[1]
			continue
		}
		name := f.field
		for n := 2; taken[strings.ToLower(name)]; n++ {
			name = fmt.Sprintf("%s%d", f.field, n)
		}
		taken[strings.ToLower(name)] = true
		names[f.field] = name
		added = append(added, Variable{Name: name, Value: f.value, Source: SourcePlain, Description: f.desc})
	}
	rename := func(s string) string {
		return legacyTargetRef.ReplaceAllStringFunc(s, func(ref string) string {
			m := legacyTargetRef.FindStringSubmatch(ref)
			if m[2] != "" {
				return "{{" + names[m[1]] + "|" + m[2] + "}}"
			}
			return "{{" + names[m[1]] + "}}"
		})
	}
	for i := range added {
		added[i].Value = rename(added[i].Value)
	}
	for i := range p.Variables {
		if v := &p.Variables[i]; v.Source == SourcePlain {
			v.Value = rename(v.Value)
		}
	}
	for i := range p.Steps {
		s := &p.Steps[i]
		for k, v := range s.Params {
			s.Params[k] = rename(v)
		}
		switch s.Action {
		case "remote.extract":
			if strings.TrimSpace(s.Params["keep"]) == "" && strings.TrimSpace(t.Keep) != "" {
				s.Params["keep"] = t.Keep
			}
		case "remote.deploy":
			if strings.TrimSpace(s.Params["service"]) == "" && t.ServiceName != "" {
				s.Params["service"] = "{{" + names["ServiceName"] + "}}"
			}
		}
	}
	p.Variables = append(p.Variables, added...)
	t.AppDir, t.ServiceName, t.Keep = "", "", ""
}

// Clone 深拷贝流程。
func (p *Pipeline) Clone() *Pipeline {
	c := *p
	c.Variables = append([]Variable(nil), p.Variables...)
	c.Steps = make([]Step, len(p.Steps))
	for i, s := range p.Steps {
		params := make(map[string]string, len(s.Params))
		for k, v := range s.Params {
			params[k] = v
		}
		s.Params = params
		s.Env = append([]EnvVar(nil), s.Env...)
		s.SuccessCodes = append([]int(nil), s.SuccessCodes...)
		s.Requires = append([]string(nil), s.Requires...)
		c.Steps[i] = s
	}
	if p.Server != nil {
		srv := *p.Server
		c.Server = &srv
	}
	c.Repos = append([]Repository(nil), p.Repos...)
	return &c
}

// Execution 一次流程执行。
type Execution struct {
	ID             string     `json:"id"`
	PipelineID     string     `json:"pipelineId"`
	PipelineName   string     `json:"pipelineName"`
	Status         string     `json:"status"`
	Closed         bool       `json:"closed"`
	Version        string     `json:"version"`
	TriggeredBy    string     `json:"triggeredBy"`
	Note           string     `json:"note"`
	FailedStepID   string     `json:"failedStepId"`
	FailedStepName string     `json:"failedStepName"`
	CreatedAt      time.Time  `json:"createdAt"`
	StartedAt      *time.Time `json:"startedAt"`
	EndedAt        *time.Time `json:"endedAt"`
	// WorkDir 本次执行的本机工作目录（拉取的代码、发布输出、包文件都在这里，每次执行独立）。
	WorkDir  string    `json:"workDir"`
	LogDir   string    `json:"-"`
	Snapshot *Pipeline `json:"-"`

	// 运行时字段（不落库）
	Active        bool   `json:"active"`
	WaitingStepID string `json:"waitingStepId"`
	NextStepID    string `json:"nextStepId"`
	DoneSteps     int    `json:"doneSteps"`
	TotalSteps    int    `json:"totalSteps"`
	// Auto 正在自动执行；AutoNextAt 不为空时处于两步之间的倒计时，到时执行 AutoNextStepID。
	Auto           bool       `json:"auto"`
	AutoNextAt     *time.Time `json:"autoNextAt"`
	AutoNextStepID string     `json:"autoNextStepId"`
}

// StepRun 步骤的一次执行尝试。
type StepRun struct {
	ID             int64      `json:"id"`
	ExecutionID    string     `json:"executionId"`
	StepID         string     `json:"stepId"`
	StepIndex      int        `json:"stepIndex"`
	StepName       string     `json:"stepName"`
	Action         string     `json:"action"`
	Location       string     `json:"location"`
	Attempt        int        `json:"attempt"`
	Status         string     `json:"status"`
	Command        string     `json:"command"`
	RemoteCommand  string     `json:"remoteCommand"`
	ExitCode       *int       `json:"exitCode"`
	Error          string     `json:"error"`
	Summary        string     `json:"summary"`
	IgnoredFailure bool       `json:"ignoredFailure"`
	StartedAt      *time.Time `json:"startedAt"`
	EndedAt        *time.Time `json:"endedAt"`
	DurationMs     int64      `json:"durationMs"`
	LineCount      int        `json:"lineCount"`
	LogFile        string     `json:"-"`
}

// 日志行类型。
const (
	LogOut  = "out"  // 进程标准输出
	LogErr  = "err"  // 进程标准错误
	LogSys  = "sys"  // 执行的命令与系统信息
	LogInfo = "info" // 步骤说明（准备、开始、进度）
	LogOK   = "ok"   // 成功结论
	LogWarn = "warn" // 警告
	LogFail = "fail" // 失败原因
)

// LogLine 一行日志。
type LogLine struct {
	StepID  string    `json:"stepId,omitempty"`
	Attempt int       `json:"attempt,omitempty"`
	N       int       `json:"n"`
	T       time.Time `json:"t"`
	S       string    `json:"s"`
	M       string    `json:"m"`
}

// Credential 凭据引用：只保存环境变量名，不保存密码。
type Credential struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	KeyPath     string `json:"keyPath,omitempty"`
	EnvVar      string `json:"envVar"`
	Description string `json:"description"`
}

// Settings 全局设置。
type Settings struct {
	ListenAddr        string       `json:"listenAddr"`
	LogDir            string       `json:"logDir"`
	SSHConnectTimeout int          `json:"sshConnectTimeout"`
	DefaultTimeoutSec int          `json:"defaultTimeoutSec"`
	KnownHostsFile    string       `json:"knownHostsFile"`
	OperatorName      string       `json:"operatorName"`
	Credentials       []Credential `json:"credentials"`
	// WorkRoot 本机工作根目录：每次执行在其下建立 <执行ID> 目录，代码仓库缓存在 .repos 下。为空时使用数据目录下的 work。
	WorkRoot string `json:"workRoot"`
	// KeepWorkDirs 每个流程保留最近几次执行的工作目录（更早的自动删除）；0 表示不自动删除。
	KeepWorkDirs *int `json:"keepWorkDirs"`
}

// DefaultKeepWorkDirs 默认保留的执行工作目录数量。
const DefaultKeepWorkDirs = 5

// KeepWork 返回保留的执行工作目录数量。
func (s Settings) KeepWork() int {
	if s.KeepWorkDirs == nil {
		return DefaultKeepWorkDirs
	}
	return *s.KeepWorkDirs
}

// DefaultListenAddr 默认监听地址。
const DefaultListenAddr = "127.0.0.1:5080"

// WithDefaults 返回补齐默认值后的设置。
func (s Settings) WithDefaults() Settings {
	if s.ListenAddr == "" {
		s.ListenAddr = DefaultListenAddr
	}
	if s.SSHConnectTimeout <= 0 {
		s.SSHConnectTimeout = 10
	}
	if s.DefaultTimeoutSec <= 0 {
		s.DefaultTimeoutSec = 600
	}
	if s.Credentials == nil {
		s.Credentials = []Credential{}
	}
	return s
}

// FindCredential 按名称查找凭据。
func (s Settings) FindCredential(name string) *Credential {
	for i := range s.Credentials {
		if s.Credentials[i].Name == name {
			return &s.Credentials[i]
		}
	}
	return nil
}

// Issue 校验问题。
type Issue struct {
	Level   string `json:"level"` // error | warning
	StepID  string `json:"stepId,omitempty"`
	Field   string `json:"field,omitempty"`
	Message string `json:"message"`
}

// CheckResult 预检结果项。
type CheckResult struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok | warn | fail | skip
	Detail string `json:"detail"`
}

// Lines 按行切分并去掉空行与 # 注释。
func Lines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(strings.TrimSuffix(l, "\r"))
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		out = append(out, l)
	}
	return out
}

// NewID 生成带前缀的随机 ID。
func NewID(prefix string) string {
	return prefix + "_" + randHex(6)
}

// NewExecutionID 生成按时间可排序的执行 ID，也用作日志目录名和工作目录名。
func NewExecutionID(t time.Time) string {
	return fmt.Sprintf("%s-%s", t.Format("20060102-150405"), randHex(2))
}

// IsExecutionID 判断名称是否符合执行 ID 格式（清理工作目录时只删除这种名称的目录）。
func IsExecutionID(s string) bool {
	if len(s) != 20 || s[8] != '-' || s[15] != '-' {
		return false
	}
	for i, c := range s {
		if i == 8 || i == 15 {
			continue
		}
		if !(c >= '0' && c <= '9' || i > 15 && c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// IsTerminal 判断执行状态是否为终态。
func IsTerminal(status string) bool {
	return status == StatusSucceeded || status == StatusFailed || status == StatusCancelled
}
