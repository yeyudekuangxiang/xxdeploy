<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { onBeforeRouteLeave, useRoute, useRouter } from 'vue-router'
import { ElMessage, ElMessageBox } from 'element-plus'
import {
  ArrowDown, ArrowLeft, ArrowUp, CircleCheck, CopyDocument, Delete, Edit, Lock, Plus, Promotion, VideoPlay, View,
} from '@element-plus/icons-vue'
import { api, errMsg } from '../api'
import type { ActionTool, CheckResult, Credential, DryRunItem, Issue, Pipeline, Repository, Server, Step, Variable } from '../types'
import { authMeta, blankPipeline, builtinVars, deepClone, indexActions, normalizePipeline, randomId, serverAddress, sshModeTip, stepOutputs, stepSummary, uniqueName, usesSharedSSH } from '../utils'
import StepEditDialog from '../components/StepEditDialog.vue'
import IssueList from '../components/IssueList.vue'
import DryRunDialog from '../components/DryRunDialog.vue'
import PreflightDialog from '../components/PreflightDialog.vue'
import StartExecutionDialog from '../components/StartExecutionDialog.vue'
import ServerDialog from '../components/ServerDialog.vue'

const props = defineProps<{ id?: string }>()
const route = useRoute()
const router = useRouter()

const p = ref<Pipeline>(blankPipeline())
const savedJson = ref('')
const loading = ref(true)
const saving = ref(false)
const credentials = ref<Credential[]>([])
const servers = ref<Server[]>([])
const repos = ref<Repository[]>([])
const tools = ref<ActionTool[]>([])
const issues = ref<Issue[] | null>(null)
const validating = ref(false)

const idx = computed(() => indexActions(tools.value))
const isNew = computed(() => !props.id)
const dirty = computed(() => !loading.value && JSON.stringify(p.value) !== savedJson.value)
const server = computed(() => servers.value.find((s) => s.id === p.value.target.serverId) || null)
const needsServer = computed(() => p.value.steps.some((s) => s.enabled && idx.value.get(s.action)?.def.kind === 'remote'))
const stepIssues = computed(() => {
  const m: Record<string, Issue[]> = {}
  for (const i of issues.value || []) if (i.stepId) (m[i.stepId] ||= []).push(i)
  return m
})
const errorCount = computed(() => (issues.value || []).filter((i) => i.level === 'error').length)

async function loadServers() {
  try {
    servers.value = await api.listServers()
  } catch (e) {
    ElMessage.error(errMsg(e))
  }
}
async function loadRepos() {
  try {
    repos.value = await api.listRepos()
  } catch (e) {
    ElMessage.error(errMsg(e))
  }
}
// 步骤产生的变量（WorkProject、PublishDir 等），后续步骤可直接选择
const outputs = computed(() => stepOutputs(p.value.steps, idx.value))
// 新建流程时，拉取代码步骤只有一个同类型的仓库可选就直接选上
function autoPickRepos() {
  for (const s of p.value.steps) {
    const rp = idx.value.get(s.action)?.def.params.find((x) => x.type === 'repo')
    if (!rp || s.params[rp.key]) continue
    const list = repos.value.filter((r) => !rp.repoType || r.type === rp.repoType)
    if (list.length === 1) s.params[rp.key] = list[0].id
  }
}

async function load() {
  loading.value = true
  try {
    tools.value = await api.actions()
    if (props.id) {
      p.value = normalizePipeline(await api.getPipeline(props.id))
    } else if (typeof route.query.template === 'string') {
      const t = (await api.templates()).find((x) => x.id === route.query.template)
      if (!t) throw new Error('模板不存在')
      p.value = normalizePipeline(t.pipeline)
    } else {
      p.value = normalizePipeline({ ...blankPipeline(), name: '新建流程' })
    }
    await Promise.all([loadServers(), loadRepos()])
    if (isNew.value && !p.value.target.serverId && servers.value.length === 1) p.value.target.serverId = servers.value[0].id
    if (isNew.value) autoPickRepos()
    savedJson.value = isNew.value ? '' : JSON.stringify(p.value)
  } catch (e) {
    ElMessage.error(errMsg(e))
  } finally {
    loading.value = false
  }
  try {
    credentials.value = (await api.getSettings()).settings.credentials.filter((c) => c.type === 'secret')
  } catch {
    /* 忽略 */
  }
}

onMounted(load)

function beforeUnload(e: BeforeUnloadEvent) {
  if (dirty.value) e.preventDefault()
}
window.addEventListener('beforeunload', beforeUnload)
onBeforeUnmount(() => window.removeEventListener('beforeunload', beforeUnload))

onBeforeRouteLeave(async () => {
  if (!dirty.value) return true
  try {
    await ElMessageBox.confirm('有未保存的修改，确定离开？', '未保存', { type: 'warning', confirmButtonText: '离开', cancelButtonText: '留下' })
    return true
  } catch {
    return false
  }
})

async function save(): Promise<boolean> {
  if (!p.value.name.trim()) {
    ElMessage.warning('请填写流程名称')
    return false
  }
  saving.value = true
  try {
    if (isNew.value) {
      const created = normalizePipeline(await api.createPipeline(p.value))
      savedJson.value = JSON.stringify(created)
      p.value = created
      ElMessage.success('已创建')
      router.replace({ name: 'pipeline-edit', params: { id: created.id } })
      return true
    }
    const updated = normalizePipeline(await api.updatePipeline(p.value))
    p.value = updated
    savedJson.value = JSON.stringify(updated)
    await validate(true)
    return true
  } catch (e) {
    ElMessage.error(errMsg(e))
    return false
  } finally {
    saving.value = false
  }
}

async function validate(afterSave = false) {
  validating.value = true
  try {
    const r = await api.validate(p.value)
    issues.value = r.issues
    const errs = r.issues.filter((i) => i.level === 'error').length
    const warns = r.issues.length - errs
    const prefix = afterSave ? '已保存。' : ''
    if (errs) ElMessage.warning(`${prefix}校验发现 ${errs} 个错误、${warns} 个警告`)
    else if (warns) ElMessage.success(`${prefix}校验通过，有 ${warns} 个警告`)
    else ElMessage.success(`${prefix}校验通过`)
  } catch (e) {
    ElMessage.error(errMsg(e))
  } finally {
    validating.value = false
  }
}

// 试运行与预检
const dryVisible = ref(false)
const dryLoading = ref(false)
const dryItems = ref<DryRunItem[]>([])
async function dryRun() {
  dryVisible.value = true
  dryLoading.value = true
  try {
    dryItems.value = (await api.dryRun(p.value)).items
  } catch (e) {
    ElMessage.error(errMsg(e))
  } finally {
    dryLoading.value = false
  }
}
const pfVisible = ref(false)
const pfLoading = ref(false)
const pfResults = ref<CheckResult[]>([])
async function preflight() {
  pfVisible.value = true
  pfLoading.value = true
  pfResults.value = []
  try {
    pfResults.value = (await api.preflight(p.value)).results
  } catch (e) {
    ElMessage.error(errMsg(e))
  } finally {
    pfLoading.value = false
  }
}

const startVisible = ref(false)
async function execute() {
  if (dirty.value || isNew.value) {
    try {
      await ElMessageBox.confirm('执行使用已保存的配置，是否先保存当前修改？', '保存后执行', { confirmButtonText: '保存并继续', type: 'info' })
    } catch {
      return
    }
    if (!(await save())) return
    if (isNew.value) return
  }
  startVisible.value = true
}

// 服务器
const serverDialog = ref(false)
async function onServerSaved(s: Server) {
  await loadServers()
  p.value.target.serverId = s.id
}

// 变量
function addVar() {
  p.value.variables.push({ name: '', value: '', source: 'plain', secret: false, description: '' })
}
function onSecretChange(v: Variable) {
  if (v.secret && v.source === 'plain') {
    v.source = 'env'
    v.value = ''
    ElMessage.info('敏感变量不能使用明文，已切换为环境变量来源')
  }
}
function onSourceChange(v: Variable) {
  v.value = ''
  if (v.source === 'credential') v.secret = true
}

// 步骤
const stepVisible = ref(false)
const editing = ref<Step | null>(null)
function editStep(s: Step) {
  editing.value = s
  stepVisible.value = true
}
function addStep() {
  editing.value = null
  stepVisible.value = true
}
function onStepSave(s: Step) {
  const i = p.value.steps.findIndex((x) => x.id === s.id)
  if (i >= 0) p.value.steps[i] = s
  else p.value.steps.push(s)
}
function pickIssue(stepId: string) {
  const s = p.value.steps.find((x) => x.id === stepId)
  if (s) editStep(s)
}
function move(i: number, d: number) {
  const j = i + d
  if (j < 0 || j >= p.value.steps.length) return
  const arr = p.value.steps
  ;[arr[i], arr[j]] = [arr[j], arr[i]]
}
function copyStep(i: number) {
  const c = deepClone(p.value.steps[i])
  c.id = randomId('s')
  c.name = c.name + ' 副本'
  if (c.output) c.output = uniqueName(c.output, [...outputs.value.map((o) => o.name), ...p.value.variables.map((v) => v.name)])
  p.value.steps.splice(i + 1, 0, c)
}
async function removeStep(i: number) {
  const s = p.value.steps[i]
  try {
    await ElMessageBox.confirm(`删除步骤「${s.name}」？`, '删除步骤', { type: 'warning', confirmButtonText: '删除' })
  } catch {
    return
  }
  p.value.steps.splice(i, 1)
  p.value.steps.forEach((o) => {
    if (o.requires?.includes(s.id)) o.requires = o.requires.filter((r) => r !== s.id)
  })
}
function stepName(id: string) {
  const i = p.value.steps.findIndex((s) => s.id === id)
  return i >= 0 ? `${i + 1}. ${p.value.steps[i].name}` : id
}
function rowClass({ row }: { row: Step }) {
  if (stepIssues.value[row.id]?.some((i) => i.level === 'error')) return 'row-error'
  return row.enabled ? '' : 'row-disabled'
}
const builtinText = builtinVars.map((b) => `{{${b.name}}} ${b.desc}`).join('\n')
</script>

<template>
  <div class="page" v-loading="loading">
    <div class="page-header">
      <el-button :icon="ArrowLeft" text @click="router.push({ name: 'pipelines' })">返回</el-button>
      <h2>{{ isNew ? '新建流程' : p.name || '编辑流程' }}</h2>
      <el-tag v-if="dirty" type="warning" size="small">未保存</el-tag>
      <span class="spacer" />
      <el-button :icon="CircleCheck" :loading="validating" @click="validate()">校验</el-button>
      <el-button :icon="View" @click="dryRun">试运行</el-button>
      <el-button :icon="Promotion" @click="preflight">预检</el-button>
      <el-button :icon="VideoPlay" :disabled="!p.enabled" @click="execute">执行</el-button>
      <el-button type="primary" :loading="saving" @click="save">保存</el-button>
    </div>

    <el-card v-if="issues" shadow="never" class="section-card">
      <template #header>
        <div class="card-title">
          校验结果
          <el-tag :type="errorCount ? 'danger' : 'success'" size="small">{{ errorCount ? `${errorCount} 个错误` : '无错误' }}</el-tag>
          <span class="spacer" />
          <el-button text size="small" @click="issues = null">关闭</el-button>
        </div>
      </template>
      <IssueList v-if="issues.length" :issues="issues" @pick="pickIssue" />
      <div v-else class="muted">没有发现问题</div>
    </el-card>

    <el-row :gutter="16">
      <el-col :span="9">
        <el-card shadow="never" class="section-card" header="基本信息">
          <el-form label-width="70px">
            <el-form-item label="名称" required><el-input v-model="p.name" maxlength="80" /></el-form-item>
            <el-form-item label="描述"><el-input v-model="p.description" type="textarea" :autosize="{ minRows: 2, maxRows: 4 }" /></el-form-item>
            <el-form-item label="启用"><el-switch v-model="p.enabled" /><span class="form-hint" style="margin: 0 0 0 8px">禁用后不能创建执行</span></el-form-item>
          </el-form>
        </el-card>
      </el-col>
      <el-col :span="15">
        <el-card shadow="never" class="section-card" header="部署目标">
          <el-form label-width="90px">
            <el-form-item label="服务器" :required="needsServer">
              <div class="srv-row">
                <el-select v-model="p.target.serverId" clearable filterable placeholder="选择在「服务器」页面配置好的服务器" style="flex: 1">
                  <el-option v-for="s in servers" :key="s.id" :value="s.id" :label="`${s.name}（${serverAddress(s)}）`">
                    <span>{{ s.name }}</span><span class="muted" style="margin-left: 8px">{{ serverAddress(s) }} · {{ authMeta[s.authType]?.label }}</span>
                  </el-option>
                </el-select>
                <el-button :icon="Plus" @click="serverDialog = true">添加服务器</el-button>
              </div>
              <div v-if="server" class="form-hint">
                {{ serverAddress(server) }} · {{ authMeta[server.authType]?.label }} ·
                <template v-if="server.hostKeyFingerprint"><el-icon color="#16a34a" style="vertical-align: -2px"><Lock /></el-icon> 指纹已确认</template>
                <router-link v-else :to="{ name: 'servers' }">主机指纹未确认，请到服务器页面测试连接</router-link>
              </div>
              <div v-else-if="needsServer" class="form-hint" style="color: #dc2626">流程中有在服务器上执行的步骤，请选择服务器</div>
            </el-form-item>
            <el-row :gutter="12">
              <el-col :span="14"><el-form-item label="应用目录"><el-input v-model="p.target.appDir" class="mono" placeholder="/var/www/myapp" /></el-form-item></el-col>
              <el-col :span="10"><el-form-item label="服务名" label-width="60px"><el-input v-model="p.target.serviceName" class="mono" placeholder="myapp.service" /></el-form-item></el-col>
            </el-row>
            <el-form-item label="保留文件">
              <el-input v-model="p.target.keep" type="textarea" :autosize="{ minRows: 1, maxRows: 4 }" class="mono"
                placeholder="每行一个，如 appsettings.Production.json、logs/、wwwroot/uploads" />
              <div class="form-hint">目标机上这些文件或目录不会被覆盖（包里即使有也会在解压后移除）。支持 * 和 ?；不含 / 时按文件名匹配。</div>
            </el-form-item>
          </el-form>
        </el-card>
      </el-col>
    </el-row>

    <el-card shadow="never" class="section-card">
      <template #header>
        <div class="card-title">
          变量 <span class="muted">（{{ p.variables.length }}）</span>
          <el-tooltip placement="top">
            <template #content><pre style="margin: 0; font-family: var(--mono)">{{ builtinText }}</pre></template>
            <el-tag size="small" type="info" style="cursor: help">内置变量</el-tag>
          </el-tooltip>
          <span class="spacer" />
          <el-button size="small" :icon="Plus" @click="addVar">添加变量</el-button>
        </div>
      </template>
      <el-table :data="p.variables" size="small" empty-text="暂无变量">
        <el-table-column label="名称" width="190">
          <template #default="{ row }"><el-input v-model="row.name" size="small" class="mono" placeholder="AppName" /></template>
        </el-table-column>
        <el-table-column label="来源" width="120">
          <template #default="{ row }">
            <el-select v-model="row.source" size="small" @change="onSourceChange(row)">
              <el-option label="明文" value="plain" :disabled="row.secret" />
              <el-option label="环境变量" value="env" />
              <el-option label="凭据引用" value="credential" />
            </el-select>
          </template>
        </el-table-column>
        <el-table-column label="值" min-width="300">
          <template #default="{ row }">
            <el-select v-if="row.source === 'credential'" v-model="row.value" size="small" placeholder="选择密文凭据" style="width: 100%">
              <el-option v-for="c in credentials" :key="c.name" :label="`${c.name}（环境变量 ${c.envVar}）`" :value="c.name" />
            </el-select>
            <el-input v-else v-model="row.value" size="small" class="mono" :placeholder="row.source === 'env' ? '环境变量名，如 SVN_PASSWORD' : '值，可引用其他变量'" />
          </template>
        </el-table-column>
        <el-table-column label="敏感" width="64" align="center">
          <template #default="{ row }"><el-switch v-model="row.secret" size="small" @change="onSecretChange(row)" /></template>
        </el-table-column>
        <el-table-column label="说明" min-width="200">
          <template #default="{ row }"><el-input v-model="row.description" size="small" /></template>
        </el-table-column>
        <el-table-column width="52" align="center">
          <template #default="{ $index }"><el-button :icon="Delete" size="small" text type="danger" @click="p.variables.splice($index, 1)" /></template>
        </el-table-column>
      </el-table>
      <div class="form-hint">在步骤参数中以 <code v-pre>{{名称}}</code> 引用；敏感变量在页面和日志中显示为 <code>***</code>，只能来自环境变量或凭据引用。</div>
      <template v-if="outputs.length">
        <div class="sub-title">步骤产生的变量 <span class="muted">（自动生成，后续步骤可以直接选择；本机目录都在每次执行独立的工作目录下）</span></div>
        <el-table :data="outputs" size="small" class="outputs">
          <el-table-column label="名称" width="190">
            <template #default="{ row }"><code class="out-name">{{ row.name }}</code></template>
          </el-table-column>
          <el-table-column label="说明" width="200" prop="label" />
          <el-table-column label="产生的步骤" min-width="200">
            <template #default="{ row }">
              <span :class="{ muted: !row.enabled }">{{ row.stepIndex + 1 }}. {{ row.stepName }}{{ row.enabled ? '' : '（已禁用）' }}</span>
            </template>
          </el-table-column>
          <el-table-column label="位置" min-width="300">
            <template #default="{ row }"><span class="cmd-inline">{{ row.remote ? '服务器：' : '' }}{{ row.where }}</span></template>
          </el-table-column>
        </el-table>
      </template>
    </el-card>

    <el-card shadow="never" class="section-card">
      <template #header>
        <div class="card-title">
          步骤 <span class="muted">（{{ p.steps.filter((s) => s.enabled).length }} / {{ p.steps.length }} 启用，执行时按顺序逐步进行）</span>
          <span class="spacer" />
          <el-button size="small" type="primary" :icon="Plus" @click="addStep">添加步骤</el-button>
        </div>
      </template>
      <el-table :data="p.steps" size="small" :row-class-name="rowClass" row-key="id" empty-text="暂无步骤">
        <el-table-column label="#" width="44" align="center"><template #default="{ $index }">{{ $index + 1 }}</template></el-table-column>
        <el-table-column label="启用" width="62" align="center">
          <template #default="{ row }"><el-switch v-model="row.enabled" size="small" /></template>
        </el-table-column>
        <el-table-column label="名称" min-width="170">
          <template #default="{ row }">
            <a class="step-name" @click="editStep(row)">{{ row.name || '（未命名）' }}</a>
            <div class="flags">
              <el-tag v-if="row.confirm" size="small" type="warning" effect="plain">执行前确认</el-tag>
              <el-tag v-if="row.continueOnError" size="small" type="info" effect="plain">失败可继续</el-tag>
              <el-tooltip v-if="row.requires?.length" :content="'依赖：' + row.requires.map(stepName).join('、')">
                <el-tag size="small" type="danger" effect="plain">前置 {{ row.requires.length }}</el-tag>
              </el-tooltip>
            </div>
            <div v-for="(i, k) in stepIssues[row.id] || []" :key="k" class="step-issue" :class="i.level">{{ i.message }}</div>
          </template>
        </el-table-column>
        <el-table-column label="操作" width="200">
          <template #default="{ row }">
            <el-tag size="small" class="op-tag" :type="idx.get(row.action)?.def.kind === 'remote' ? 'success' : 'primary'" effect="light" :title="idx.label(row.action)">{{ idx.label(row.action) }}</el-tag>
            <div v-if="idx.get(row.action)?.def.kind === 'remote'" class="muted">
              在服务器上 ·
              <el-tooltip placement="top">
                <template #content><div style="max-width: 320px; line-height: 1.6">{{ sshModeTip(row) }}</div></template>
                <span class="ssh-mode" :class="{ own: !usesSharedSSH(row) }">{{ usesSharedSSH(row) ? '共享 SSH' : '独立 SSH' }}</span>
              </el-tooltip>
            </div>
            <div v-else class="muted">在本机</div>
          </template>
        </el-table-column>
        <el-table-column label="主要参数" min-width="280">
          <template #default="{ row }"><div class="cmd-inline ellipsis" :title="stepSummary(row, idx, repos)">{{ stepSummary(row, idx, repos) }}</div></template>
        </el-table-column>
        <el-table-column label="超时" width="70" align="center">
          <template #default="{ row }"><span class="muted">{{ row.timeoutSec ? row.timeoutSec + 's' : '默认' }}</span></template>
        </el-table-column>
        <el-table-column label="" width="150" align="center" fixed="right">
          <template #default="{ row, $index }">
            <div class="row-ops step-ops">
              <el-tooltip content="编辑"><el-button link :icon="Edit" aria-label="编辑" @click="editStep(row)" /></el-tooltip>
              <el-tooltip content="上移"><el-button link :icon="ArrowUp" aria-label="上移" :disabled="$index === 0" @click="move($index, -1)" /></el-tooltip>
              <el-tooltip content="下移"><el-button link :icon="ArrowDown" aria-label="下移" :disabled="$index === p.steps.length - 1" @click="move($index, 1)" /></el-tooltip>
              <el-tooltip content="复制"><el-button link :icon="CopyDocument" aria-label="复制" @click="copyStep($index)" /></el-tooltip>
              <el-tooltip content="删除"><el-button link type="danger" :icon="Delete" aria-label="删除" @click="removeStep($index)" /></el-tooltip>
            </div>
          </template>
        </el-table-column>
      </el-table>
    </el-card>

    <StepEditDialog v-model="stepVisible" :step="editing" :steps="p.steps" :variables="p.variables" :tools="tools" :repos="repos"
      @save="onStepSave" @repos-changed="loadRepos" />
    <DryRunDialog v-model="dryVisible" :items="dryItems" :loading="dryLoading" />
    <PreflightDialog v-model="pfVisible" :results="pfResults" :loading="pfLoading" @rerun="preflight" />
    <StartExecutionDialog v-if="!isNew" v-model="startVisible" :pipeline-id="p.id" :pipeline-name="p.name" />
    <ServerDialog v-model="serverDialog" :server="null" @saved="onServerSaved" />
  </div>
</template>

<style scoped>
.mono :deep(input), .mono :deep(textarea) { font-family: var(--mono); }
.srv-row { display: flex; gap: 8px; width: 100%; }
.step-name { font-weight: 600; color: #1d4ed8; cursor: pointer; }
.flags { display: flex; gap: 4px; flex-wrap: wrap; margin-top: 3px; }
.op-tag { max-width: 100%; }
.op-tag :deep(.el-tag__content) { overflow: hidden; text-overflow: ellipsis; }
.ssh-mode { border-bottom: 1px dotted currentColor; }
.ssh-mode.own { color: #b45309; }
.step-ops { justify-content: center; gap: 12px; }
.step-ops .el-button { font-size: 15px; }
.flags:empty { display: none; }
.step-issue { font-size: 12px; margin-top: 3px; line-height: 1.4; }
.step-issue.error { color: #dc2626; }
.step-issue.warning { color: #b45309; }
:deep(.row-disabled) { opacity: 0.5; }
.sub-title { margin: 16px 0 6px; font-weight: 600; font-size: 13px; }
.out-name { background: #ecfdf5; color: #047857; padding: 1px 6px; border-radius: 4px; font-family: var(--mono); font-size: 12px; }
:deep(.row-error) td { background: #fef2f2 !important; }
</style>
