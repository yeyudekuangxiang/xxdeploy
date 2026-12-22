<script setup lang="ts">
import type { DryRunItem } from '../types'
import CommandList from './CommandList.vue'

defineProps<{ items: DryRunItem[]; loading?: boolean }>()
const visible = defineModel<boolean>({ required: true })
</script>

<template>
  <el-dialog v-model="visible" title="试运行：每一步将执行的命令（不会执行）" width="1000px" top="5vh">
    <div v-loading="loading" class="dry">
      <el-alert type="info" :closable="false" show-icon style="margin-bottom: 12px"
        title="按当前配置解析出的命令，敏感变量显示为 ***；执行 ID 与时间为预览占位值。预置步骤还会自动做检查、汇总和成败判断。" />
      <div v-for="(it, i) in items" :key="it.stepId" class="item" :class="{ disabled: !it.enabled }">
        <div class="head">
          <b>{{ i + 1 }}. {{ it.name }}</b>
          <el-tag size="small" :type="it.kind === 'remote' ? 'success' : 'primary'" effect="light">{{ it.actionLabel }}</el-tag>
          <span class="muted">{{ it.location }}</span>
          <el-tag v-if="!it.enabled" size="small" type="info">已禁用（跳过）</el-tag>
          <el-tag v-if="it.confirm" size="small" type="warning">执行前确认</el-tag>
          <span class="muted">超时 {{ it.timeoutSec }}s</span>
        </div>
        <el-alert v-if="it.error" type="error" :closable="false" :title="it.error" style="margin-bottom: 6px" />
        <CommandList :commands="it.commands" :server="it.kind === 'remote' ? it.location : ''" />
      </div>
    </div>
  </el-dialog>
</template>

<style scoped>
.dry { max-height: 74vh; overflow: auto; }
.item { padding: 10px 0 14px; border-bottom: 1px solid #f0f0f0; }
.item.disabled { opacity: 0.55; }
.head { display: flex; align-items: center; gap: 8px; margin-bottom: 6px; flex-wrap: wrap; }
</style>
