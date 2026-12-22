<script setup lang="ts">
// 执行详情：页头只放流程名和少量信息；下方的状态条是页面的重点，一句话说明现在怎样、下一步做什么，操作按钮也在这里；
// 左侧是步骤进度，右侧是所选步骤的结果和日志。次要信息（执行 ID、工作目录、触发人等）收在「执行信息」里。
import { computed, onBeforeUnmount, onMounted, ref, watch, type Component } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage, ElMessageBox } from 'element-plus'
import {
  ArrowDown, ArrowLeft, ArrowUp, CircleCheckFilled, CircleCloseFilled, CloseBold, CopyDocument, DArrowRight, Download, Finished,
  InfoFilled, Loading, Lock, Monitor, MoreFilled, Promotion, RefreshRight, RemoveFilled, Right, Timer, VideoPause, VideoPlay, WarningFilled,
} from '@element-plus/icons-vue'
import { api, download, errMsg, urls } from '../api'
import type { ActionTool, CheckResult, DryRunItem, Execution, ExecutionDetail, LogLine, Pipeline, PlanCmd, Step, StepRun } from '../types'
import { copyText, durationBetween, fmtDuration, fmtTime, indexActions, serverAddress, statusMeta } from '../utils'
import LogViewer, { type ViewLine } from '../components/LogViewer.vue'
import PreflightDialog from '../components/PreflightDialog.vue'
import CommandList from '../components/CommandList.vue'
import StartExecutionDialog from '../components/StartExecutionDialog.vue'

const props = defineProps<{ id: string }>()
const router = useRouter()

const exec = ref<Execution | null>(null)
const pipeline = ref<Pipeline | null>(null)
const runs = ref<StepRun[]>([])
const preview = ref<Record<string, DryRunItem>>({})
const tools = ref<ActionTool[]>([])
const loadError = ref('')
const connLost = ref(false) // 实时连接断开超过 2 秒才提示，避免页面刚打开时闪一下
const selected = ref('')
const selectedAttempt = ref(0) // 0 表示最近一次
const autoFollow = ref(true)
const logScope = ref<'step' | 'all'>('step')
const logFollow = ref(true)
const showTime = ref(true)
const busy = ref(false)
const now = ref(Date.now())
const idx = computed(() => indexActions(tools.value))

// ---------- 日志缓冲（非响应式，按帧合并刷新） ----------
interface Buf { lines: ViewLine[]; pending: LogLine[]; fetching: boolean; refetch: boolean }
const buffers = new Map<string, Buf>()
const logTick = ref(0)
let tickTimer: number | undefined
function bump() {
  if (tickTimer !== undefined) return
  tickTimer = window.setTimeout(() => {
    tickTimer = undefined
    logTick.value++
  }, 80)
}
const bkey = (stepId: string, attempt: number) => `${stepId}#${attempt}`
function buf(stepId: string, attempt: number): Buf {
  const k = bkey(stepId, attempt)
  let b = buffers.get(k)
  if (!b) {
    b = { lines: [], pending: [], fetching: false, refetch: false }
    buffers.set(k, b)
  }
  return b
}
function toView(stepId: string, attempt: number, l: LogLine): ViewLine {
  return { key: `${stepId}#${attempt}#${l.n}`, t: l.t, s: l.s, m: l.m, run: bkey(stepId, attempt) }
}
function applyPending(stepId: string, attempt: number, b: Buf) {
  b.pending.sort((x, y) => x.n - y.n)
  const rest: LogLine[] = []
  for (const l of b.pending) {
    if (l.n === b.lines.length + 1) b.lines.push(toView(stepId, attempt, l))
    else if (l.n > b.lines.length + 1) rest.push(l)
  }
  b.pending = rest
}
async function fill(stepId: string, attempt: number) {
  const b = buf(stepId, attempt)
  if (b.fetching) {
    b.refetch = true
    return
  }
  b.fetching = true
  let progressed = false
  try {
    for (;;) {
      const page = await api.logs(props.id, stepId, attempt, b.lines.length + 1, 5000)
      for (const l of page.lines) {
        if (l.n === b.lines.length + 1) {
          b.lines.push(toView(stepId, attempt, l))
          progressed = true
        }
      }
      if (!page.hasMore) break
    }
  } catch {
    /* 下一次事件或重连时再补齐 */
  } finally {
    b.fetching = false
    applyPending(stepId, attempt, b)
    bump()
    if (b.refetch || (b.pending.length && progressed)) {
      b.refetch = false
      fill(stepId, attempt)
    } else if (b.pending.length) {
      window.setTimeout(() => fill(stepId, attempt), 1000)
    }
  }
}
function onLog(l: LogLine) {
  if (!l.stepId || !l.attempt) return
  const b = buf(l.stepId, l.attempt)
  if (b.fetching) {
    b.pending.push(l)
  } else if (l.n === b.lines.length + 1) {
    b.lines.push(toView(l.stepId, l.attempt, l))
    bump()
  } else if (l.n > b.lines.length + 1) {
    b.pending.push(l)
    fill(l.stepId, l.attempt)
  }
}

// ---------- 状态 ----------
const latest = computed(() => {
  const m: Record<string, StepRun> = {}
  for (const r of runs.value) if (!m[r.stepId] || r.attempt > m[r.stepId].attempt) m[r.stepId] = r
  return m
})
const steps = computed<Step[]>(() => pipeline.value?.steps || [])
const active = computed(() => !!exec.value?.active)
const closed = computed(() => !!exec.value?.closed)
const waitingId = computed(() => exec.value?.waitingStepId || '')
const nextStep = computed(() => steps.value.find((s) => s.id === exec.value?.nextStepId) || null)
const nextIndex = computed(() => (nextStep.value ? steps.value.indexOf(nextStep.value) : -1))
const nextIsRetry = computed(() => {
  const r = nextStep.value ? latest.value[nextStep.value.id] : undefined
  return !!r && (r.status === 'failed' || r.status === 'cancelled')
})
const runningRun = computed(() => runs.value.find((r) => r.status === 'running') || null)
const runningStep = computed(() => steps.value.find((s) => s.id === (runningRun.value?.stepId || waitingId.value)) || null)
const selStep = computed(() => steps.value.find((s) => s.id === selected.value) || null)
const selIndex = computed(() => steps.value.findIndex((s) => s.id === selected.value))
const attempts = computed(() => runs.value.filter((r) => r.stepId === selected.value).sort((a, b) => a.attempt - b.attempt))
const curRun = computed<StepRun | null>(() => {
  if (selectedAttempt.value) return attempts.value.find((r) => r.attempt === selectedAttempt.value) || null
  return latest.value[selected.value] || null
})
const progressPct = computed(() => {
  const x = exec.value
  if (!x || !x.totalSteps) return 0
  return Math.round((x.doneSteps / x.totalSteps) * 100)
})
// 用时：执行中算到现在；已结束算到结束时间；未结束但没在执行（等着点下一步）算到最后一步结束，不随等待时间增长
const totalMs = computed(() => {
  void now.value
  const x = exec.value
  if (!x?.startedAt) return null
  if (active.value) return durationBetween(x.startedAt, null)
  if (x.endedAt) return durationBetween(x.startedAt, x.endedAt)
  const ends = runs.value.map((r) => (r.endedAt ? new Date(r.endedAt).getTime() : 0)).filter((t) => t > 0)
  return ends.length ? Math.max(...ends) - new Date(x.startedAt).getTime() : null
})
// 最近结束的一步（状态条说明“上一步的结果”）
const lastFinished = computed(() => {
  const done = runs.value.filter((r) => r.status !== 'running' && r.status !== 'skipped')
  return done.length ? done.reduce((a, b) => (a.id > b.id ? a : b)) : null
})
// 失败步骤的错误输出摘要：日志较长、错误行可能不在可见范围时才显示，短日志直接看下面的日志
const stderrTail = computed(() => {
  void logTick.value
  const r = curRun.value
  if (!r || r.status !== 'failed') return []
  const lines = buffers.get(bkey(r.stepId, r.attempt))?.lines || []
  if (lines.length <= 40) return []
  return lines.filter((l) => l.s === 'err').slice(-4).map((l) => l.m)
})

/** 执行中的时长：一分钟内显示整秒，避免数字跳动。 */
function fmtSpan(ms: number | null | undefined) {
  if (ms === null || ms === undefined) return '-'
  return ms < 60000 ? `${Math.floor(ms / 1000)} 秒` : fmtDuration(ms)
}
function elapsed(from?: string | null) {
  void now.value
  return fmtSpan(durationBetween(from, null))
}

// ---------- 自动执行 ----------
const auto = computed(() => active.value && !!exec.value?.auto)
// 两步之间的倒计时（后端计时，页面只负责显示）
const countdown = computed(() => {
  const x = exec.value
  if (!x?.autoNextAt) return null
  void now.value
  const step = steps.value.find((s) => s.id === x.autoNextStepId) || null
  const left = Math.max(0, Math.ceil((new Date(x.autoNextAt).getTime() - Date.now()) / 1000))
  return { step, index: step ? steps.value.indexOf(step) : -1, left }
})
const stepLabel = (s: Step | null) => (s ? `第 ${steps.value.indexOf(s) + 1} 步「${s.name}」` : '下一步')

// ---------- 状态条：页面上最醒目的一行，说明现在怎样、下一步做什么 ----------
type Tone = 'info' | 'primary' | 'success' | 'warning' | 'danger'
interface NowBar { tone: Tone; icon: Component; spin?: boolean; title: string; sub: string }

const nowBar = computed<NowBar | null>(() => {
  void now.value
  const x = exec.value
  if (!x) return null
  const lf = lastFinished.value
  const lfLabel = lf ? `第 ${lf.stepIndex + 1} 步「${lf.stepName}」` : ''
  const lfResult = lf ? (lf.status === 'succeeded' ? lf.summary || '执行成功' : lf.error || '') : ''
  const cd = countdown.value
  if (cd) {
    return {
      tone: 'success', icon: Timer, title: `${cd.left} 秒后执行${stepLabel(cd.step)}`,
      sub: lf ? `${lfLabel}${lf.status === 'succeeded' ? '完成' : '失败（已忽略）'}${lfResult ? '：' + lfResult : ''}` : '',
    }
  }
  if (active.value) {
    if (waitingId.value) {
      return {
        tone: 'warning', icon: WarningFilled, title: `等待确认：${stepLabel(runningStep.value)}`,
        sub: auto.value ? '确认后执行这一步并继续自动执行；选择「暂不执行」会结束自动执行' : '请在弹窗中确认执行，或选择「暂不执行」',
      }
    }
    const r = runningRun.value
    return {
      tone: 'primary', icon: Loading, spin: true, title: `正在执行${stepLabel(runningStep.value)}`,
      sub: `${r ? '已用 ' + elapsed(r.startedAt) : '准备中'}${auto.value ? ' · 完成后倒计时 5 秒执行下一步' : ''}`,
    }
  }
  if (x.status === 'succeeded') {
    return { tone: 'success', icon: CircleCheckFilled, title: `全部 ${x.totalSteps} 个步骤执行完成`, sub: lf?.summary ? `最后一步「${lf.stepName}」：${lf.summary}` : '' }
  }
  if (closed.value) return { tone: 'info', icon: Finished, title: '执行已结束', sub: x.note || '' }
  if (x.status === 'failed' && lf?.status === 'failed' && !lf.ignoredFailure) {
    return { tone: 'danger', icon: CircleCloseFilled, title: `${lfLabel}失败`, sub: lf.error || '步骤失败' }
  }
  if (x.status === 'cancelled') {
    return { tone: 'warning', icon: VideoPause, title: lf?.status === 'cancelled' ? `已停止${lfLabel}` : '已停止', sub: x.note || '可以重试该步骤，或结束本次执行' }
  }
  if (x.note) return { tone: 'info', icon: InfoFilled, title: x.note, sub: lf ? `上一步：${lfLabel}${lfResult ? '，' + lfResult : ''}` : '' }
  if (lf) {
    const failed = lf.status === 'failed'
    return {
      tone: failed ? 'warning' : 'success', icon: failed ? WarningFilled : CircleCheckFilled,
      title: `${lfLabel}${failed ? '失败（已设置失败后继续）' : '完成'}`,
      sub: `${lfResult}${nextStep.value?.confirm ? ' · 下一步执行前需要确认' : ''}`,
    }
  }
  return {
    tone: 'info', icon: InfoFilled, title: `准备就绪：共 ${x.totalSteps} 个步骤`,
    sub: '建议先「预检」检查环境；可以逐步执行，也可以自动执行',
  }
})

// 日志末尾的实时状态行：执行中 / 倒计时 / 等待确认
const liveText = computed(() => {
  void now.value
  const cd = countdown.value
  const waitText = waitingId.value ? `等待确认后执行${stepLabel(runningStep.value)}` : ''
  const cdText = cd ? `${cd.left} 秒后自动执行${stepLabel(cd.step)}` : waitText
  if (logScope.value === 'all') {
    const r = runningRun.value
    return r ? `正在执行第 ${r.stepIndex + 1} 步「${r.stepName}」…` : cdText
  }
  const r = curRun.value
  if (r?.status === 'running') return '执行中…'
  if (r && r.id === lastFinished.value?.id) return cdText
  return ''
})

// 失败的步骤尝试：其中的 stderr 标红（成功、执行中、已停止的步骤按普通输出显示）
const failedRuns = computed(() => new Set(runs.value.filter((r) => r.status === 'failed').map((r) => bkey(r.stepId, r.attempt))))

const viewLines = computed<ViewLine[]>(() => {
  void logTick.value
  if (logScope.value === 'step') {
    const r = curRun.value
    if (!r) return []
    return (buffers.get(bkey(r.stepId, r.attempt))?.lines || []).slice()
  }
  const out: ViewLine[] = []
  for (const r of [...runs.value].sort((a, b) => a.id - b.id)) {
    if (r.status === 'skipped') continue
    out.push({ key: `h${r.id}`, s: 'head', m: `── [${String(r.stepIndex + 1).padStart(2, '0')}] ${r.stepName} · 第 ${r.attempt} 次 · ${statusMeta[r.status].label}` })
    const lines = buffers.get(bkey(r.stepId, r.attempt))?.lines
    if (lines) for (const l of lines) out.push(l)
  }
  return out
})
const logEmpty = computed(() => (logScope.value === 'all' ? '还没有执行任何步骤' : curRun.value ? '暂无输出' : '这一步还没有执行'))

// 已执行步骤的命令记录（"[本机] 命令    # 说明" 格式），转成命令列表展示
const runCommands = computed<PlanCmd[] | null>(() => {
  const r = curRun.value
  if (!r?.command) return null
  return r.command.split('\n').map((line) => {
    const m = line.match(/^\[(.+?)\] (.*?)(?: {4}# (.*))?$/)
    if (!m) return { where: 'local' as const, cmd: line }
    const where = m[1] === '本机' ? 'local' : m[1] === '内置' ? 'builtin' : 'remote'
    return { where: where as PlanCmd['where'], cmd: m[2], note: m[3] }
  })
})
const selCommands = computed(() => runCommands.value || preview.value[selected.value]?.commands || [])
// 命令区：没执行过的步骤默认展开（看清将执行什么），执行过的默认收起，把空间留给日志
const cmdOverride = ref<boolean | null>(null)
const cmdOpen = computed(() => cmdOverride.value ?? !curRun.value)
watch([selected, selectedAttempt], () => {
  cmdOverride.value = null
})

// ---------- 所选步骤的状态行 ----------
interface SelState { cls: string; icon: Component | null; spin: boolean; label: string; time: string; timeTip: string; code: string; msg: string }
const selState = computed<SelState | null>(() => {
  void now.value
  const s = selStep.value
  if (!s) return null
  const r = curRun.value
  const base = { spin: false, time: '', timeTip: '', code: '', msg: '' }
  if (!r || (selectedAttempt.value === 0 && waitingId.value === s.id)) {
    if (waitingId.value === s.id) return { ...base, cls: 'warn', icon: WarningFilled, label: '等待确认', msg: '在弹窗中确认后开始执行' }
    if (!s.enabled) return { ...base, cls: 'muted', icon: RemoveFilled, label: '已禁用', msg: '这一步不会执行' }
    const cd = countdown.value
    if (cd && cd.step?.id === s.id) return { ...base, cls: 'ok', icon: Timer, label: `${cd.left} 秒后执行`, msg: s.confirm ? '执行前需要确认' : '' }
    if (!active.value && !closed.value && s.id === exec.value?.nextStepId) {
      return { ...base, cls: 'next', icon: Right, label: '下一步', msg: s.confirm ? '执行前需要确认' : '' }
    }
    return { ...base, cls: 'muted', icon: null, label: '未执行', msg: '' }
  }
  const timeout = preview.value[s.id]?.timeoutSec
  const timeTip = [`开始 ${fmtTime(r.startedAt)}`, r.endedAt ? `结束 ${fmtTime(r.endedAt)}` : '', timeout ? `超时 ${timeout} 秒` : ''].filter(Boolean).join('　')
  const time = r.status === 'running' ? `已用 ${elapsed(r.startedAt)}` : fmtDuration(r.durationMs)
  // 结果说明里已经写了退出码时不再单独显示
  const said = `${r.summary} ${r.error}`.includes('退出码')
  const code = r.status !== 'running' && r.exitCode !== null && r.exitCode !== undefined && !said ? `退出码 ${r.exitCode}` : ''
  switch (r.status) {
    case 'running':
      // 已用时间在页头的状态条里，这里不重复
      return { ...base, cls: 'run', icon: Loading, spin: true, label: '执行中', timeTip }
    case 'succeeded':
      return { ...base, cls: 'ok', icon: CircleCheckFilled, label: '成功', time, timeTip, code, msg: r.summary }
    case 'failed':
      return r.ignoredFailure
        ? { ...base, cls: 'warn', icon: WarningFilled, label: '失败（已忽略）', time, timeTip, code, msg: r.error }
        : { ...base, cls: 'err', icon: CircleCloseFilled, label: '失败', time, timeTip, code, msg: r.error }
    case 'cancelled':
      return { ...base, cls: 'warn', icon: VideoPause, label: '已停止', time, timeTip, msg: r.error }
    case 'skipped':
      return { ...base, cls: 'muted', icon: RemoveFilled, label: '已跳过', msg: r.error }
  }
  return { ...base, cls: 'muted', icon: null, label: r.status, msg: '' }
})
const kindOf = (s: Step) => idx.value.get(s.action)?.def.kind
// 操作名后面只给远程步骤注明在哪台服务器上执行（本机步骤不用写）
const whereText = computed(() => (selStep.value && kindOf(selStep.value) === 'remote' ? ` · 在 ${pipeline.value?.server?.name || '服务器'} 上执行` : ''))

// ---------- 选择步骤与实时事件 ----------
function pickDefault() {
  const x = exec.value
  if (x?.waitingStepId) return x.waitingStepId
  const running = runs.value.find((r) => r.status === 'running')
  if (running) return running.stepId
  if (lastFinished.value) return lastFinished.value.stepId
  return x?.nextStepId || steps.value[0]?.id || ''
}

function select(id: string) {
  selected.value = id
  selectedAttempt.value = 0
  if (active.value) autoFollow.value = false
  logFollow.value = true
}

function onSnapshot(d: ExecutionDetail) {
  exec.value = d.execution
  pipeline.value = d.pipeline
  runs.value = d.runs
  if (!selected.value || !steps.value.some((s) => s.id === selected.value)) selected.value = pickDefault()
  for (const r of d.runs) if (r.status !== 'skipped') fill(r.stepId, r.attempt)
}

function onStep(r: StepRun) {
  const i = runs.value.findIndex((x) => x.id === r.id)
  if (i >= 0) runs.value[i] = r
  else runs.value.push(r)
  buf(r.stepId, r.attempt)
  if (autoFollow.value && r.status === 'running') {
    // 跟随新开始的步骤：切到它的日志并滚动到最新一行
    selected.value = r.stepId
    selectedAttempt.value = 0
    if (logScope.value === 'step') logFollow.value = true
  }
  if (r.status !== 'running' && r.status !== 'skipped') fill(r.stepId, r.attempt)
}

// ---------- SSE ----------
let es: EventSource | null = null
let retryTimer: number | undefined
let lostTimer: number | undefined
let closedPage = false
function connect() {
  if (closedPage) return
  es?.close()
  es = new EventSource(urls.stream(props.id))
  const parse = (ev: Event) => JSON.parse((ev as MessageEvent).data)
  es.addEventListener('snapshot', (ev) => onSnapshot(parse(ev)))
  es.addEventListener('execution', (ev) => {
    exec.value = parse(ev)
  })
  es.addEventListener('step', (ev) => onStep(parse(ev)))
  es.addEventListener('log', (ev) => onLog(parse(ev)))
  es.onopen = () => {
    window.clearTimeout(lostTimer)
    lostTimer = undefined
    connLost.value = false
  }
  es.onerror = () => {
    if (lostTimer === undefined && !connLost.value) {
      lostTimer = window.setTimeout(() => {
        lostTimer = undefined
        connLost.value = es?.readyState !== EventSource.OPEN
      }, 2000)
    }
    if (es?.readyState === EventSource.CLOSED) {
      window.clearTimeout(retryTimer)
      retryTimer = window.setTimeout(connect, 3000)
    }
  }
}

let clock: number | undefined
onMounted(async () => {
  try {
    const [d, t] = await Promise.all([api.getExecution(props.id), api.actions()])
    tools.value = t
    onSnapshot(d)
  } catch (e) {
    loadError.value = errMsg(e)
    return
  }
  connect()
  // 执行中刷新耗时与自动执行倒计时
  clock = window.setInterval(() => {
    if (active.value) now.value = Date.now()
  }, 250)
  try {
    const items = (await api.preview(props.id)).items
    preview.value = Object.fromEntries(items.map((i) => [i.stepId, i]))
  } catch {
    /* 预览失败不影响执行 */
  }
})
onBeforeUnmount(() => {
  closedPage = true
  es?.close()
  window.clearTimeout(retryTimer)
  window.clearTimeout(lostTimer)
  window.clearInterval(clock)
  window.clearTimeout(tickTimer)
})

watch(active, (v) => {
  if (v) autoFollow.value = true
})

// ---------- 操作 ----------
async function act(fn: () => Promise<unknown>) {
  busy.value = true
  try {
    await fn()
  } catch (e) {
    const data = (e as any)?.data
    if (data?.issues?.length) {
      const msgs = data.issues.filter((i: any) => i.level === 'error').map((i: any) => i.message)
      ElMessageBox.alert(msgs.join('\n'), '执行前校验未通过', { type: 'error' })
    } else if (data?.executionId && data.executionId !== props.id) {
      ElMessageBox.confirm(`${errMsg(e)}，是否打开该执行？`, '无法执行', { type: 'warning', confirmButtonText: '打开' })
        .then(() => router.push({ name: 'execution', params: { id: data.executionId } }))
        .catch(() => {})
    } else {
      ElMessage.error(errMsg(e))
    }
  } finally {
    busy.value = false
  }
}

function focusNext() {
  const s = nextStep.value
  if (!s) return false
  selected.value = s.id
  selectedAttempt.value = 0
  autoFollow.value = true
  logScope.value = 'step'
  logFollow.value = true
  return true
}

function runNext() {
  if (focusNext()) act(() => api.runNext(props.id))
}

// 自动执行：空闲时立即执行下一步；有步骤在执行时，该步骤完成后转为自动执行
function startAuto() {
  if (!active.value && !focusNext()) return
  autoFollow.value = true
  act(() => api.runAuto(props.id))
}

function stopAuto() {
  const counting = !!countdown.value
  act(async () => {
    await api.stopAuto(props.id)
    ElMessage.info(counting ? '已取消自动执行' : '已取消自动执行，当前步骤完成后停止')
  })
}

function skipWait() {
  act(async () => {
    try {
      await api.skipAuto(props.id)
    } catch (e) {
      // 倒计时刚好结束，下一步已经开始
      if ((e as any)?.status !== 409) throw e
    }
  })
}

async function stop() {
  const msg = auto.value
    ? '停止后会终止当前步骤的本地进程，并向服务器上的命令发送终止信号，自动执行也随之结束。之后可以重试该步骤。确定停止？'
    : '停止后会终止当前步骤的本地进程，并向服务器上的命令发送终止信号。之后可以重试该步骤。确定停止？'
  try {
    await ElMessageBox.confirm(msg, '停止当前步骤', {
      type: 'warning', confirmButtonText: '停止', cancelButtonText: '返回',
    })
  } catch {
    return
  }
  act(() => api.cancel(props.id))
}

async function closeExec() {
  const x = exec.value
  if (!x) return
  try {
    await ElMessageBox.confirm(`已完成 ${x.doneSteps}/${x.totalSteps} 步。结束后本次执行不能再继续，可以重新发起一次执行。确定结束？`, '结束本次执行', {
      type: 'warning', confirmButtonText: '结束执行', cancelButtonText: '返回',
    })
  } catch {
    return
  }
  act(() => api.close(props.id))
}

// 执行前确认弹窗
const confirmStep = computed(() => steps.value.find((s) => s.id === waitingId.value) || null)
const confirming = ref(false)
async function answer(approve: boolean) {
  if (!confirmStep.value) return
  confirming.value = true
  try {
    await api.confirm(props.id, confirmStep.value.id, approve)
  } catch (e) {
    ElMessage.error(errMsg(e))
  } finally {
    confirming.value = false
  }
}

// 预检（使用本次执行的配置快照）
const pfVisible = ref(false)
const pfLoading = ref(false)
const pfResults = ref<CheckResult[]>([])
async function preflight() {
  if (!pipeline.value) return
  pfVisible.value = true
  pfLoading.value = true
  pfResults.value = []
  try {
    const p = { ...pipeline.value, target: { ...pipeline.value.target, serverId: pipeline.value.server?.id || pipeline.value.target.serverId } }
    pfResults.value = (await api.preflight(p)).results
  } catch (e) {
    ElMessage.error(errMsg(e))
  } finally {
    pfLoading.value = false
  }
}

const againVisible = ref(false)

// 下载当前显示的日志：当前步骤（所选的那次尝试）或全部步骤
function downloadLog() {
  const r = curRun.value
  if (logScope.value === 'step' && r) download(urls.executionLog(props.id, r.stepId, r.attempt))
  else download(urls.executionLog(props.id))
}

async function copy(text: string, what: string) {
  if (await copyText(text)) ElMessage.success(`已复制${what}`)
  else ElMessage.error('复制失败')
}

function copyCmds() {
  copy(selCommands.value.map((c) => c.cmd).join('\n'), '命令')
}

function onMore(cmd: string) {
  if (cmd === 'preflight') preflight()
  else if (cmd === 'log') download(urls.executionLog(props.id))
  else if (cmd === 'pipeline' && exec.value) router.push({ name: 'pipeline-edit', params: { id: exec.value.pipelineId } })
  else if (cmd === 'close') closeExec()
}

function stepIcon(s: Step) {
  const r = latest.value[s.id]
  if (waitingId.value === s.id) return { icon: WarningFilled, color: '#d97706', spin: false }
  if (!r) return { icon: null, color: '#9ca3af', spin: false }
  switch (r.status) {
    case 'running': return { icon: Loading, color: '#2563eb', spin: true }
    case 'succeeded': return { icon: CircleCheckFilled, color: '#16a34a', spin: false }
    case 'failed': return { icon: r.ignoredFailure ? WarningFilled : CircleCloseFilled, color: r.ignoredFailure ? '#d97706' : '#dc2626', spin: false }
    case 'cancelled': return { icon: VideoPause, color: '#d97706', spin: false }
    case 'skipped': return { icon: RemoveFilled, color: '#9ca3af', spin: false }
  }
  return { icon: null, color: '#9ca3af', spin: false }
}
function stepClass(s: Step) {
  const r = latest.value[s.id]
  return {
    sel: s.id === selected.value,
    off: !s.enabled,
    running: r?.status === 'running',
    failed: r?.status === 'failed' && !r.ignoredFailure,
    waiting: waitingId.value === s.id,
    next: !active.value && !closed.value && s.id === exec.value?.nextStepId,
    upcoming: !!countdown.value && s.id === exec.value?.autoNextStepId,
  }
}
function stepDur(s: Step) {
  const r = latest.value[s.id]
  if (r?.status === 'running') return ''
  if (r && r.status !== 'skipped') return fmtDuration(r.durationMs)
  return s.enabled ? '' : '禁用'
}
</script>

<template>
  <div class="page">
    <el-result v-if="loadError" icon="error" title="无法加载执行" :sub-title="loadError">
      <template #extra><el-button @click="router.push({ name: 'executions' })">返回执行历史</el-button></template>
    </el-result>
    <template v-else-if="exec && pipeline">
      <!-- 页头：流程名 + 服务器 / 版本 / 用时，其余信息收在「执行信息」里 -->
      <div class="head">
        <el-button :icon="ArrowLeft" text @click="router.back()">返回</el-button>
        <h2 class="title" :title="exec.pipelineName">{{ exec.pipelineName }}</h2>
        <span class="head-meta">
          <el-tooltip v-if="pipeline.server" :content="`发布到 ${pipeline.server.name}（${serverAddress(pipeline.server)}）`">
            <span><el-icon><Monitor /></el-icon>{{ pipeline.server.name }}</span>
          </el-tooltip>
          <span v-if="exec.version">版本 {{ exec.version }}</span>
          <span v-if="totalMs !== null">用时 {{ active ? fmtSpan(totalMs) : fmtDuration(totalMs) }}</span>
        </span>
        <span class="spacer" />
        <el-tag v-if="connLost" type="warning" effect="light">实时连接断开，正在重连…</el-tag>
        <el-popover placement="bottom-end" :width="420" trigger="click">
          <template #reference>
            <el-button text :icon="InfoFilled">执行信息</el-button>
          </template>
          <div class="info">
            <div class="info-row">
              <span class="k">执行 ID</span><span class="v mono">{{ exec.id }}</span>
              <el-button link :icon="CopyDocument" @click="copy(exec.id, '执行 ID')" />
            </div>
            <div class="info-row">
              <span class="k">服务器</span>
              <span class="v">{{ pipeline.server ? `${pipeline.server.name}（${serverAddress(pipeline.server)}）` : '-' }}</span>
            </div>
            <div class="info-row"><span class="k">版本</span><span class="v">{{ exec.version || '-' }}</span></div>
            <div class="info-row"><span class="k">触发人</span><span class="v">{{ exec.triggeredBy || '-' }}</span></div>
            <div class="info-row"><span class="k">开始</span><span class="v">{{ fmtTime(exec.startedAt) }}</span></div>
            <div class="info-row"><span class="k">结束</span><span class="v">{{ fmtTime(exec.endedAt) }}</span></div>
            <template v-if="exec.workDir">
              <div class="info-row">
                <span class="k">工作目录</span><span class="v mono" :title="exec.workDir">{{ exec.workDir }}</span>
                <el-button link :icon="CopyDocument" @click="copy(exec.workDir, '工作目录')" />
              </div>
              <div class="info-hint">工作目录里是本次执行拉取的代码、发布输出和包文件。</div>
            </template>
          </div>
        </el-popover>
        <el-dropdown trigger="click" @command="onMore">
          <el-button text :icon="MoreFilled" aria-label="更多操作" />
          <template #dropdown>
            <el-dropdown-menu>
              <el-dropdown-item v-if="!closed" command="preflight" :icon="Promotion" :disabled="active">预检</el-dropdown-item>
              <el-dropdown-item command="log" :icon="Download">下载全部日志</el-dropdown-item>
              <el-dropdown-item command="pipeline" :icon="Right">查看流程配置</el-dropdown-item>
              <el-dropdown-item v-if="!closed" command="close" :disabled="active" divided><span class="danger">结束执行</span></el-dropdown-item>
            </el-dropdown-menu>
          </template>
        </el-dropdown>
      </div>

      <!-- 状态条：现在怎样 + 下一步做什么 -->
      <div v-if="nowBar" class="now" :class="'tone-' + nowBar.tone">
        <el-icon class="now-icon" :class="{ 'is-loading': nowBar.spin }" :size="24"><component :is="nowBar.icon" /></el-icon>
        <div class="now-text">
          <div class="now-title">
            <span class="ellipsis" :title="nowBar.title">{{ nowBar.title }}</span>
            <span v-if="auto" class="auto-badge"><span class="auto-pulse" />自动执行</span>
          </div>
          <!-- 第二行始终占位，状态变化时状态条高度不变 -->
          <div class="now-sub" :title="nowBar.sub">{{ nowBar.sub || '\u00a0' }}</div>
        </div>
        <div class="now-actions">
          <template v-if="countdown">
            <el-button type="primary" :icon="DArrowRight" :disabled="busy" @click="skipWait">立即执行</el-button>
            <el-button :icon="VideoPause" :disabled="busy" @click="stopAuto">取消自动执行</el-button>
          </template>
          <template v-else-if="active">
            <el-tooltip v-if="auto" content="当前步骤照常执行完，之后不再自动继续" placement="bottom">
              <el-button :icon="VideoPause" :disabled="busy" @click="stopAuto">取消自动执行</el-button>
            </el-tooltip>
            <el-tooltip v-else content="本步完成后自动继续：每步成功后倒计时 5 秒执行下一步，需要确认的步骤仍弹窗确认" placement="bottom">
              <el-button :icon="VideoPlay" :disabled="busy" @click="startAuto">转为自动执行</el-button>
            </el-tooltip>
            <el-button type="danger" plain :icon="CloseBold" :disabled="busy" @click="stop">停止</el-button>
          </template>
          <template v-else-if="!closed && nextStep">
            <el-button :type="nextIsRetry ? 'warning' : 'primary'" class="main-btn" :icon="nextIsRetry ? RefreshRight : Right" :loading="busy" @click="runNext">
              {{ nextIsRetry ? '重试' : !runs.length ? '开始执行' : '执行下一步' }}：{{ nextIndex + 1 }}. {{ nextStep.name }}
            </el-button>
            <el-tooltip placement="bottom"
              :content="`从第 ${nextIndex + 1} 步开始自动执行剩余步骤：每步成功后倒计时 5 秒执行下一步；需要确认的步骤仍弹窗等待确认；步骤失败或停止时自动执行结束`">
              <el-button :icon="VideoPlay" :disabled="busy" @click="startAuto">自动执行</el-button>
            </el-tooltip>
            <el-button v-if="!runs.length" :icon="Promotion" :disabled="busy" @click="preflight">预检</el-button>
            <el-button v-if="nextIsRetry" :disabled="busy" @click="closeExec">结束执行</el-button>
          </template>
          <template v-else>
            <el-button type="primary" @click="againVisible = true">再次发布</el-button>
          </template>
        </div>
      </div>

      <div class="body">
        <!-- 左：步骤进度 -->
        <el-card shadow="never" class="steps-card" body-style="padding: 0">
          <div class="steps-head">
            <span>步骤</span>
            <span class="muted">已完成 {{ exec.doneSteps }}/{{ exec.totalSteps }}</span>
          </div>
          <el-progress :percentage="progressPct" :stroke-width="3" :show-text="false" class="steps-prog"
            :status="exec.status === 'succeeded' ? 'success' : exec.status === 'failed' ? 'exception' : undefined" />
          <div class="steps-list">
            <div v-for="(s, i) in steps" :key="s.id" class="step-item" :class="stepClass(s)" @click="select(s.id)">
              <span class="si-icon">
                <el-icon v-if="stepIcon(s).icon" :color="stepIcon(s).color" :class="{ 'is-loading': stepIcon(s).spin }" :size="15">
                  <component :is="stepIcon(s).icon" />
                </el-icon>
                <span v-else class="pending-dot" />
              </span>
              <span class="si-idx">{{ i + 1 }}</span>
              <span class="si-name ellipsis" :title="s.name">{{ s.name }}</span>
              <el-tag v-if="stepClass(s).next" size="small" type="primary" effect="dark" round class="si-tag">{{ latest[s.id] ? '重试' : '下一步' }}</el-tag>
              <el-tag v-else-if="stepClass(s).upcoming" size="small" type="success" effect="dark" round class="si-tag">{{ countdown?.left }} 秒后</el-tag>
              <el-tag v-else-if="stepClass(s).waiting" size="small" type="warning" effect="dark" round class="si-tag">待确认</el-tag>
              <el-icon v-else-if="s.confirm && !latest[s.id] && s.enabled" color="#d97706" :size="13" class="si-lock" title="执行前需要确认"><Lock /></el-icon>
              <span v-else class="si-dur">{{ stepDur(s) }}</span>
            </div>
          </div>
        </el-card>

        <!-- 右：所选步骤的结果与日志 -->
        <el-card shadow="never" class="panel" body-style="padding: 0">
          <div v-if="selStep" class="ph">
            <div class="ph-line">
              <span class="ph-title ellipsis" :title="selStep.name">{{ selIndex + 1 }}. {{ selStep.name }}</span>
              <span class="ph-sub ellipsis">{{ idx.label(selStep.action) }}{{ whereText }}</span>
              <el-tooltip v-if="selStep.confirm" content="执行前会弹窗确认，并列出将执行的命令">
                <el-icon color="#d97706" class="ph-lock"><Lock /></el-icon>
              </el-tooltip>
              <span class="spacer" />
              <el-select v-if="attempts.length > 1" v-model="selectedAttempt" size="small" style="width: 160px">
                <el-option :value="0" :label="`最近一次（第 ${attempts[attempts.length - 1].attempt} 次）`" />
                <el-option v-for="a in attempts" :key="a.attempt" :value="a.attempt" :label="`第 ${a.attempt} 次 · ${statusMeta[a.status].label}`" />
              </el-select>
              <el-button size="small" text :icon="cmdOpen ? ArrowUp : ArrowDown" @click="cmdOverride = !cmdOpen">
                {{ cmdOpen ? '收起命令' : '查看命令' }}
              </el-button>
            </div>
            <div v-if="selState" class="ph-status" :class="'st-' + selState.cls">
              <el-icon v-if="selState.icon" :class="{ 'is-loading': selState.spin }" :size="15"><component :is="selState.icon" /></el-icon>
              <b>{{ selState.label }}</b>
              <el-tooltip v-if="selState.time" :content="selState.timeTip" :disabled="!selState.timeTip">
                <span class="ph-meta">{{ selState.time }}</span>
              </el-tooltip>
              <span v-if="selState.code" class="ph-meta">{{ selState.code }}</span>
              <span v-if="selState.msg" class="ph-msg" :title="selState.msg">{{ selState.msg }}</span>
            </div>
            <pre v-if="stderrTail.length" class="stderr">{{ stderrTail.join('\n') }}</pre>
            <div v-if="selStep.description" class="ph-desc">{{ selStep.description }}</div>
            <div v-if="cmdOpen" class="ph-cmds">
              <div class="ph-cmds-label">
                {{ curRun?.command ? '执行的命令' : '将执行的命令' }}
                <el-button link size="small" :icon="CopyDocument" @click="copyCmds">复制</el-button>
              </div>
              <CommandList :commands="selCommands" light />
              <el-alert v-if="!curRun && preview[selStep.id]?.error" type="error" :closable="false" :title="preview[selStep.id].error" style="margin-top: 6px" />
            </div>
          </div>

          <div class="term">
            <div class="term-bar">
              <div class="seg">
                <button type="button" :class="{ on: logScope === 'step' }" @click="logScope = 'step'">当前步骤</button>
                <button type="button" :class="{ on: logScope === 'all' }" @click="logScope = 'all'">全部步骤</button>
              </div>
              <span class="term-count">{{ viewLines.length }} 行</span>
              <span class="spacer" />
              <button type="button" class="tg" :class="{ on: showTime }" @click="showTime = !showTime">时间戳</button>
              <button type="button" class="tg" :class="{ on: logFollow }" @click="logFollow = !logFollow">自动滚动</button>
              <el-tooltip content="有步骤开始执行时，自动切换到它的日志">
                <button type="button" class="tg" :class="{ on: autoFollow }" @click="autoFollow = !autoFollow">跟随执行</button>
              </el-tooltip>
              <el-tooltip :content="logScope === 'step' && curRun ? `下载第 ${curRun.stepIndex + 1} 步（第 ${curRun.attempt} 次）的日志` : '下载全部步骤的日志'">
                <button type="button" class="tg icon" aria-label="下载日志" @click="downloadLog"><el-icon><Download /></el-icon></button>
              </el-tooltip>
            </div>
            <LogViewer v-model:follow="logFollow" class="term-log" height="auto" :lines="viewLines" :show-time="showTime" :failed="failedRuns"
              :live="!!liveText" :live-text="liveText" :empty-text="logEmpty" />
          </div>
        </el-card>
      </div>
    </template>
    <div v-else v-loading="true" style="height: 300px" />

    <el-dialog :model-value="!!confirmStep" title="执行前确认" width="760px" :show-close="false" :close-on-click-modal="false" :close-on-press-escape="false">
      <template v-if="confirmStep">
        <el-alert type="warning" :closable="false" show-icon :title="`即将执行关键步骤：${steps.indexOf(confirmStep) + 1}. ${confirmStep.name}`"
          :description="confirmStep.description || '请确认前面步骤的输出（例如预览覆盖列出的文件）无误后再继续。'" />
        <div class="dlg-label">将执行的命令</div>
        <CommandList :commands="preview[confirmStep.id]?.commands || []" />
        <div class="muted" style="margin-top: 8px">
          服务器：{{ pipeline?.server ? pipeline.server.name + '（' + serverAddress(pipeline.server) + '）' : '-' }}　确认人：{{ exec?.triggeredBy }}（确认记录写入该步骤日志）
        </div>
        <div v-if="auto" class="muted" style="margin-top: 4px">自动执行中：确认后执行这一步并继续自动执行后续步骤；选择「暂不执行」会结束自动执行。</div>
      </template>
      <template #footer>
        <el-button :loading="confirming" @click="answer(false)">暂不执行</el-button>
        <el-button type="danger" :loading="confirming" @click="answer(true)">确认执行</el-button>
      </template>
    </el-dialog>
    <PreflightDialog v-model="pfVisible" :results="pfResults" :loading="pfLoading" @rerun="preflight" />
    <StartExecutionDialog v-if="exec" v-model="againVisible" :pipeline-id="exec.pipelineId" :pipeline-name="exec.pipelineName" />
  </div>
</template>

<style scoped>
/* 整页适配窗口高度：步骤列表、步骤详情、日志窗口各自滚动，日志窗口填满剩余空间且大小固定 */
.page { max-width: 1600px; height: 100%; min-height: 600px; display: flex; flex-direction: column; padding-bottom: 16px; }

/* 页头 */
.head { flex: none; display: flex; align-items: center; gap: 10px; margin-bottom: 12px; min-width: 0; }
.head .el-button + .el-button { margin-left: 0; }
.title { margin: 0; font-size: 18px; font-weight: 600; flex: 0 3 auto; min-width: 60px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.head-meta { flex: none; display: flex; align-items: center; gap: 14px; color: #6b7280; font-size: 13px; }
.head-meta > span { display: inline-flex; align-items: center; gap: 4px; }
.spacer { flex: 1; }
.danger { color: #dc2626; }
.info { font-size: 13px; }
.info-row { display: flex; align-items: center; gap: 10px; padding: 5px 0; border-bottom: 1px dashed #eef0f3; }
.info-row .k { flex: none; width: 56px; color: #6b7280; }
.info-row .v { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: #111827; }
.info-row .v.mono { font-size: 12px; }
.info-hint { margin-top: 8px; font-size: 12px; color: #9ca3af; }

/* 状态条 */
.now {
  --tone: #64748b;
  flex: none; display: flex; align-items: center; gap: 14px; margin-bottom: 14px; padding: 12px 16px 12px 18px; min-height: 48px;
  background: color-mix(in srgb, var(--tone) 6%, #fff); border: 1px solid color-mix(in srgb, var(--tone) 22%, #fff);
  border-left: 4px solid var(--tone); border-radius: 10px;
}
.tone-primary { --tone: #2563eb; }
.tone-success { --tone: #16a34a; }
.tone-warning { --tone: #d97706; }
.tone-danger { --tone: #dc2626; }
.now-icon { flex: none; color: var(--tone); }
.now-text { flex: 1; min-width: 0; }
.now-title { display: flex; align-items: center; gap: 10px; min-width: 0; font-size: 16px; font-weight: 600; color: #111827; }
.now-sub { margin-top: 3px; font-size: 13px; color: #4b5563; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.now-actions { flex: none; display: flex; align-items: center; gap: 8px; }
.now-actions .el-button + .el-button { margin-left: 0; }
.main-btn { max-width: 380px; font-weight: 600; }
.main-btn :deep(span) { display: block; min-width: 0; overflow: hidden; text-overflow: ellipsis; }
.auto-badge {
  flex: none; display: inline-flex; align-items: center; gap: 6px; padding: 1px 9px; border-radius: 10px;
  background: #16a34a; color: #fff; font-size: 12px; font-weight: 500;
}
.auto-pulse { width: 6px; height: 6px; border-radius: 50%; background: #fff; animation: pulse 1s ease-in-out infinite; }
@keyframes pulse { 0%, 100% { opacity: 0.35; } 50% { opacity: 1; } }

/* 主体：左侧步骤、右侧详情 */
.body { flex: 1; min-height: 0; display: grid; grid-template-columns: 260px minmax(0, 1fr); grid-template-rows: minmax(0, 1fr); gap: 14px; }
.steps-card, .panel { min-height: 0; display: flex; flex-direction: column; }
.steps-card :deep(.el-card__body), .panel :deep(.el-card__body) { flex: 1; min-height: 0; display: flex; flex-direction: column; }

.steps-head { flex: none; display: flex; align-items: center; justify-content: space-between; padding: 12px 14px 8px; font-weight: 600; font-size: 14px; }
.steps-prog { flex: none; padding: 0 14px 6px; }
.steps-list { flex: 1; min-height: 0; overflow: auto; padding: 2px 6px 8px; }
.step-item {
  display: flex; align-items: center; gap: 8px; height: 36px; padding: 0 10px; border-radius: 6px; cursor: pointer;
  font-size: 13px; color: #374151; border: 1px solid transparent;
}
.step-item:hover { background: #f3f4f6; }
.step-item.sel { background: #eff6ff; border-color: #bfdbfe; color: #111827; }
.step-item.off { opacity: 0.5; }
.step-item.running .si-name { color: #1d4ed8; font-weight: 600; }
.step-item.failed .si-name { color: #b91c1c; font-weight: 600; }
.step-item.waiting { background: #fff7ed; border-color: #fdba74; }
.step-item.next { border-color: #93c5fd; border-style: dashed; }
.step-item.upcoming { background: #f0fdf4; border-color: #86efac; border-style: dashed; }
.si-icon { flex: none; width: 16px; display: inline-flex; justify-content: center; }
.si-idx { flex: none; width: 16px; text-align: right; color: #9ca3af; font-size: 12px; font-variant-numeric: tabular-nums; }
.si-name { flex: 1; min-width: 0; }
.si-tag { flex: none; }
.si-lock { flex: none; }
.si-dur { flex: none; color: #9ca3af; font-size: 12px; font-variant-numeric: tabular-nums; }
.pending-dot { width: 11px; height: 11px; border-radius: 50%; border: 2px solid #d1d5db; box-sizing: border-box; }

/* 右侧：步骤信息（内容多时内部滚动），日志填满其余空间 */
.ph { flex: 0 1 auto; max-height: 46%; overflow: auto; padding: 12px 16px 10px; }
.ph-line { display: flex; align-items: center; gap: 10px; min-width: 0; }
.ph-title { flex: 0 1 auto; font-size: 15px; font-weight: 600; color: #111827; min-width: 40px; }
.ph-sub { flex: 0 3 auto; color: #6b7280; font-size: 12px; min-width: 0; }
.ph-lock { flex: none; }
.ph-status { display: flex; align-items: center; gap: 8px; margin-top: 8px; font-size: 13px; color: #4b5563; min-width: 0; }
.ph-status b { flex: none; font-weight: 600; }
.ph-meta { flex: none; color: #6b7280; font-variant-numeric: tabular-nums; }
.ph-meta::before { content: '·'; margin-right: 8px; color: #d1d5db; }
.ph-msg { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: #374151; }
.ph-msg::before { content: '—'; margin-right: 8px; color: #d1d5db; }
.st-ok b, .st-ok .el-icon { color: #16a34a; }
.st-run b, .st-run .el-icon { color: #2563eb; }
.st-next b, .st-next .el-icon { color: #2563eb; }
.st-warn b, .st-warn .el-icon { color: #d97706; }
.st-err b, .st-err .el-icon { color: #dc2626; }
.st-err .ph-msg { color: #b91c1c; }
.st-muted b, .st-muted .el-icon { color: #9ca3af; }
.stderr {
  margin: 8px 0 0; padding: 8px 10px; border-radius: 6px; background: #fef2f2; color: #991b1b;
  font-family: var(--mono); font-size: 12px; white-space: pre-wrap; word-break: break-all;
}
.ph-desc { margin-top: 6px; font-size: 12px; color: #6b7280; }
.ph-cmds { margin-top: 10px; }
.ph-cmds-label { display: flex; align-items: center; gap: 6px; margin-bottom: 4px; font-size: 12px; color: #6b7280; }

/* 日志窗口：深色终端样式，自带工具栏 */
.term { flex: 1 1 0; min-height: 240px; display: flex; flex-direction: column; margin: 0 12px 12px; border-radius: 8px; overflow: hidden; background: #0b1020; }
.term-bar {
  flex: none; display: flex; align-items: center; gap: 2px; height: 36px; padding: 0 8px;
  background: #111827; border-bottom: 1px solid #1f2937; font-size: 12px; color: #9ca3af;
}
.seg { display: inline-flex; padding: 2px; border-radius: 6px; background: #1f2937; }
.seg button { border: 0; padding: 3px 10px; border-radius: 4px; background: transparent; color: #9ca3af; font-size: 12px; cursor: pointer; }
.seg button.on { background: #374151; color: #f9fafb; }
.term-count { margin-left: 10px; color: #6b7280; font-variant-numeric: tabular-nums; }
.tg {
  display: inline-flex; align-items: center; gap: 6px; border: 0; padding: 4px 8px; border-radius: 4px;
  background: transparent; color: #6b7280; font-size: 12px; cursor: pointer;
}
.tg::before { content: ''; width: 6px; height: 6px; border-radius: 50%; background: #4b5563; }
.tg.on { color: #e5e7eb; }
.tg.on::before { background: #22c55e; }
.tg.icon::before { display: none; }
.tg.icon { color: #9ca3af; font-size: 14px; }
.tg:hover { background: #1f2937; color: #f3f4f6; }
.term-log { flex: 1 1 0; min-height: 200px; }
.term :deep(.log-box) { border-radius: 0; }

.dlg-label { margin: 12px 0 4px; font-size: 12px; color: #6b7280; }
</style>
