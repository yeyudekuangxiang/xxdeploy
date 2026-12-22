import { ElMessage } from 'element-plus'
import type {
  ActionTool,
  CheckResult,
  DryRunItem,
  Execution,
  ExecutionDetail,
  Issue,
  LogPage,
  Pipeline,
  PipelineSummary,
  ProjectFile,
  RepoInfo,
  RepoInput,
  Repository,
  Server,
  ServerInput,
  ServerTest,
  Settings,
  SettingsResponse,
  Template,
  ToolInfo,
} from './types'

export class ApiError extends Error {
  status: number
  data: any
  constructor(message: string, status: number, data: any) {
    super(message)
    this.status = status
    this.data = data
  }
}

/** 运行形态：桌面版（Wails 窗口）还是浏览器版，登录检查后确定。 */
export const appEnv = { desktop: false }

let onUnauthorized: () => void = () => {}

/** 注册 401 处理（跳转登录页），避免 api 与 router 循环依赖。 */
export function setUnauthorizedHandler(fn: () => void) {
  onUnauthorized = fn
}

async function request<T>(method: string, url: string, body?: unknown): Promise<T> {
  const init: RequestInit = { method, credentials: 'same-origin', headers: {} }
  if (body !== undefined) {
    ;(init.headers as Record<string, string>)['Content-Type'] = 'application/json'
    init.body = typeof body === 'string' ? body : JSON.stringify(body)
  }
  let res: Response
  try {
    res = await fetch(url, init)
  } catch {
    throw new ApiError('无法连接本地服务，请确认 xxdeploy 仍在运行', 0, null)
  }
  const text = await res.text()
  let data: any = null
  try {
    data = text ? JSON.parse(text) : null
  } catch {
    data = text
  }
  if (res.status === 401 && !url.startsWith('/api/auth/')) onUnauthorized()
  if (!res.ok) {
    throw new ApiError((data && data.error) || `请求失败（HTTP ${res.status}）`, res.status, data)
  }
  return data as T
}

const enc = encodeURIComponent

let actionsCache: Promise<ActionTool[]> | null = null

export const api = {
  authCheck: async () => {
    const r = await request<{ ok: boolean; operator: string; version: string; desktop?: boolean }>('GET', '/api/auth/check')
    appEnv.desktop = !!r.desktop
    return r
  },
  login: (token: string) => request<{ ok: boolean }>('POST', '/api/auth/login', { token }),
  rotateToken: () => request<{ token: string; loginUrl: string }>('POST', '/api/auth/rotate'),

  /** 预置操作目录（只请求一次）。 */
  actions: () => {
    if (!actionsCache) actionsCache = request<ActionTool[]>('GET', '/api/actions').catch((e) => {
      actionsCache = null
      throw e
    })
    return actionsCache
  },

  listServers: () => request<Server[]>('GET', '/api/servers'),
  createServer: (s: ServerInput) => request<Server>('POST', '/api/servers', s),
  updateServer: (id: string, s: ServerInput) => request<Server>('PUT', `/api/servers/${enc(id)}`, s),
  deleteServer: (id: string) => request<{ ok: boolean }>('DELETE', `/api/servers/${enc(id)}`),
  testServer: (s: Partial<ServerInput>) => request<ServerTest>('POST', '/api/servers/test', s),
  trustServer: (id: string, hostKey: string) => request<Server>('POST', `/api/servers/${enc(id)}/trust`, { hostKey }),

  listRepos: () => request<Repository[]>('GET', '/api/repositories'),
  createRepo: (r: RepoInput) => request<Repository>('POST', '/api/repositories', r),
  updateRepo: (id: string, r: RepoInput) => request<Repository>('PUT', `/api/repositories/${enc(id)}`, r),
  deleteRepo: (id: string) => request<{ ok: boolean }>('DELETE', `/api/repositories/${enc(id)}`),
  testRepo: (r: Partial<RepoInput>) => request<RepoInfo>('POST', '/api/repositories/test', r),
  repoProjects: (id: string) => request<{ cached: boolean; projects: ProjectFile[] }>('GET', `/api/repositories/${enc(id)}/projects`),
  tools: () => request<ToolInfo[]>('GET', '/api/tools'),

  listPipelines: () => request<PipelineSummary[]>('GET', '/api/pipelines'),
  getPipeline: (id: string) => request<Pipeline>('GET', `/api/pipelines/${enc(id)}`),
  createPipeline: (p: Pipeline) => request<Pipeline>('POST', '/api/pipelines', p),
  updatePipeline: (p: Pipeline) => request<Pipeline>('PUT', `/api/pipelines/${enc(p.id)}`, p),
  deletePipeline: (id: string) => request<{ ok: boolean }>('DELETE', `/api/pipelines/${enc(id)}`),
  copyPipeline: (id: string) => request<Pipeline>('POST', `/api/pipelines/${enc(id)}/copy`),
  importPipelines: (json: string) =>
    request<{ count: number; pipelines: Pipeline[]; warnings: string[] }>('POST', '/api/pipelines/import', json),
  templates: () => request<Template[]>('GET', '/api/templates'),
  validate: (p: Pipeline) => request<{ ok: boolean; issues: Issue[] }>('POST', '/api/pipelines/validate', p),
  dryRun: (p: Pipeline) => request<{ items: DryRunItem[] }>('POST', '/api/pipelines/dry-run', p),
  preflight: (p: Pipeline) => request<{ ok: boolean; results: CheckResult[] }>('POST', '/api/pipelines/preflight', p),

  listExecutions: (q: { pipelineId?: string; status?: string; open?: string; limit?: number; offset?: number }) => {
    const params = new URLSearchParams()
    Object.entries(q).forEach(([k, v]) => {
      if (v !== undefined && v !== '') params.set(k, String(v))
    })
    return request<{ items: Execution[]; total: number }>('GET', `/api/executions?${params}`)
  },
  createExecution: (pipelineId: string, version: string) =>
    request<Execution>('POST', '/api/executions', { pipelineId, version }),
  getExecution: (id: string) => request<ExecutionDetail>('GET', `/api/executions/${enc(id)}`),
  preview: (id: string) => request<{ items: DryRunItem[] }>('GET', `/api/executions/${enc(id)}/preview`),
  runNext: (id: string) => request<{ ok: boolean }>('POST', `/api/executions/${enc(id)}/run-next`),
  /** 自动执行：立即执行下一步，之后每步成功后倒计时 5 秒继续；有步骤在执行时，该步骤完成后转为自动执行。 */
  runAuto: (id: string) => request<{ ok: boolean }>('POST', `/api/executions/${enc(id)}/run-auto`),
  /** 取消自动执行：当前步骤照常完成，之后不再自动继续。 */
  stopAuto: (id: string) => request<{ ok: boolean }>('POST', `/api/executions/${enc(id)}/auto-stop`),
  /** 跳过倒计时，立即执行下一步。 */
  skipAuto: (id: string) => request<{ ok: boolean }>('POST', `/api/executions/${enc(id)}/auto-skip`),
  confirm: (id: string, stepId: string, approve: boolean) =>
    request<{ ok: boolean }>('POST', `/api/executions/${enc(id)}/confirm`, { stepId, approve }),
  cancel: (id: string) => request<{ ok: boolean }>('POST', `/api/executions/${enc(id)}/cancel`),
  close: (id: string) => request<{ ok: boolean }>('POST', `/api/executions/${enc(id)}/close`),
  logs: (id: string, stepId: string, attempt: number, from: number, limit = 5000) =>
    request<LogPage>(
      'GET',
      `/api/executions/${enc(id)}/logs?stepId=${enc(stepId)}&attempt=${attempt}&from=${from}&limit=${limit}`,
    ),

  getSettings: () => request<SettingsResponse>('GET', '/api/settings'),
  putSettings: (s: Settings) => request<SettingsResponse>('PUT', '/api/settings', s),

  // 桌面版
  /** 在系统浏览器中打开当前服务（带登录令牌）。 */
  openInBrowser: () => request<{ ok: boolean }>('POST', '/api/desktop/open-browser'),
  /** 在访达 / 资源管理器中打开数据目录、日志目录或工作目录。 */
  openFolder: (dir: 'data' | 'logs' | 'work') => request<{ ok: boolean; path: string }>('POST', '/api/desktop/open-folder', { dir }),
}

/** 下载文件：浏览器版触发浏览器下载（同源 GET，自动携带 Cookie）；桌面版弹出系统的保存对话框。 */
export async function download(url: string) {
  if (appEnv.desktop) {
    try {
      const r = await request<{ ok: boolean; path?: string; cancelled?: boolean }>('POST', '/api/desktop/save', { url })
      if (r.ok && r.path) ElMessage.success(`已保存到 ${r.path}`)
    } catch (e) {
      ElMessage.error(errMsg(e))
    }
    return
  }
  const a = document.createElement('a')
  a.href = url
  a.rel = 'noopener'
  document.body.appendChild(a)
  a.click()
  a.remove()
}

export const urls = {
  exportPipeline: (id: string) => `/api/pipelines/${enc(id)}/export`,
  exportAll: () => '/api/pipelines/export',
  executionLog: (id: string, stepId = '', attempt = 0) =>
    `/api/executions/${enc(id)}/logs?download=1${stepId ? `&stepId=${enc(stepId)}` : ''}${attempt ? `&attempt=${attempt}` : ''}`,
  stream: (id: string) => `/api/executions/${enc(id)}/stream`,
}

export function errMsg(e: unknown): string {
  if (e instanceof Error) return e.message
  return String(e)
}
