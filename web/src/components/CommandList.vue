<script setup lang="ts">
import type { PlanCmd } from '../types'

// light：浅色样式，放在深色日志窗口旁边时用，避免两个深色块挨在一起分不清
defineProps<{ commands: PlanCmd[]; server?: string; light?: boolean }>()

const whereLabel = (w: PlanCmd['where']) => (w === 'local' ? '本机' : w === 'remote' ? '服务器' : '内置')
</script>

<template>
  <div class="cmds" :class="{ light }">
    <div v-for="(c, i) in commands" :key="i" class="cmd">
      <span class="where" :class="c.where">{{ whereLabel(c.where) }}</span>
      <code class="text">{{ c.cmd }}</code>
      <span v-if="c.note" class="note"># {{ c.note }}</span>
    </div>
    <div v-if="!commands.length" class="muted">（没有命令）</div>
  </div>
</template>

<style scoped>
.cmds { background: #0f172a; border-radius: 6px; padding: 8px 10px; }
.cmd { display: flex; gap: 8px; align-items: baseline; font-family: var(--mono); font-size: 12.5px; line-height: 1.7; color: #e2e8f0; }
.where { flex: none; font-size: 11px; padding: 0 6px; border-radius: 3px; line-height: 18px; font-family: -apple-system, 'PingFang SC', sans-serif; }
.where.local { background: #1e3a8a; color: #bfdbfe; }
.where.remote { background: #14532d; color: #bbf7d0; }
.where.builtin { background: #3f3f46; color: #e4e4e7; }
.text { white-space: pre-wrap; word-break: break-all; color: #e2e8f0; }
.note { color: #94a3b8; flex: none; max-width: 40%; }

.light { background: #f8fafc; border: 1px solid #e5e7eb; }
.light .cmd, .light .text { color: #1f2937; }
.light .note { color: #6b7280; }
.light .where.local { background: #dbeafe; color: #1e40af; }
.light .where.remote { background: #dcfce7; color: #166534; }
.light .where.builtin { background: #f1f5f9; color: #475569; }
</style>
