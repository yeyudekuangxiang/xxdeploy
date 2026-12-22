<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Connection, Delete, Edit, Lock, Plus } from '@element-plus/icons-vue'
import { api, errMsg } from '../api'
import type { Server, SudoMode } from '../types'
import { authMeta, serverAddress, sudoMeta } from '../utils'
import ServerDialog from '../components/ServerDialog.vue'

const list = ref<Server[]>([])
const loading = ref(false)
const editing = ref<Server | null>(null)
const dialogVisible = ref(false)
const autoTest = ref(false)

async function load() {
  loading.value = true
  try {
    list.value = await api.listServers()
  } catch (e) {
    ElMessage.error(errMsg(e))
  } finally {
    loading.value = false
  }
}
onMounted(load)

function openDialog(s: Server | null, test = false) {
  editing.value = s
  autoTest.value = test
  dialogVisible.value = true
}

async function remove(s: Server) {
  if (s.usedBy?.length) {
    ElMessage.warning(`以下流程正在使用该服务器，不能删除：${s.usedBy.join('、')}`)
    return
  }
  try {
    await ElMessageBox.confirm(`删除服务器「${s.name}」？保存的密码和私钥会一起删除。`, '删除服务器', { type: 'warning', confirmButtonText: '删除' })
    await api.deleteServer(s.id)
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
      <h2>服务器</h2>
      <span class="muted">在这里统一配置目标服务器与登录方式，新建流程时直接选择</span>
      <span class="spacer" />
      <el-button type="primary" :icon="Plus" @click="openDialog(null)">添加服务器</el-button>
    </div>
    <el-card shadow="never">
      <el-table v-loading="loading" :data="list" empty-text="还没有服务器，点击右上角「添加服务器」">
        <el-table-column label="名称" min-width="140">
          <template #default="{ row }">
            <a class="name" @click="openDialog(row)">{{ row.name }}</a>
            <div v-if="row.description" class="muted ellipsis" :title="row.description">{{ row.description }}</div>
          </template>
        </el-table-column>
        <el-table-column label="地址" min-width="180">
          <template #default="{ row }"><span class="cmd-inline">{{ serverAddress(row) }}</span></template>
        </el-table-column>
        <el-table-column label="登录方式" width="130">
          <template #default="{ row }">
            <el-tag size="small" effect="plain">{{ authMeta[row.authType as Server['authType']]?.label || row.authType }}</el-tag>
            <div v-if="row.authType === 'key' && row.keyPath" class="muted ellipsis mono" :title="row.keyPath">{{ row.keyPath }}</div>
            <div v-else-if="row.authType === 'key' && row.hasKeyContent" class="muted">已保存私钥内容</div>
            <div v-if="row.sudoMode" class="muted" title="sudo 需要密码时由 xxdeploy 自动输入">sudo：{{ sudoMeta[row.sudoMode as SudoMode].short }}</div>
          </template>
        </el-table-column>
        <el-table-column label="主机指纹" min-width="180">
          <template #default="{ row }">
            <span v-if="row.hostKeyFingerprint" class="fp" :title="row.hostKeyFingerprint">
              <el-icon color="#16a34a"><Lock /></el-icon><span class="mono ellipsis">{{ row.hostKeyFingerprint }}</span>
            </span>
            <el-tag v-else size="small" type="warning" effect="plain">未确认，请测试连接</el-tag>
          </template>
        </el-table-column>
        <el-table-column label="使用的流程" min-width="140">
          <template #default="{ row }">
            <span v-if="row.usedBy?.length" class="ellipsis" :title="row.usedBy.join('、')">{{ row.usedBy.join('、') }}</span>
            <span v-else class="muted">未使用</span>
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
    <ServerDialog v-model="dialogVisible" :server="editing" :auto-test="autoTest" @saved="load" />
  </div>
</template>

<style scoped>
.name { font-weight: 600; color: #1d4ed8; cursor: pointer; }
.fp { display: inline-flex; align-items: center; gap: 4px; max-width: 100%; font-size: 12px; }
</style>
