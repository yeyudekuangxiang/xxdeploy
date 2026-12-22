<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { CircleCheckFilled, Connection, Delete, Edit, Plus, WarningFilled } from '@element-plus/icons-vue'
import { api, errMsg } from '../api'
import type { Repository, RepoType, ToolInfo } from '../types'
import { repoAuthMeta } from '../utils'
import RepoDialog from '../components/RepoDialog.vue'

const list = ref<Repository[]>([])
const tools = ref<ToolInfo[]>([])
const loading = ref(false)
const editing = ref<Repository | null>(null)
const newType = ref<RepoType>('svn')
const dialogVisible = ref(false)
const autoTest = ref(false)

async function load() {
  loading.value = true
  try {
    list.value = await api.listRepos()
  } catch (e) {
    ElMessage.error(errMsg(e))
  } finally {
    loading.value = false
  }
}
onMounted(async () => {
  load()
  try {
    tools.value = (await api.tools()).filter((t) => t.name !== 'dotnet')
  } catch {
    /* 忽略 */
  }
})

function openDialog(r: Repository | null, test = false, type: RepoType = 'svn') {
  editing.value = r
  autoTest.value = test
  newType.value = type
  dialogVisible.value = true
}

async function remove(r: Repository) {
  if (r.usedBy?.length) {
    ElMessage.warning(`以下流程正在使用该代码仓库，不能删除：${r.usedBy.join('、')}`)
    return
  }
  try {
    await ElMessageBox.confirm(`删除代码仓库「${r.name}」？保存的密码和本机缓存会一起删除。`, '删除代码仓库', { type: 'warning', confirmButtonText: '删除' })
    await api.deleteRepo(r.id)
    ElMessage.success('已删除')
    load()
  } catch (e) {
    if (e !== 'cancel' && e !== 'close') ElMessage.error(errMsg(e))
  }
}
</script>

<template>
  <div class="page">
    <div class="page-header">
      <h2>代码仓库</h2>
      <span class="muted">统一配置 SVN / Git 仓库地址与账号，流程中「拉取代码」步骤直接选择</span>
      <span class="spacer" />
      <el-button :icon="Plus" @click="openDialog(null, false, 'git')">添加 Git 仓库</el-button>
      <el-button type="primary" :icon="Plus" @click="openDialog(null, false, 'svn')">添加 SVN 仓库</el-button>
    </div>
    <div v-if="tools.length" class="tools">
      <span v-for="t in tools" :key="t.name" class="tool" :title="t.found ? t.path : t.hint">
        <el-icon :color="t.found ? '#16a34a' : '#d97706'"><CircleCheckFilled v-if="t.found" /><WarningFilled v-else /></el-icon>
        本机 {{ t.name }}：<template v-if="t.found">{{ t.version || '已安装' }}</template><span v-else class="warn">未安装（{{ t.hint }}）</span>
      </span>
    </div>
    <el-card shadow="never">
      <el-table v-loading="loading" :data="list" empty-text="还没有代码仓库，点击右上角添加">
        <el-table-column label="名称" min-width="140">
          <template #default="{ row }">
            <a class="name" @click="openDialog(row)">{{ row.name }}</a>
            <div v-if="row.description" class="muted ellipsis" :title="row.description">{{ row.description }}</div>
          </template>
        </el-table-column>
        <el-table-column label="类型" width="70">
          <template #default="{ row }"><el-tag size="small" :type="row.type === 'git' ? 'warning' : 'primary'" effect="light">{{ row.type === 'git' ? 'Git' : 'SVN' }}</el-tag></template>
        </el-table-column>
        <el-table-column label="地址" min-width="220">
          <template #default="{ row }">
            <span class="cmd-inline ellipsis" :title="row.url">{{ row.url }}</span>
            <div v-if="row.type === 'git'" class="muted">默认分支：{{ row.branch || '远程默认分支' }}</div>
          </template>
        </el-table-column>
        <el-table-column label="登录方式" width="150">
          <template #default="{ row }">
            <el-tag size="small" effect="plain">{{ repoAuthMeta[row.authType as Repository['authType']]?.label || row.authType }}</el-tag>
            <div v-if="row.authType === 'password'" class="muted mono">{{ row.username }}</div>
            <div v-else-if="row.authType === 'key'" class="muted mono ellipsis" :title="row.keyPath">{{ row.keyPath }}</div>
          </template>
        </el-table-column>
        <el-table-column label="使用的流程" min-width="140">
          <template #default="{ row }">
            <div v-if="row.usedBy?.length" class="ellipsis" :title="row.usedBy.join('、')">{{ row.usedBy.join('、') }}</div>
            <span v-else class="muted">未使用</span>
            <div class="muted">{{ row.cached ? '本机已有缓存' : '尚未拉取' }}</div>
          </template>
        </el-table-column>
        <el-table-column label="操作" width="220" fixed="right">
          <template #default="{ row }">
            <div class="row-ops">
              <el-button size="small" :icon="Connection" @click="openDialog(row, true)">测试连接</el-button>
              <el-button size="small" :icon="Edit" @click="openDialog(row)">编辑</el-button>
              <el-tooltip content="删除"><el-button size="small" :icon="Delete" type="danger" plain aria-label="删除" @click="remove(row)" /></el-tooltip>
            </div>
          </template>
        </el-table-column>
      </el-table>
    </el-card>
    <div class="form-hint" style="margin-top: 10px">
      拉取代码时，每个仓库在本机工作目录的 .repos 下保留一份缓存（只有第一次需要完整下载），每次执行再复制一份到自己的目录，互不影响。
    </div>
    <RepoDialog v-model="dialogVisible" :repo="editing" :auto-test="autoTest" :type="newType" @saved="load" />
  </div>
</template>

<style scoped>
.name { font-weight: 600; color: #1d4ed8; cursor: pointer; }
.tools { display: flex; gap: 6px 24px; flex-wrap: wrap; margin: -4px 0 12px; font-size: 13px; color: #374151; }
.tool { display: inline-flex; align-items: center; gap: 4px; }
.warn { color: #b45309; }
</style>
