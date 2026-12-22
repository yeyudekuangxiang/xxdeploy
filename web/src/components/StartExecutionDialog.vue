<script setup lang="ts">
import { ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage, ElMessageBox } from 'element-plus'
import { api, ApiError, errMsg } from '../api'

const props = defineProps<{ pipelineId: string; pipelineName: string }>()
const visible = defineModel<boolean>({ required: true })
const router = useRouter()
const version = ref('')
const busy = ref(false)

watch(visible, (v) => {
  if (v) version.value = ''
})

async function start() {
  busy.value = true
  try {
    const x = await api.createExecution(props.pipelineId, version.value.trim())
    visible.value = false
    router.push({ name: 'execution', params: { id: x.id } })
  } catch (e) {
    if (e instanceof ApiError && e.status === 409 && e.data?.executionId) {
      visible.value = false
      await ElMessageBox.confirm(`${e.message}。`, '该流程有未完成的执行', { confirmButtonText: '打开该执行', cancelButtonText: '关闭', type: 'warning' })
        .then(() => router.push({ name: 'execution', params: { id: e.data.executionId } }))
        .catch(() => {})
    } else {
      ElMessage.error(errMsg(e))
    }
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <el-dialog v-model="visible" title="创建执行" width="480px">
    <p style="margin-top: 0">流程：<b>{{ pipelineName }}</b></p>
    <el-form label-width="90px" @submit.prevent="start">
      <el-form-item label="版本标识">
        <el-input v-model="version" maxlength="100" placeholder="可选，如 r1234 / v2.3.1；留空时从 SVN 更新输出中提取" />
      </el-form-item>
    </el-form>
    <div class="muted">执行会保存当前流程配置的快照，之后修改流程不影响本次执行。创建后进入执行页面，按顺序逐步执行：每一步完成后查看输出，再点击「执行下一步」。</div>
    <template #footer>
      <el-button @click="visible = false">取消</el-button>
      <el-button type="primary" :loading="busy" @click="start">创建并进入</el-button>
    </template>
  </el-dialog>
</template>
