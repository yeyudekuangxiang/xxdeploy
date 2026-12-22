<script setup lang="ts">
import { computed } from 'vue'
import { Loading } from '@element-plus/icons-vue'
import type { RunStatus } from '../types'
import { statusMeta } from '../utils'

const props = defineProps<{ status: RunStatus; active?: boolean; waiting?: boolean; ignored?: boolean; size?: 'small' | 'default' }>()

const meta = computed(() => {
  if (props.waiting) return { label: '等待确认', tag: 'warning' as const }
  if (props.active && props.status !== 'running') return { label: '执行中', tag: 'primary' as const }
  if (props.ignored) return { label: '失败（已忽略）', tag: 'warning' as const }
  return statusMeta[props.status] || { label: props.status, tag: 'info' as const }
})
const spinning = computed(() => !props.waiting && (props.status === 'running' || props.active))
</script>

<template>
  <el-tag :type="meta.tag" :size="size || 'small'" effect="light" disable-transitions>
    <span class="st">
      <el-icon v-if="spinning" class="is-loading"><Loading /></el-icon>{{ meta.label }}
    </span>
  </el-tag>
</template>

<style scoped>
.st { display: inline-flex; align-items: center; gap: 4px; }
</style>
