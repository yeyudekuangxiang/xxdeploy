<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { Download, Refresh } from '@element-plus/icons-vue'
import { api, download, errMsg, urls } from '../api'
import type { Execution, PipelineSummary } from '../types'
import { durationBetween, fmtDuration, fmtShort, fmtTime, statusMeta } from '../utils'
import StatusTag from '../components/StatusTag.vue'

const route = useRoute()
const router = useRouter()
const items = ref<Execution[]>([])
const total = ref(0)
const loading = ref(false)
const pipelines = ref<PipelineSummary[]>([])
const pipelineId = ref(typeof route.query.pipelineId === 'string' ? route.query.pipelineId : '')
const status = ref('')
const open = ref('')
const page = ref(1)
const pageSize = 20

async function load() {
  loading.value = true
  try {
    const r = await api.listExecutions({ pipelineId: pipelineId.value, status: status.value, open: open.value, limit: pageSize, offset: (page.value - 1) * pageSize })
    items.value = r.items
    total.value = r.total
  } catch (e) {
    ElMessage.error(errMsg(e))
  } finally {
    loading.value = false
  }
}

onMounted(async () => {
  load()
  try {
    pipelines.value = await api.listPipelines()
  } catch {
    /* 忽略 */
  }
})
watch([pipelineId, status, open], () => {
  page.value = 1
  load()
})
</script>

<template>
  <div class="page">
    <div class="page-header">
      <h2>执行历史</h2>
      <span class="spacer" />
      <el-select v-model="pipelineId" clearable placeholder="全部流程" style="width: 220px">
        <el-option v-for="p in pipelines" :key="p.id" :label="p.name" :value="p.id" />
      </el-select>
      <el-select v-model="open" clearable placeholder="全部执行" style="width: 120px">
        <el-option label="未结束" value="1" />
        <el-option label="已结束" value="0" />
      </el-select>
      <el-select v-model="status" clearable placeholder="全部状态" style="width: 130px">
        <el-option v-for="(m, k) in statusMeta" :key="k" :label="m.label" :value="k" v-show="k !== 'skipped'" />
      </el-select>
      <el-button :icon="Refresh" @click="load">刷新</el-button>
    </div>
    <el-card shadow="never">
      <el-table v-loading="loading" :data="items" empty-text="暂无执行记录" @row-dblclick="(row: Execution) => router.push({ name: 'execution', params: { id: row.id } })">
        <el-table-column label="流程" min-width="200">
          <template #default="{ row }">
            <router-link :to="{ name: 'execution', params: { id: row.id } }" class="link" :title="`执行 ID：${row.id}　触发人：${row.triggeredBy || '-'}`">{{ row.pipelineName }}</router-link>
          </template>
        </el-table-column>
        <el-table-column label="版本" width="90">
          <template #default="{ row }">{{ row.version || '-' }}</template>
        </el-table-column>
        <el-table-column label="状态" width="150">
          <template #default="{ row }">
            <div class="state">
              <el-tag v-if="!row.closed && !row.active" size="small" type="warning" effect="light">未完成</el-tag>
              <StatusTag v-else :status="row.status" :active="row.active" :waiting="!!row.waitingStepId" />
              <span class="muted">{{ row.totalSteps ? `${row.doneSteps}/${row.totalSteps}` : '' }}</span>
            </div>
          </template>
        </el-table-column>
        <el-table-column label="说明" min-width="160">
          <template #default="{ row }">
            <div v-if="row.failedStepName" class="ellipsis fail" :title="`失败步骤：${row.failedStepName}`">失败：{{ row.failedStepName }}</div>
            <div v-else-if="row.note" class="muted ellipsis" :title="row.note">{{ row.note }}</div>
            <span v-else class="muted">-</span>
          </template>
        </el-table-column>
        <el-table-column label="开始" width="110">
          <template #default="{ row }"><span class="muted" :title="fmtTime(row.startedAt || row.createdAt)">{{ fmtShort(row.startedAt || row.createdAt) }}</span></template>
        </el-table-column>
        <el-table-column label="耗时" width="80">
          <!-- 未结束且没在执行的，结束时间未知，不显示一个随等待时间增长的数字 -->
          <template #default="{ row }">{{ row.startedAt && (row.active || row.endedAt) ? fmtDuration(durationBetween(row.startedAt, row.active ? null : row.endedAt)) : '-' }}</template>
        </el-table-column>
        <el-table-column label="操作" width="150" fixed="right">
          <template #default="{ row }">
            <div class="row-ops">
              <el-button size="small" :type="!row.closed ? 'warning' : undefined" @click="router.push({ name: 'execution', params: { id: row.id } })">{{ row.closed ? '详情' : '继续' }}</el-button>
              <el-button size="small" :icon="Download" @click="download(urls.executionLog(row.id))">日志</el-button>
            </div>
          </template>
        </el-table-column>
      </el-table>
      <div class="pager">
        <el-pagination v-model:current-page="page" :page-size="pageSize" :total="total" layout="total, prev, pager, next" @current-change="load" />
      </div>
    </el-card>
  </div>
</template>

<style scoped>
.link { color: #1d4ed8; text-decoration: none; font-weight: 600; }
.link:hover { text-decoration: underline; }
.state { display: flex; align-items: center; gap: 8px; white-space: nowrap; }
.fail { color: #dc2626; }
.pager { display: flex; justify-content: flex-end; margin-top: 12px; }
</style>
