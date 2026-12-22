<script setup lang="ts">
import { computed } from 'vue'
import { CircleCheckFilled, CircleCloseFilled, RemoveFilled, WarningFilled } from '@element-plus/icons-vue'
import type { CheckResult } from '../types'

const props = defineProps<{ results: CheckResult[]; loading?: boolean }>()
const emit = defineEmits<{ (e: 'rerun'): void }>()
const visible = defineModel<boolean>({ required: true })

const summary = computed(() => {
  const fail = props.results.filter((r) => r.status === 'fail').length
  const warn = props.results.filter((r) => r.status === 'warn').length
  return { fail, warn }
})
const color = { ok: '#16a34a', warn: '#d97706', fail: '#dc2626', skip: '#9ca3af' }
</script>

<template>
  <el-dialog v-model="visible" title="执行前预检" width="760px" top="8vh">
    <div v-loading="loading" element-loading-text="正在检查本地命令与目标服务器……" class="pf">
      <el-alert v-if="!loading && results.length" :type="summary.fail ? 'error' : summary.warn ? 'warning' : 'success'" :closable="false" show-icon
        :title="summary.fail ? `${summary.fail} 项未通过，${summary.warn} 项警告` : summary.warn ? `全部可用，${summary.warn} 项警告` : '全部检查通过'"
        style="margin-bottom: 10px" />
      <div v-for="(r, i) in results" :key="i" class="row">
        <el-icon :color="color[r.status]" size="18">
          <CircleCheckFilled v-if="r.status === 'ok'" />
          <WarningFilled v-else-if="r.status === 'warn'" />
          <CircleCloseFilled v-else-if="r.status === 'fail'" />
          <RemoveFilled v-else />
        </el-icon>
        <div class="name">{{ r.name }}</div>
        <div class="detail">{{ r.detail }}</div>
      </div>
    </div>
    <template #footer>
      <el-button @click="visible = false">关闭</el-button>
      <el-button type="primary" :loading="loading" @click="emit('rerun')">重新检查</el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.pf { min-height: 160px; max-height: 66vh; overflow: auto; }
.row { display: grid; grid-template-columns: 24px 180px 1fr; gap: 8px; padding: 8px 4px; border-bottom: 1px dashed #eee; align-items: start; }
.name { font-weight: 500; }
.detail { white-space: pre-wrap; color: #374151; font-size: 13px; word-break: break-all; }
</style>
