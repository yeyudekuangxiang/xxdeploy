<script setup lang="ts">
// 固定行高的虚拟列表：只渲染可见行，十万行输出也不卡页面。
// 窗口大小固定（由外层决定），内容超出时出现滚动条；跟随模式下有新日志自动滚到最后一行。
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { fmtClock, logKindLabel } from '../utils'
import type { LogKind } from '../types'

export interface ViewLine {
  key: string
  t?: string
  s: LogKind | 'head'
  m: string
  tag?: string
  /** 所属的步骤尝试（stepId#attempt），用于按步骤结果着色 */
  run?: string
}

// failed：失败的步骤尝试。很多工具（docker compose、git、dotnet）把进度和提示写到 stderr，
// 所以 stderr 只在失败的步骤中标红，其余时候按普通输出的颜色显示。
const props = withDefaults(
  defineProps<{ lines: ViewLine[]; showTime?: boolean; height?: string; follow?: boolean; live?: boolean; liveText?: string; emptyText?: string; failed?: Set<string> }>(),
  { showTime: true, height: '100%', follow: true, live: false, liveText: '执行中', emptyText: '暂无输出', failed: () => new Set<string>() },
)
const emit = defineEmits<{ (e: 'update:follow', v: boolean): void }>()

const ROW = 20
const OVERSCAN = 30
const box = ref<HTMLDivElement>()
const scrollTop = ref(0)
const viewH = ref(400)
// 停止跟随后新增的行数（显示「有新日志」按钮）
const unseenFrom = ref(-1)

const total = computed(() => props.lines.length + (props.live ? 1 : 0))
const range = computed(() => {
  const start = Math.max(0, Math.floor(scrollTop.value / ROW) - OVERSCAN)
  const end = Math.min(props.lines.length, Math.ceil((scrollTop.value + viewH.value) / ROW) + OVERSCAN)
  return { start, end }
})
const visible = computed(() => props.lines.slice(range.value.start, range.value.end))
const unseen = computed(() => (unseenFrom.value >= 0 ? Math.max(0, props.lines.length - unseenFrom.value) : 0))

function atBottom(el: HTMLDivElement) {
  return el.scrollHeight - el.scrollTop - el.clientHeight < ROW * 1.5
}

// 上次的滚动位置：只有向上滚动才暂停跟随。
// 窗口变矮（页面上方出现提示）时滚动位置不变但离底部变远，不能当成用户在往上翻。
let lastTop = 0

// 滚动到底部即恢复跟随，向上滚动即暂停跟随
function onScroll() {
  const el = box.value
  if (!el) return
  const top = el.scrollTop
  scrollTop.value = top
  if (atBottom(el)) {
    if (!props.follow) emit('update:follow', true)
  } else if (top < lastTop - 1 && props.follow) {
    emit('update:follow', false)
  }
  lastTop = top
}

function toBottom() {
  const el = box.value
  if (!el) return
  el.scrollTop = el.scrollHeight
  scrollTop.value = el.scrollTop
  lastTop = el.scrollTop
}

function resume() {
  emit('update:follow', true)
  nextTick(toBottom)
}

watch(
  () => total.value,
  () => {
    if (props.follow) nextTick(toBottom)
  },
)
watch(
  () => props.follow,
  (v) => {
    unseenFrom.value = v ? -1 : props.lines.length
    if (v) nextTick(toBottom)
  },
)
// 切换步骤 / 范围时行数可能变少
watch(
  () => props.lines.length,
  (n) => {
    if (unseenFrom.value > n) unseenFrom.value = n
  },
)

let ro: ResizeObserver | undefined
onMounted(() => {
  if (box.value) {
    viewH.value = box.value.clientHeight
    ro = new ResizeObserver(() => {
      if (!box.value) return
      viewH.value = box.value.clientHeight
      if (props.follow) toBottom()
    })
    ro.observe(box.value)
  }
  if (props.follow) nextTick(toBottom)
})
onBeforeUnmount(() => ro?.disconnect())

defineExpose({ toBottom })
</script>

<template>
  <div class="log-wrap" :style="{ height }">
    <div ref="box" class="log-box" @scroll="onScroll">
      <div v-if="!lines.length && !live" class="empty">{{ emptyText }}</div>
      <div class="spacer" :style="{ height: total * ROW + 'px' }">
        <div class="rows" :style="{ transform: `translateY(${range.start * ROW}px)` }">
          <div v-for="l in visible" :key="l.key" class="row" :class="['s-' + l.s, { bad: l.s === 'err' && !!l.run && failed.has(l.run) }]">
            <template v-if="l.s === 'head'">{{ l.m }}</template>
            <template v-else>
              <span v-if="showTime && l.t" class="ts">{{ fmtClock(l.t) }}</span>
              <span v-if="l.tag" class="tag">{{ l.tag }}</span>
              <span class="src">{{ logKindLabel[l.s as LogKind] || l.s }}</span>
              <span class="msg">{{ l.m }}</span>
            </template>
          </div>
        </div>
        <div v-if="live" class="row live" :style="{ top: lines.length * ROW + 'px' }">
          <span class="pulse" /><span class="msg">{{ liveText }}</span>
        </div>
      </div>
    </div>
    <transition name="fade">
      <button v-if="!follow && (unseen > 0 || live)" class="jump" type="button" @click="resume">
        {{ unseen > 0 ? `有 ${unseen} 行新日志，回到底部` : '回到底部并自动滚动' }} ↓
      </button>
    </transition>
  </div>
</template>

<style scoped>
.log-wrap { position: relative; min-height: 200px; }
.log-box {
  position: absolute;
  inset: 0;
  overflow: auto;
  overflow-anchor: none;
  background: #0b1020;
  color: #d1d5db;
  border-radius: 8px;
  font-family: var(--mono);
  font-size: 12.5px;
}
.spacer { position: relative; min-width: 100%; }
.rows { position: absolute; top: 0; left: 0; min-width: 100%; }
.row { height: 20px; line-height: 20px; white-space: pre; padding: 0 12px; }
.row:hover { background: rgba(255, 255, 255, 0.04); }
.ts { color: #6b7280; margin-right: 8px; }
.tag { color: #93c5fd; margin-right: 8px; }
.src { display: inline-block; width: 40px; color: #4b5563; font-family: -apple-system, 'PingFang SC', sans-serif; font-size: 11px; }
.s-err .msg { color: #cfc8bc; }
.s-err .src { color: #78716c; }
.s-err.bad .msg { color: #fca5a5; }
.s-err.bad .src { color: #ef4444; }
.s-sys .msg { color: #7dd3fc; }
.s-sys .src { color: #38bdf8; }
.s-info .msg { color: #f1f5f9; }
.s-info .src { color: #94a3b8; }
.s-ok .msg { color: #4ade80; font-weight: 600; }
.s-ok .src { color: #22c55e; }
.s-warn .msg { color: #fcd34d; }
.s-warn .src { color: #f59e0b; }
.s-fail .msg { color: #f87171; font-weight: 600; }
.s-fail .src { color: #ef4444; }
.s-out .msg { color: #cbd5e1; }
.s-head { color: #fbbf24; font-weight: 600; background: rgba(251, 191, 36, 0.08); }
.live { position: absolute; left: 0; display: flex; align-items: center; gap: 8px; color: #93c5fd; }
.pulse { width: 7px; height: 7px; border-radius: 50%; background: #60a5fa; animation: pulse 1s ease-in-out infinite; }
@keyframes pulse { 0%, 100% { opacity: 0.25; } 50% { opacity: 1; } }
.empty { position: absolute; inset: 0; display: flex; align-items: center; justify-content: center; color: #6b7280; }
.jump {
  position: absolute; right: 18px; bottom: 14px; z-index: 2;
  border: none; border-radius: 14px; padding: 5px 12px; cursor: pointer;
  background: #2563eb; color: #fff; font-size: 12px; box-shadow: 0 2px 8px rgba(0, 0, 0, 0.35);
}
.jump:hover { background: #1d4ed8; }
.fade-enter-active, .fade-leave-active { transition: opacity 0.15s; }
.fade-enter-from, .fade-leave-to { opacity: 0; }
</style>
