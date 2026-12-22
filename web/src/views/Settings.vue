<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Delete, Plus } from '@element-plus/icons-vue'
import { api, errMsg } from '../api'
import type { Settings, SettingsResponse } from '../types'
import { copyText, deepClone } from '../utils'

const data = ref<SettingsResponse | null>(null)
const form = ref<Settings | null>(null)
const saving = ref(false)
const newLogin = ref('')

const status = computed(() => Object.fromEntries((data.value?.credentials || []).map((c) => [c.name, c])))
const credHint = computed(() =>
  data.value?.info.desktop
    ? '流程变量可以引用这里的凭据：只保存环境变量名，值来自环境变量。macOS 桌面版启动时读取登录 shell 的环境（~/.zprofile、~/.zshrc 中 export 的变量），Windows 用 setx 设置；修改后重启 xxdeploy 生效。服务器的登录密码和私钥请在「服务器」页面配置。'
    : '流程变量可以引用这里的凭据：只保存环境变量名，值在启动 xxdeploy 前通过环境变量提供（例如 export SVN_PASSWORD=…，Windows 用 setx 后重新打开终端）。服务器的登录密码和私钥请在「服务器」页面配置。',
)

async function openFolder(dir: 'data' | 'logs' | 'work') {
  try {
    await api.openFolder(dir)
  } catch (e) {
    ElMessage.error(errMsg(e))
  }
}

async function load() {
  try {
    data.value = await api.getSettings()
    form.value = deepClone(data.value.settings)
  } catch (e) {
    ElMessage.error(errMsg(e))
  }
}
onMounted(load)

function addCred() {
  form.value!.credentials.push({ name: '', type: 'secret', envVar: '', description: '' })
}

async function save() {
  if (!form.value) return
  saving.value = true
  try {
    data.value = await api.putSettings(form.value)
    form.value = deepClone(data.value.settings)
    ElMessage.success(data.value.info.restartRequired ? '已保存；监听地址需重启 xxdeploy 后生效' : '已保存')
  } catch (e) {
    ElMessage.error(errMsg(e))
  } finally {
    saving.value = false
  }
}

async function rotate() {
  try {
    await ElMessageBox.confirm('重新生成后，旧的登录链接和其他浏览器中的登录状态都会失效。继续？', '重新生成访问令牌', { type: 'warning' })
  } catch {
    return
  }
  try {
    const r = await api.rotateToken()
    newLogin.value = r.loginUrl
    ElMessage.success(data.value?.info.desktop ? '已重新生成，当前窗口已自动使用新令牌' : '已重新生成，当前浏览器已自动使用新令牌')
  } catch (e) {
    ElMessage.error(errMsg(e))
  }
}

async function copyLogin() {
  if (await copyText(newLogin.value)) ElMessage.success('已复制')
}
</script>

<template>
  <div class="page" v-loading="!form">
    <div class="page-header">
      <h2>设置</h2>
      <span class="spacer" />
      <el-button type="primary" :loading="saving" @click="save">保存设置</el-button>
    </div>
    <template v-if="form && data">
      <el-alert v-if="data.info.restartRequired" type="warning" show-icon :closable="false" style="margin-bottom: 14px"
        :title="`监听地址已改为 ${data.settings.listenAddr}，当前运行在 ${data.info.listenAddr}，重启 xxdeploy 后生效`" />
      <el-card shadow="never" class="section-card" header="服务与执行">
        <el-form label-width="140px" style="max-width: 860px">
          <el-form-item label="本地监听地址">
            <el-input v-model="form.listenAddr" class="mono" style="width: 260px" />
            <div v-if="data.info.desktop" class="form-hint" style="width: 100%">
              桌面版每次启动自动选择空闲端口（当前 {{ data.info.listenAddr }}），这里的地址只对浏览器版（命令行启动的 xxdeploy）生效。
            </div>
            <div v-else class="form-hint">只允许回环地址（127.0.0.1 / localhost / ::1），修改后重启生效。启动参数 <code>-listen</code> 优先。</div>
          </el-form-item>
          <el-form-item label="日志目录">
            <el-input v-model="form.logDir" class="mono" :placeholder="data.info.defaultLogDir" />
            <div class="form-hint">每次执行的日志存放在 <code>日志目录/执行ID/</code> 下。留空使用默认目录；修改只影响之后新建的执行。</div>
          </el-form-item>
          <el-form-item label="工作目录">
            <el-input v-model="form.workRoot" class="mono" :placeholder="data.info.defaultWorkRoot" />
            <div class="form-hint">
              每次执行在 <code>工作目录/执行ID/</code> 下拉取代码、发布、打包，互不影响；代码仓库的本机缓存在 <code>工作目录/.repos/</code>。
              留空使用默认目录（当前：{{ data.info.effectiveWorkRoot }}）。代码较大时可改到空间充足的磁盘。
            </div>
          </el-form-item>
          <el-form-item label="保留执行目录">
            <el-input-number :model-value="form.keepWorkDirs ?? data.info.keepWorkDirs" :min="0" :max="1000"
              @update:model-value="(v: number | undefined) => (form!.keepWorkDirs = v ?? 0)" />
            <span class="muted" style="margin-left: 8px">次（每个流程保留最近几次执行的工作目录，更早的自动删除；0 表示不删除）</span>
          </el-form-item>
          <el-form-item label="SSH 连接超时">
            <el-input-number v-model="form.sshConnectTimeout" :min="1" :max="300" /> <span class="muted" style="margin-left: 8px">秒（ConnectTimeout）</span>
          </el-form-item>
          <el-form-item label="默认步骤超时">
            <el-input-number v-model="form.defaultTimeoutSec" :min="1" :max="604800" :step="60" /> <span class="muted" style="margin-left: 8px">秒，步骤未单独设置时使用</span>
          </el-form-item>
          <el-form-item label="额外 known_hosts">
            <el-input v-model="form.knownHostsFile" class="mono" placeholder="可选；系统的 ~/.ssh/known_hosts 总会被读取" />
            <div class="form-hint">始终校验主机密钥：服务器的指纹在「服务器」页面测试连接时核对并信任；本机 known_hosts 中已有的主机直接通过。xxdeploy 不会修改 known_hosts。</div>
          </el-form-item>
          <el-form-item label="操作人名称">
            <el-input v-model="form.operatorName" style="width: 260px" :placeholder="`默认使用系统用户：${data.info.operator}`" />
            <div class="form-hint" style="width: 100%">记录在执行历史的“触发人”和确认日志中。</div>
          </el-form-item>
        </el-form>
      </el-card>

      <el-card shadow="never" class="section-card">
        <template #header>
          <div class="card-title">凭据引用 <span class="spacer" /><el-button size="small" :icon="Plus" @click="addCred">添加凭据</el-button></div>
        </template>
        <el-alert type="info" :closable="false" show-icon style="margin-bottom: 10px" :title="credHint" />
        <el-table :data="form.credentials" size="small" empty-text="暂无凭据">
          <el-table-column label="引用名" width="180">
            <template #default="{ row }"><el-input v-model="row.name" size="small" class="mono" placeholder="prod-key" /></template>
          </el-table-column>
          <el-table-column label="环境变量名" min-width="240">
            <template #default="{ row }">
              <el-input v-model="row.envVar" size="small" class="mono" placeholder="SVN_PASSWORD" />
            </template>
          </el-table-column>
          <el-table-column label="说明" min-width="160">
            <template #default="{ row }"><el-input v-model="row.description" size="small" /></template>
          </el-table-column>
          <el-table-column label="状态" width="200">
            <template #default="{ row }">
              <el-tag v-if="status[row.name]" :type="status[row.name].ready ? 'success' : 'danger'" size="small" :title="status[row.name].detail">
                {{ status[row.name].ready ? '就绪' : '未就绪' }}
              </el-tag>
              <span v-else class="muted">保存后检查</span>
              <div v-if="status[row.name] && !status[row.name].ready" class="muted ellipsis" :title="status[row.name].detail">{{ status[row.name].detail }}</div>
            </template>
          </el-table-column>
          <el-table-column width="56" align="center">
            <template #default="{ $index }"><el-button :icon="Delete" size="small" text type="danger" @click="form!.credentials.splice($index, 1)" /></template>
          </el-table-column>
        </el-table>
      </el-card>

      <el-card shadow="never" class="section-card" header="访问控制">
        <p style="margin-top: 0">服务只监听本机回环地址，并要求访问令牌。令牌保存在 <code class="mono">{{ data.info.dataDir }}/token</code>。</p>
        <el-button type="warning" plain @click="rotate">重新生成访问令牌</el-button>
        <div v-if="newLogin" class="new-login">
          <span class="mono">{{ newLogin }}</span>
          <el-button size="small" link @click="copyLogin">复制</el-button>
        </div>
        <div class="muted" style="margin-top: 14px">数据目录：{{ data.info.dataDir }}　版本：{{ data.info.version }}{{ data.info.desktop ? '（桌面版）' : '' }}</div>
        <div v-if="data.info.desktop" class="desk-ops">
          <el-button size="small" @click="openFolder('data')">打开数据目录</el-button>
          <el-button size="small" @click="openFolder('logs')">打开日志目录</el-button>
          <el-button size="small" @click="openFolder('work')">打开工作目录</el-button>
        </div>
      </el-card>
    </template>
  </div>
</template>

<style scoped>
.mono :deep(input), .mono { font-family: var(--mono); }
.new-login { margin-top: 10px; padding: 8px 10px; background: #f3f4f6; border-radius: 6px; word-break: break-all; font-size: 12px; }
.desk-ops { margin-top: 10px; }
</style>
