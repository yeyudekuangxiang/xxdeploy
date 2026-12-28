// 与 Go 后端 internal/model、internal/actions 对应的类型定义。

export type RunStatus = 'pending' | 'running' | 'succeeded' | 'failed' | 'cancelled' | 'skipped'
export type VarSource = 'plain' | 'env' | 'credential'
export type AuthType = 'password' | 'key' | 'agent'
/** sudo 需要密码时：'' 只用免密 sudo；login 自动输入登录密码；custom 自动输入单独的 sudo 密码 */
export type SudoMode = '' | 'login' | 'custom'
export type Kind = 'local' | 'remote'
export type LogKind = 'out' | 'err' | 'sys' | 'info' | 'ok' | 'warn' | 'fail'

export interface Server {
  id: string
  name: string
  host: string
  port: number
  user: string
  authType: AuthType
  keyPath: string
  description: string
  hostKey: string
  hostKeyFingerprint: string
  hasPassword: boolean
  hasKeyContent: boolean
  hasPassphrase: boolean
  sudoMode?: SudoMode
  hasSudoPassword?: boolean
  createdAt?: string
  updatedAt?: string
  usedBy?: string[]
}

export interface ServerInput {
  id?: string
  name: string
  host: string
  port: number
  user: string
  authType: AuthType
  keySource: 'path' | 'content'
  keyPath: string
  description: string
  password: string
  keyContent: string
  passphrase: string
  hostKey?: string
  sudoMode: SudoMode
  /** 单独的 sudo 密码，留空表示不修改 */
  sudoPassword: string
}

export interface HostKeyInfo {
  status: 'trusted' | 'unknown' | 'mismatch'
  fingerprint: string
  keyType: string
  key: string
  expected?: string
  source?: string
}

export interface ServerTest {
  ok: boolean
  message: string
  hostKey?: HostKeyInfo
  results: CheckResult[]
}

export type RepoType = 'svn' | 'git'
export type RepoAuth = 'none' | 'password' | 'key'

export interface Repository {
  id: string
  name: string
  type: RepoType
  url: string
  branch: string
  authType: RepoAuth
  username: string
  keyPath: string
  insecureTls: boolean
  description: string
  hasPassword: boolean
  createdAt?: string
  updatedAt?: string
  usedBy?: string[]
  cached?: boolean
}

export interface RepoInput {
  id?: string
  name: string
  type: RepoType
  url: string
  branch: string
  authType: RepoAuth
  username: string
  password: string
  keyPath: string
  insecureTls: boolean
  description: string
}

export interface RepoInfo {
  ok: boolean
  message: string
  details: string[]
  branches: string[]
  tags: string[]
  defaultBranch: string
}

export interface ProjectFile {
  path: string
  kind: 'web' | 'worker' | 'exe' | 'lib' | 'test' | 'sln'
  frameworks: string[]
}

export interface ToolInfo {
  name: string
  found: boolean
  path: string
  version: string
  hint: string
}

/** 流程的目标服务器。应用目录、服务名、保留文件在各步骤的参数中设置。 */
export interface Target {
  serverId: string
}

export interface Variable {
  name: string
  value: string
  source: VarSource
  secret: boolean
  description: string
}

export interface Step {
  id: string
  name: string
  action: string
  params: Record<string, string>
  enabled: boolean
  description?: string
  /** 步骤产生的变量名（如 WorkProject），后续步骤可直接选择 */
  output?: string
  timeoutSec: number
  /**
   * 远程步骤：是否使用本次发布共享的 SSH 连接（「独立 SSH 会话」即为 false），用 usesSharedSSH 读取。
   * 不设置时远程命令为独立（旧步骤；新建时设为 true），预置的远程操作为共享。
   * 共享的远程命令之间还继承目录和 export 的环境变量，预置操作不继承。
   */
  sharedSession?: boolean
  continueOnError: boolean
  confirm: boolean
  requires?: string[]
  successCodes?: number[]
  versionPattern?: string
}

export interface Pipeline {
  id: string
  name: string
  description: string
  enabled: boolean
  target: Target
  variables: Variable[]
  steps: Step[]
  createdAt?: string
  updatedAt?: string
  server?: Server | null
  repos?: Repository[]
}

export type ParamType = 'text' | 'path' | 'textarea' | 'select' | 'bool' | 'number' | 'secret' | 'repo'
export type OutputKind = 'source' | 'publish' | 'package' | 'remoteFile' | 'remoteDir'

export interface ActionOutput {
  name: string
  label: string
  kind: OutputKind
  remote?: boolean
  param?: string
  path?: string
  ext?: string
}

export interface ActionParam {
  key: string
  label: string
  type: ParamType
  default: string
  required: boolean
  options?: { value: string; label: string }[]
  allowCreate?: boolean
  placeholder?: string
  help?: string
  advanced?: boolean
  remote?: boolean
  shell?: boolean
  min?: number
  max?: number
  /** 可从前面步骤产生的这类变量中选择 */
  accept?: OutputKind
  repoType?: RepoType
  /** 新建步骤时沿用前面步骤中同名参数的值（如服务名、应用目录） */
  inherit?: boolean
}

export interface ActionDef {
  id: string
  tool: string
  name: string
  title: string
  kind: Kind
  summary: string
  behavior: string[]
  params: ActionParam[]
  timeout: number
  confirm: boolean
  custom: boolean
  output?: ActionOutput
  hidden?: boolean
}

export interface ActionTool {
  id: string
  label: string
  actions: ActionDef[]
}

export interface ExecBrief {
  id: string
  status: RunStatus
  version: string
  createdAt: string
  doneSteps: number
  totalSteps: number
}

export interface PipelineSummary {
  id: string
  name: string
  description: string
  enabled: boolean
  target: Target
  server: Server | null
  stepCount: number
  enabledStepCount: number
  createdAt: string
  updatedAt: string
  lastExecution: ExecBrief | null
  openExecution: ExecBrief | null
  runningExecutionId: string
}

export interface Template {
  id: string
  name: string
  description: string
  pipeline: Pipeline
}

export interface Execution {
  id: string
  pipelineId: string
  pipelineName: string
  status: RunStatus
  closed: boolean
  version: string
  triggeredBy: string
  note: string
  failedStepId: string
  failedStepName: string
  createdAt: string
  startedAt: string | null
  endedAt: string | null
  workDir: string
  active: boolean
  waitingStepId: string
  nextStepId: string
  doneSteps: number
  totalSteps: number
  /** 自动执行中：每步成功后倒计时再执行下一步 */
  auto: boolean
  /** 自动执行倒计时的截止时间（两步之间），没有倒计时为 null */
  autoNextAt: string | null
  /** 倒计时结束后要执行的步骤 */
  autoNextStepId: string
}

export interface StepRun {
  id: number
  executionId: string
  stepId: string
  stepIndex: number
  stepName: string
  action: string
  location: string
  attempt: number
  status: RunStatus
  command: string
  remoteCommand: string
  exitCode: number | null
  error: string
  summary: string
  ignoredFailure: boolean
  startedAt: string | null
  endedAt: string | null
  durationMs: number
  lineCount: number
}

export interface ExecutionDetail {
  execution: Execution
  pipeline: Pipeline
  runs: StepRun[]
}

export interface LogLine {
  stepId?: string
  attempt?: number
  n: number
  t: string
  s: LogKind
  m: string
}

export interface LogPage {
  lines: LogLine[]
  next: number
  hasMore: boolean
}

export interface Issue {
  level: 'error' | 'warning'
  stepId?: string
  field?: string
  message: string
}

export interface CheckResult {
  name: string
  status: 'ok' | 'warn' | 'fail' | 'skip'
  detail: string
}

export interface PlanCmd {
  where: 'local' | 'remote' | 'builtin'
  cmd: string
  note?: string
}

export interface DryRunItem {
  stepId: string
  name: string
  action: string
  actionLabel: string
  kind: Kind
  location: string
  enabled: boolean
  confirm: boolean
  commands: PlanCmd[]
  timeoutSec: number
  error: string
}

export interface Credential {
  name: string
  type: 'secret'
  envVar: string
  description: string
}

export interface Settings {
  listenAddr: string
  logDir: string
  sshConnectTimeout: number
  defaultTimeoutSec: number
  knownHostsFile: string
  operatorName: string
  credentials: Credential[]
  workRoot: string
  keepWorkDirs: number | null
}

export interface CredentialStatus {
  name: string
  ready: boolean
  detail: string
}

export interface SettingsResponse {
  settings: Settings
  credentials: CredentialStatus[]
  info: {
    dataDir: string
    defaultLogDir: string
    effectiveLogDir: string
    defaultWorkRoot: string
    effectiveWorkRoot: string
    keepWorkDirs: number
    listenAddr: string
    version: string
    operator: string
    /** 桌面版：监听地址自动选择，设置中的监听地址只对浏览器版生效 */
    desktop: boolean
    restartRequired: boolean
  }
}
