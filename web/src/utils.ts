import type { ActionDef, ActionTool, AuthType, LogKind, OutputKind, Pipeline, RepoAuth, Repository, RunStatus, Server, Step, SudoMode, Variable } from './types'

type TagType = 'primary' | 'success' | 'warning' | 'danger' | 'info'

export const statusMeta: Record<RunStatus, { label: string; tag: TagType }> = {
  pending: { label: '等待', tag: 'info' },
  running: { label: '执行中', tag: 'primary' },
  succeeded: { label: '成功', tag: 'success' },
  failed: { label: '失败', tag: 'danger' },
  cancelled: { label: '已停止', tag: 'warning' },
  skipped: { label: '已跳过', tag: 'info' },
}

export const authMeta: Record<AuthType, { label: string; desc: string }> = {
  password: { label: '账号密码', desc: '用登录用户的密码登录（密码加密保存在本机）' },
  key: { label: '私钥', desc: '用私钥文件或粘贴的私钥内容登录' },
  agent: { label: '本机 SSH 密钥', desc: '使用 ssh-agent 或 ~/.ssh 下的默认密钥' },
}

const sudoAutoDesc =
  'sudo 需要密码时由 xxdeploy 自动输入，密码不会出现在命令行和日志里；密码错误时立即失败，不会反复尝试。只对步骤命令里直接写的 sudo 有效，脚本、sh -c 里调用的 sudo 不行。'

export const sudoMeta: Record<SudoMode, { label: string; short: string; desc: string }> = {
  '': { label: '免密', short: '免密', desc: '服务器上已为登录用户配置免密 sudo（sudoers 中的 NOPASSWD）。没有配置时，需要 sudo 的步骤会失败。' },
  login: { label: '使用登录密码', short: '登录密码', desc: sudoAutoDesc },
  custom: { label: '单独的 sudo 密码', short: '单独密码', desc: sudoAutoDesc + '服务器要求输入 root 密码（rootpw）时也选这个。' },
}

export const logKindLabel: Record<LogKind, string> = {
  out: '输出',
  err: 'stderr',
  sys: '命令',
  info: '说明',
  ok: '成功',
  warn: '警告',
  fail: '失败',
}

export const repoAuthMeta: Record<RepoAuth, { label: string; desc: string }> = {
  none: { label: '无需认证 / 本机凭据', desc: '公开仓库，或使用本机已保存的凭据（svn 缓存、git 凭据管理器、ssh-agent）' },
  password: { label: '账号密码', desc: '用户名 + 密码（Git 可填访问令牌），密码加密保存在本机' },
  key: { label: 'SSH 私钥', desc: 'Git 的 SSH 地址使用指定的私钥文件' },
}

export const builtinVars: { name: string; desc: string }[] = [
  { name: 'WorkDir', desc: '本次执行的工作目录（每次执行独立，拉取的代码、发布输出、包文件都在这里）' },
  { name: 'ExecutionId', desc: '执行 ID，如 20251216-164000-a1b2' },
  { name: 'ExecutionTime', desc: '执行创建时间，如 20251216-164000' },
  { name: 'PipelineName', desc: '流程名称' },
  { name: 'Target.Name', desc: '服务器名称' },
  { name: 'Target.Host', desc: '服务器地址' },
  { name: 'Target.Port', desc: 'SSH 端口' },
  { name: 'Target.User', desc: '登录用户' },
]

function pad(n: number, w = 2) {
  return String(n).padStart(w, '0')
}

export function fmtTime(s?: string | null): string {
  if (!s) return '-'
  const d = new Date(s)
  if (isNaN(d.getTime()) || d.getFullYear() < 1971) return '-'
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

/** 列表里的短时间：今天 / 昨天只显示时分，今年显示月-日 时:分，更早只显示日期。完整时间放在 title 里。 */
export function fmtShort(s?: string | null): string {
  if (!s) return '-'
  const d = new Date(s)
  if (isNaN(d.getTime()) || d.getFullYear() < 1971) return '-'
  const now = new Date()
  const hm = `${pad(d.getHours())}:${pad(d.getMinutes())}`
  if (d.toDateString() === now.toDateString()) return `今天 ${hm}`
  const y = new Date(now)
  y.setDate(now.getDate() - 1)
  if (d.toDateString() === y.toDateString()) return `昨天 ${hm}`
  if (d.getFullYear() === now.getFullYear()) return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${hm}`
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
}

export function fmtClock(s: string): string {
  const d = new Date(s)
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}.${pad(d.getMilliseconds(), 3)}`
}

export function fmtDuration(ms?: number | null): string {
  if (ms === undefined || ms === null || ms < 0) return '-'
  if (ms < 1000) return `${ms}ms`
  const s = ms / 1000
  if (s < 60) return `${s.toFixed(1)}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m${pad(Math.floor(s % 60))}s`
  return `${Math.floor(m / 60)}h${pad(m % 60)}m`
}

export function durationBetween(a?: string | null, b?: string | null): number | null {
  if (!a) return null
  const start = new Date(a).getTime()
  const end = b ? new Date(b).getTime() : Date.now()
  return end - start
}

export function randomId(prefix = 's'): string {
  const bytes = new Uint8Array(6)
  crypto.getRandomValues(bytes)
  return prefix + '_' + Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
}

export function serverAddress(s?: Server | null): string {
  if (!s) return ''
  return `${s.user ? s.user + '@' : ''}${s.host}${s.port && s.port !== 22 ? ':' + s.port : ''}`
}

/** 预置操作索引：按 ID 查操作定义与所属工具。 */
export interface ActionIndex {
  get(id: string): { def: ActionDef; tool: ActionTool } | undefined
  label(id: string): string
}

export function indexActions(tools: ActionTool[]): ActionIndex {
  const m = new Map<string, { def: ActionDef; tool: ActionTool }>()
  for (const t of tools) for (const a of t.actions) m.set(a.id, { def: a, tool: t })
  return {
    get: (id) => m.get(id),
    label: (id) => {
      const e = m.get(id)
      return e ? `${e.tool.label} · ${e.def.name}` : id
    },
  }
}

/** 步骤产生的变量。 */
export interface StepOutput {
  name: string
  label: string
  kind: OutputKind
  remote: boolean
  stepIndex: number
  stepName: string
  enabled: boolean
  /** 值的说明，如「本次执行的工作目录/workproject」 */
  where: string
}

const refRe = /^\{\{\s*([A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)?)\s*\}\}$/

/** 参数值正好是一个变量引用时返回变量名，如 {{WorkProject}} → WorkProject。 */
export function refName(v?: string): string {
  const m = (v || '').trim().match(refRe)
  return m ? m[1] : ''
}

/** 把模板中的 {{Name}} 显示为 Name。 */
export function prettyRef(v?: string): string {
  const s = (v || '').trim()
  return refName(s) || s.replace(/\{\{\s*([A-Za-z0-9_.]+)\s*\}\}/g, '$1')
}

/** 步骤输出的位置说明。 */
export function outputWhere(def: ActionDef, s: Step): string {
  const o = def.output
  if (!o) return ''
  const pv = o.param ? (s.params?.[o.param] ?? def.params.find((p) => p.key === o.param)?.default ?? '').trim() : ''
  if (pv) return prettyRef(pv)
  if (!o.path) return ''
  const name = s.output && s.output !== o.name ? s.output.toLowerCase() + (o.ext || '') : o.path
  return `本次执行的工作目录/${name}`
}

/** 流程中所有步骤产生的变量（按步骤顺序）。 */
export function stepOutputs(steps: Step[], idx: ActionIndex): StepOutput[] {
  const out: StepOutput[] = []
  steps.forEach((s, i) => {
    const def = idx.get(s.action)?.def
    if (!def?.output || !s.output) return
    out.push({
      name: s.output, label: def.output.label, kind: def.output.kind, remote: !!def.output.remote,
      stepIndex: i, stepName: s.name, enabled: s.enabled, where: outputWhere(def, s),
    })
  })
  return out
}

/** 生成不与已有名称重复的变量名（不区分大小写），如 WorkProject2。 */
export function uniqueName(base: string, taken: string[]): string {
  const lower = new Set(taken.map((t) => t.toLowerCase()))
  if (!lower.has(base.toLowerCase())) return base
  for (let n = 2; ; n++) if (!lower.has(`${base}${n}`.toLowerCase())) return `${base}${n}`
}

/** 新建步骤的上下文：前面的步骤与流程变量（用于自动选择变量、给输出起不重复的名字）。 */
export interface StepContext {
  before: Step[]
  all: Step[]
  variables: Variable[]
  idx: ActionIndex
}

export function stepFromAction(def: ActionDef, ctx?: StepContext): Step {
  const params: Record<string, string> = {}
  for (const p of def.params) params[p.key] = p.default
  const s: Step = {
    id: randomId('s'),
    name: def.title,
    action: def.id,
    params,
    enabled: true,
    description: '',
    timeoutSec: def.timeout,
    continueOnError: false,
    confirm: def.confirm,
    requires: [],
    successCodes: [],
    versionPattern: '',
  }
  // 新建的远程命令默认使用本次发布共享的 SSH 会话（预置的远程操作不设置就是共享）
  if (def.id === 'custom.remote') s.sharedSession = true
  if (ctx) {
    // 需要某类变量的参数：自动选择前面最近一个步骤产生的同类变量
    const outs = stepOutputs(ctx.before, ctx.idx).filter((o) => o.enabled)
    for (const p of def.params) {
      if (!p.accept) continue
      const hit = [...outs].reverse().find((o) => o.kind === p.accept)
      if (hit) params[p.key] = `{{${hit.name}}}`
    }
    // 服务名、应用目录等：沿用前面最近一个步骤中同名参数的值（前面没有时看后面的步骤）
    for (const p of def.params) {
      if (!p.inherit) continue
      const from = [...[...ctx.before].reverse(), ...ctx.all].find((st) => (st.params?.[p.key] || '').trim() !== '')
      if (from) params[p.key] = from.params[p.key]
    }
  }
  if (def.output) {
    const taken = ctx ? [...stepOutputs(ctx.all, ctx.idx).map((o) => o.name), ...ctx.variables.map((v) => v.name)] : []
    s.output = uniqueName(def.output.name, taken)
  }
  return s
}

/** 远程步骤是否使用本次发布共享的 SSH 连接（与后端 Step.UsesSharedSSH 相同）：不设置时远程命令为独立，预置的远程操作为共享。 */
export function usesSharedSSH(s: Pick<Step, 'action' | 'sharedSession'>): boolean {
  return s.sharedSession ?? s.action !== 'custom.remote'
}

/** 远程步骤 SSH 会话方式的说明（步骤列表的悬停提示）。 */
export function sshModeTip(s: Pick<Step, 'action' | 'sharedSession'>): string {
  if (!usesSharedSSH(s)) return '独立 SSH：这一步单独登录，从登录时的目录和环境变量开始，执行完就断开。要改用共享连接，在步骤设置里取消勾选「独立 SSH 会话」。'
  return s.action === 'custom.remote'
    ? '共享 SSH：使用本次发布共享的 SSH 连接，并继承之前共享步骤结束时的目录和 export 的环境变量。要单独登录，在步骤设置里勾选「独立 SSH 会话」。'
    : '共享 SSH：使用本次发布共享的 SSH 连接，不用重新登录；预置操作不继承目录和环境变量。要单独登录，在步骤设置里勾选「独立 SSH 会话」。'
}

export function blankPipeline(): Pipeline {
  return {
    id: '',
    name: '',
    description: '',
    enabled: true,
    target: { serverId: '' },
    variables: [],
    steps: [],
  }
}

/** 补齐后端省略的可选字段，便于表单双向绑定。 */
export function normalizePipeline(p: Pipeline): Pipeline {
  const out: Pipeline = { ...blankPipeline(), ...p }
  delete out.server
  delete out.repos
  out.target = { ...blankPipeline().target, ...(p.target || {}) }
  out.variables = (p.variables || []).map((v) =>
    Object.assign({ name: '', description: '', secret: false, source: 'plain' as const, value: '' }, v),
  )
  out.steps = (p.steps || []).map((s) =>
    // sharedSession 不补默认值：不设置时远程命令和预置操作的含义不同（见 usesSharedSSH）
    Object.assign({ description: '', timeoutSec: 0, continueOnError: false, confirm: false, versionPattern: '' }, s, {
      params: { ...(s.params || {}) },
      successCodes: s.successCodes || [],
      requires: s.requires || [],
    }),
  )
  return out
}

/** 步骤表格中显示的主要参数（变量引用只显示变量名）。 */
export function stepSummary(s: Step, idx: ActionIndex, repos: Repository[] = []): string {
  const e = idx.get(s.action)
  if (!e) return s.action
  const p = s.params || {}
  const val = (k: string) => (p[k] ?? e.def.params.find((x) => x.key === k)?.default ?? '').trim()
  const v = (k: string) => prettyRef(val(k))
  const base = (x: string) => x.split(/[\\/]/).pop() || x
  const out = s.output ? ` → ${s.output}` : ''
  const project = () => (val('source') ? `${v('source')}/${val('project') || '自动查找项目'}` : base(val('project')))
  switch (s.action) {
    case 'svn.update':
      return `${val('path')}${val('revision') ? ' @ r' + val('revision') : ''}`
    case 'svn.checkout':
    case 'git.checkout': {
      const r = repos.find((x) => x.id === val('repo'))
      const at = s.action === 'svn.checkout' ? (val('revision') ? ` @ r${val('revision')}` : '') : ` @ ${val('ref') || r?.branch || '默认分支'}`
      return `${r ? r.name : '（未选择仓库）'}${at}${out}`
    }
    case 'dotnet.publish':
      return [project(), val('configuration'), val('runtime') || '可移植', val('selfContained') === 'true' ? '自包含' : '框架依赖'].join(' · ') + out
    case 'dotnet.build':
    case 'dotnet.test':
      return `${project()} · ${val('configuration')}`
    case 'package.targz':
      return `${v('source')}${out || ' → ' + v('output')}`
    case 'upload.file':
      return `${v('local')} → ${v('remote')}${s.output ? `（${s.output}）` : ''}`
    case 'remote.extract':
      return `${v('package')} → ${v('stage')}${s.output ? `（${s.output}）` : ''}`
    case 'remote.preview':
    case 'remote.deploy':
      return `${v('stage')} → ${v('appDir')}`
    case 'remote.backup':
      return `${val('appDir')} → ${val('backupDir')}`
    case 'service.stop':
    case 'service.start':
    case 'service.status':
    case 'service.logs':
      return val('service')
    case 'health.http':
      return val('url')
    case 'custom.local':
      return [val('file'), val('args')].filter(Boolean).join(' ')
    case 'custom.remote':
      return val('command')
  }
  return ''
}

export function deepClone<T>(v: T): T {
  return JSON.parse(JSON.stringify(v))
}

export async function copyText(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text)
    return true
  } catch {
    const ta = document.createElement('textarea')
    ta.value = text
    ta.style.position = 'fixed'
    ta.style.top = '-9999px'
    document.body.appendChild(ta)
    ta.select()
    let ok = false
    try {
      ok = document.execCommand('copy')
    } catch {
      ok = false
    }
    ta.remove()
    return ok
  }
}
