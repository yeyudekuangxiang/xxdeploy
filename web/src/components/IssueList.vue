<script setup lang="ts">
import { CircleCloseFilled, WarningFilled } from '@element-plus/icons-vue'
import type { Issue } from '../types'

defineProps<{ issues: Issue[] }>()
const emit = defineEmits<{ (e: 'pick', stepId: string): void }>()
</script>

<template>
  <ul class="issue-list">
    <li v-for="(i, idx) in issues" :key="idx" :class="{ clickable: !!i.stepId }" @click="i.stepId && emit('pick', i.stepId)">
      <el-icon :color="i.level === 'error' ? '#dc2626' : '#d97706'" style="margin-top: 2px">
        <CircleCloseFilled v-if="i.level === 'error'" /><WarningFilled v-else />
      </el-icon>
      <span>{{ i.message }}</span>
    </li>
  </ul>
</template>
