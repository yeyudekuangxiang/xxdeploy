<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage, ElMessageBox } from 'element-plus'
import { ArrowDown, Download, MoreFilled, Plus, Search, Upload, VideoPlay } from '@element-plus/icons-vue'
import { api, download, errMsg, urls } from '../api'
import type { PipelineSummary, Template } from '../types'
import { fmtShort, fmtTime, serverAddress } from '../utils'
import StatusTag from '../components/StatusTag.vue'
import StartExecutionDialog from '../components/StartExecutionDialog.vue'

const router = useRouter()
const list = ref<PipelineSummary[]>([])
const templates = ref<Template[]>([])
const loading = ref(false)
const keyword = ref('')
const startFor = ref<PipelineSummary | null>(null)
const startVisible = ref(false)
const fileInput = ref<HTMLInputElement>()

const filtered = computed(() => {
  const k = keyword.value.trim().toLowerCase()
  if (!k) return list.value
  return list.value.filter((p) =>
    [p.name, p.description, p.server?.name, p.server?.host, p.target.serviceName].some((x) => (x || '').toLowerCase().includes(k)),
  )
})

async function load() {
  loading.value = true
  try {
    list.value = await api.listPipelines()
  } catch (e) {
    ElMessage.error(errMsg(e))
  } finally {
    loading.value = false
  }
}

onMounted(async () => {
  load()
  try {
    templates.value = await api.templates()
  } catch {
    /* 忽略 */
  }
})

function onCreate(cmd: string) {
  if (cmd === 'blank') router.push({ name: 'pipeline-new' })
  else router.push({ name: 'pipeline-new', query: { template: cmd } })
}

function openStart(p: PipelineSummary) {
  const open = p.runningExecutionId || p.openExecution?.id
  if (open) {
    router.push({ name: 'execution', params: { id: open } })
    return
  }
  startFor.value = p
  startVisible.value = true
}

async function onMore(cmd: string, p: PipelineSummary) {
  try {
    if (cmd === 'copy') {
      const c = await api.copyPipeline(p.id)
      ElMessage.success(`已复制为「${c.name}」`)
      load()
    } else if (cmd === 'export') {
      download(urls.exportPipeline(p.id))
    } else if (cmd === 'delete') {
      await ElMessageBox.confirm(`确定删除流程「${p.name}」？执行历史会保留。`, '删除流程', { type: 'warning', confirmButtonText: '删除' })
      await api.deletePipeline(p.id)
      ElMessage.success('已删除')
      load()
    }
  } catch (e) {
    if (e !== 'cancel' && e !== 'close') ElMessage.error(errMsg(e))
  }
}

async function onImportFile(ev: Event) {
  const input = ev.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  try {
    const text = await file.text()
    const r = await api.importPipelines(text)
    ElMessage.success(`已导入 ${r.count} 个流程`)
    if (r.warnings?.length) ElMessageBox.alert(r.warnings.join('\n'), '导入提示', { type: 'warning' })
    load()
  } catch (e) {
    ElMessage.error(errMsg(e))
  }
}


</script>

<template>
  <div class="page">
    <div class="page-header">
      <h2>发布流程</h2>
      <span class="spacer" />
      <el-input v-model="keyword" :prefix-icon="Search" placeholder="搜索名称、服务器、服务" clearable style="width: 240px" />
      <el-button :icon="Upload" @click="fileInput?.click()">导入</el-button>
      <el-button :icon="Download" :disabled="!list.length" @click="download(urls.exportAll())">导出全部</el-button>
      <el-dropdown trigger="click" @command="onCreate">
        <el-button type="primary" :icon="Plus">新建流程<el-icon class="el-icon--right"><ArrowDown /></el-icon></el-button>
        <template #dropdown>
          <el-dropdown-menu>
            <el-dropdown-item v-for="t in templates" :key="t.id" :command="t.id">从模板：{{ t.name }}</el-dropdown-item>
            <el-dropdown-item command="blank" divided>空白流程</el-dropdown-item>
          </el-dropdown-menu>
        </template>
      </el-dropdown>
      <input ref="fileInput" type="file" accept=".json,application/json" hidden @change="onImportFile" />
    </div>

    <el-card shadow="never">
      <el-table v-loading="loading" :data="filtered" empty-text="还没有流程，点击右上角「新建流程」从模板开始">
        <el-table-column label="名称" min-width="240">
          <template #default="{ row }">
            <router-link :to="{ name: 'pipeline-edit', params: { id: row.id } }" class="name-link">{{ row.name }}</router-link>
            <el-tag v-if="!row.enabled" size="small" type="info" style="margin-left: 6px">已禁用</el-tag>
            <div v-if="row.description" class="muted ellipsis">{{ row.description }}</div>
          </template>
        </el-table-column>
        <el-table-column label="目标服务器" min-width="200">
          <template #default="{ row }">
            <template v-if="row.server">
              <div>{{ row.server.name }}</div>
              <div class="muted mono ellipsis" :title="serverAddress(row.server)">{{ serverAddress(row.server) }}</div>
            </template>
            <span v-else class="muted">未选择</span>
          </template>
        </el-table-column>
        <el-table-column label="步骤" width="80" align="center">
          <template #default="{ row }">
            <span :title="row.enabledStepCount === row.stepCount ? `${row.stepCount} 个步骤` : `${row.enabledStepCount} 个启用，共 ${row.stepCount} 个`">
              {{ row.enabledStepCount }}<span v-if="row.enabledStepCount !== row.stepCount" class="muted"> / {{ row.stepCount }}</span>
            </span>
          </template>
        </el-table-column>
        <el-table-column label="最近执行" min-width="190">
          <template #default="{ row }">
            <div class="last">
              <template v-if="row.runningExecutionId">
                <router-link :to="{ name: 'execution', params: { id: row.runningExecutionId } }"><StatusTag status="running" /></router-link>
              </template>
              <template v-else-if="row.openExecution">
                <router-link :to="{ name: 'execution', params: { id: row.openExecution.id } }" title="有一次执行还没有完成，点击继续">
                  <el-tag size="small" type="warning" effect="light">未完成 {{ row.openExecution.doneSteps }}/{{ row.openExecution.totalSteps }}</el-tag>
                </router-link>
                <span class="muted" :title="fmtTime(row.openExecution.createdAt)">{{ fmtShort(row.openExecution.createdAt) }}</span>
              </template>
              <template v-else-if="row.lastExecution">
                <router-link :to="{ name: 'execution', params: { id: row.lastExecution.id } }"><StatusTag :status="row.lastExecution.status" /></router-link>
                <span class="muted" :title="fmtTime(row.lastExecution.createdAt)">{{ fmtShort(row.lastExecution.createdAt) }}</span>
              </template>
              <span v-else class="muted">从未执行</span>
            </div>
          </template>
        </el-table-column>
        <el-table-column label="更新时间" width="120">
          <template #default="{ row }"><span class="muted" :title="fmtTime(row.updatedAt)">{{ fmtShort(row.updatedAt) }}</span></template>
        </el-table-column>
        <el-table-column label="操作" width="220" fixed="right">
          <template #default="{ row }">
            <div class="row-ops">
              <el-button size="small" :type="row.openExecution || row.runningExecutionId ? 'warning' : 'primary'" :icon="VideoPlay" :disabled="!row.enabled" @click="openStart(row)">
                {{ row.runningExecutionId ? '查看' : row.openExecution ? '继续执行' : '执行' }}
              </el-button>
              <el-button size="small" @click="router.push({ name: 'pipeline-edit', params: { id: row.id } })">编辑</el-button>
              <el-dropdown trigger="click" @command="(c: string) => onMore(c, row)">
                <el-button size="small" :icon="MoreFilled" aria-label="更多操作" />
                <template #dropdown>
                  <el-dropdown-menu>
                    <el-dropdown-item command="copy">复制</el-dropdown-item>
                    <el-dropdown-item command="export">导出 JSON</el-dropdown-item>
                    <el-dropdown-item command="delete" divided><span style="color: #dc2626">删除</span></el-dropdown-item>
                  </el-dropdown-menu>
                </template>
              </el-dropdown>
            </div>
          </template>
        </el-table-column>
      </el-table>
    </el-card>

    <StartExecutionDialog v-if="startFor" v-model="startVisible" :pipeline-id="startFor.id" :pipeline-name="startFor.name" />
  </div>
</template>

<style scoped>
.name-link { font-weight: 600; color: #1d4ed8; text-decoration: none; }
.name-link:hover { text-decoration: underline; }
a { text-decoration: none; }
.last { display: flex; align-items: center; gap: 8px; white-space: nowrap; }
</style>
