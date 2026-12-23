<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { InfoFilled, Plus } from '@element-plus/icons-vue'
import { api } from '../api'
import type { ActionDef, ActionParam, ActionTool, ProjectFile, Repository, Step, Variable } from '../types'
import { builtinVars, deepClone, indexActions, outputWhere, refName, stepFromAction, stepOutputs, usesSharedSSH, type StepContext } from '../utils'
import RepoDialog from './RepoDialog.vue'

const props = defineProps<{
  step: Step | null
  steps: Step[]
  variables: Variable[]
  tools: ActionTool[]
  repos: Repository[]
}>()
const emit = defineEmits<{ (e: 'save', s: Step): void; (e: 'repos-changed'): void }>()
const visible = defineModel<boolean>({ required: true })

const idx = computed(() => indexActions(props.tools))
const form = ref<Step | null>(null)
const picked = ref<string[]>([])
const codesText = ref('')
const showAdvanced = ref(false)
const isNew = computed(() => !props.steps.some((s) => s.id === props.step?.id))

const def = computed<ActionDef | undefined>(() => (form.value ? idx.value.get(form.value.action)?.def : undefined))

// 远程步骤的 SSH 会话：勾选「独立 SSH 会话」即 sharedSession = false；不设置时远程命令为独立、预置操作为共享
const sharedSSH = computed(() => !!form.value && usesSharedSSH(form.value))
const sshHint = computed(() => {
  if (!sharedSSH.value) return '勾选（当前）：这一步单独登录，从登录时的目录和环境变量开始，执行完就断开，不受其他步骤影响。'
  return form.value?.action === 'custom.remote'
    ? '不勾选（当前）：使用本次发布共享的 SSH 连接，继承之前共享步骤结束时的当前目录和 export 的环境变量，像在同一个终端窗口里接着执行。没有 export 的变量、函数不会传下去。'
    : '不勾选（当前）：使用本次发布共享的 SSH 连接，不用重新登录。预置操作不继承远程命令里的 cd、export，每条命令都从登录时的目录和环境变量开始，避免改过的 LANG、PATH 影响执行结果。'
})
const basicParams = computed(() => def.value?.params.filter((p) => !p.advanced) || [])
const advancedParams = computed(() => def.value?.params.filter((p) => p.advanced) || [])
const visibleParams = computed(() => (showAdvanced.value ? [...basicParams.value, ...advancedParams.value] : basicParams.value))
const cascaderOptions = computed(() =>
  props.tools
    .map((t) => ({
      value: t.id, label: t.label,
      children: t.actions.filter((a) => !a.hidden || a.id === form.value?.action).map((a) => ({ value: a.id, label: a.name })),
    }))
    .filter((t) => t.children.length),
)
const secretVars = computed(() => props.variables.filter((v) => v.name && v.secret))

// 本步骤之前的步骤（新步骤添加在末尾）
const position = computed(() => {
  const i = props.steps.findIndex((s) => s.id === form.value?.id)
  return i < 0 ? props.steps.length : i
})
const before = computed(() => props.steps.slice(0, position.value))
const outputsBefore = computed(() => stepOutputs(before.value, idx.value).filter((o) => o.enabled))
const context = (): StepContext => ({
  before: before.value,
  all: props.steps.filter((s) => s.id !== form.value?.id),
  variables: props.variables,
  idx: idx.value,
})

watch(visible, (v) => {
  if (!v) return
  showAdvanced.value = false
  projects.value = null
  refs.value = null
  if (props.step) {
    form.value = deepClone(props.step)
    const e = idx.value.get(props.step.action)
    picked.value = e ? [e.tool.id, e.def.id] : []
    for (const p of e?.def.params || []) if (!(p.key in form.value.params)) form.value.params[p.key] = p.default
    loadProjects()
  } else {
    form.value = null
    picked.value = []
  }
  codesText.value = (form.value?.successCodes || []).join(', ')
})

function onPick(val: string[] | null) {
  const id = val?.[1]
  const e = id ? idx.value.get(id) : undefined
  if (!e) return
  if (form.value?.action === e.def.id) return
  const old = form.value
  const fresh = stepFromAction(e.def, { ...context(), all: props.steps.filter((s) => s.id !== old?.id) })
  // 只有一个同类型的代码仓库时直接选上
  const rp = e.def.params.find((p) => p.type === 'repo')
  if (rp) {
    const list = props.repos.filter((r) => !rp.repoType || r.type === rp.repoType)
    if (list.length === 1) fresh.params[rp.key] = list[0].id
  }
  if (!old) {
    form.value = fresh
  } else {
    // 更换操作：参数恢复为新操作的默认值；名称仍是旧操作默认名时一并更新
    const oldDef = idx.value.get(old.action)?.def
    const keepName = old.name && old.name !== oldDef?.title
    form.value = { ...fresh, id: old.id, enabled: old.enabled, requires: old.requires, description: old.description, name: keepName ? old.name : fresh.name }
  }
  projects.value = null
  refs.value = null
  loadProjects()
}

const requireOptions = computed(() => before.value.map((s, k) => ({ value: s.id, label: `${k + 1}. ${s.name || s.id}` })))

// ---------- 变量选择 ----------
interface VarOption { value: string; name: string; desc: string }

const userVarOptions = computed<VarOption[]>(() =>
  props.variables.filter((v) => v.name && !v.secret).map((v) => ({ value: `{{${v.name}}}`, name: v.name, desc: v.description || v.value })),
)

function varGroups(p: ActionParam) {
  const remote = !!p.remote
  const outs = outputsBefore.value.filter((o) => o.remote === remote)
  const toOpt = (o: (typeof outs)[number]): VarOption => ({
    value: `{{${o.name}}}`, name: o.name, desc: `第 ${o.stepIndex + 1} 步「${o.stepName}」产生 · ${o.label}`,
  })
  const rec = outs.filter((o) => o.kind === p.accept).reverse().map(toOpt)
  const others = outs.filter((o) => o.kind !== p.accept).reverse().map(toOpt)
  const builtins = (remote ? ['Target.AppDir'] : ['WorkDir']).map((n) => ({
    value: `{{${n}}}`, name: n, desc: builtinVars.find((b) => b.name === n)?.desc || '',
  }))
  return [
    { label: '推荐：前面步骤产生的变量', options: rec },
    { label: '前面步骤产生的其他变量', options: others },
    { label: '流程变量', options: userVarOptions.value },
    { label: '内置变量', options: builtins },
  ].filter((g) => g.options.length)
}

/** 输入框旁「变量」菜单：插入前面步骤产生的变量、流程变量与内置变量。 */
const insertables = computed<VarOption[]>(() => [
  ...outputsBefore.value.map((o) => ({ value: o.name, name: o.name, desc: `第 ${o.stepIndex + 1} 步产生 · ${o.label}` })),
  ...props.variables.filter((v) => v.name).map((v) => ({ value: v.name, name: v.name, desc: v.description || (v.secret ? '敏感变量' : v.value) })),
  ...builtinVars.map((b) => ({ value: b.name, name: b.name, desc: b.desc })),
])

function insertVar(key: string, name: string) {
  if (!form.value) return
  form.value.params[key] = (form.value.params[key] || '') + `{{${name}}}`
}

function reposOf(p: ActionParam) {
  return props.repos.filter((r) => !p.repoType || r.type === p.repoType)
}

// ---------- dotnet 项目文件、Git 分支 ----------
const projects = ref<{ cached: boolean; list: ProjectFile[] } | null>(null)
const refs = ref<{ branches: string[]; tags: string[] } | null>(null)
const refsLoading = ref(false)

/** 「源码目录」引用的拉取代码步骤所选的仓库。 */
const sourceRepoId = computed(() => {
  const name = refName(form.value?.params.source)
  if (!name) return ''
  const s = before.value.find((x) => x.output === name)
  return s?.params.repo || ''
})
const isDotnet = computed(() => !!form.value?.action.startsWith('dotnet.'))
watch(sourceRepoId, () => loadProjects())

async function loadProjects() {
  if (!isDotnet.value || !sourceRepoId.value) {
    projects.value = null
    return
  }
  try {
    const r = await api.repoProjects(sourceRepoId.value)
    projects.value = { cached: r.cached, list: r.projects }
  } catch {
    projects.value = null
  }
}

const kindLabel: Record<ProjectFile['kind'], string> = { web: 'Web 应用', worker: '后台服务', exe: '控制台程序', lib: '类库', test: '测试项目', sln: '解决方案' }
const projectOptions = computed(() => {
  const list = projects.value?.list || []
  const verb = form.value?.action
  return [...list].sort((a, b) => score(b, verb) - score(a, verb))
})
function score(p: ProjectFile, verb?: string) {
  if (verb === 'dotnet.publish') return p.kind === 'web' ? 3 : ['worker', 'exe'].includes(p.kind) ? 2 : p.kind === 'test' ? 0 : 1
  if (verb === 'dotnet.test') return p.kind === 'sln' ? 3 : p.kind === 'test' ? 2 : 0
  return p.kind === 'sln' ? 3 : p.kind === 'test' ? 0 : 1
}

const repoIdForRefs = computed(() => (form.value?.action === 'git.checkout' ? form.value.params.repo || '' : ''))
watch(repoIdForRefs, () => (refs.value = null))
async function loadRefs(open: boolean) {
  if (!open || refs.value || !repoIdForRefs.value || refsLoading.value) return
  refsLoading.value = true
  try {
    const r = await api.testRepo({ id: repoIdForRefs.value })
    refs.value = { branches: r.branches || [], tags: r.tags || [] }
    if (!r.ok) ElMessage.warning(r.message)
  } catch {
    refs.value = { branches: [], tags: [] }
  } finally {
    refsLoading.value = false
  }
}

// ---------- 新建代码仓库 ----------
const repoDialog = ref(false)
const repoParamKey = ref('')
const repoType = ref<'svn' | 'git'>('svn')
function openRepoDialog(p: ActionParam) {
  repoParamKey.value = p.key
  repoType.value = (p.repoType as 'svn' | 'git') || 'svn'
  repoDialog.value = true
}
function onRepoSaved(r: Repository) {
  emit('repos-changed')
  if (form.value && repoParamKey.value) form.value.params[repoParamKey.value] = r.id
}

// ---------- 产生的变量 ----------
const takenNames = computed(() => [
  ...stepOutputs(props.steps.filter((s) => s.id !== form.value?.id), idx.value).map((o) => o.name),
  ...props.variables.map((v) => v.name),
])
const outputWhereText = computed(() => (def.value && form.value ? outputWhere(def.value, form.value) : ''))

function numberOf(p: ActionParam) {
  const n = Number(form.value?.params[p.key] ?? p.default)
  return Number.isFinite(n) ? n : 0
}

function save() {
  const s = form.value
  if (!s || !def.value) {
    ElMessage.warning('请先选择操作')
    return
  }
  if (!s.name.trim()) {
    ElMessage.warning('请填写步骤名称')
    return
  }
  for (const p of def.value.params) {
    if (p.required && !(s.params[p.key] || '').trim()) {
      ElMessage.warning(p.type === 'repo' ? '请选择代码仓库' : `请填写参数「${p.label}」`)
      if (p.advanced) showAdvanced.value = true
      return
    }
  }
  if (def.value.output) {
    s.output = (s.output || '').trim() || def.value.output.name
    if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(s.output)) {
      ElMessage.warning('变量名只能包含字母、数字、下划线，且不能以数字开头')
      return
    }
    if (takenNames.value.some((n) => n.toLowerCase() === s.output!.toLowerCase()) || builtinVars.some((b) => b.name === s.output)) {
      ElMessage.warning(`变量名 ${s.output} 已被使用，请换一个（如 ${s.output}2）`)
      return
    }
  } else {
    s.output = ''
  }
  if (def.value.custom) {
    const codes = codesText.value.split(/[,，\s]+/).filter(Boolean).map((x) => Number(x))
    if (codes.some((c) => !Number.isInteger(c) || c < 0 || c > 255)) {
      ElMessage.warning('成功退出码应为 0-255 的整数，用逗号分隔')
      return
    }
    s.successCodes = codes
  } else {
    s.successCodes = []
    s.versionPattern = ''
  }
  s.name = s.name.trim()
  emit('save', deepClone(s))
  visible.value = false
}
</script>

<template>
  <el-dialog v-model="visible" :title="isNew ? '添加步骤' : '编辑步骤'" width="880px" top="4vh" :close-on-click-modal="false">
    <el-form label-width="128px" class="step-form" @submit.prevent>
      <el-form-item label="操作" required>
        <el-cascader v-model="picked" :options="cascaderOptions" :props="{ expandTrigger: 'hover' }" placeholder="先选择工具，再选择操作，如 dotnet / 发布"
          style="width: 360px" :show-all-levels="true" separator=" / " @change="onPick" />
        <span v-if="def" class="kind-tag">
          <el-tag size="small" :type="def.kind === 'remote' ? 'success' : 'primary'" effect="plain">{{ def.kind === 'remote' ? '在服务器上执行' : '在本机执行' }}</el-tag>
          <el-tag v-if="def.hidden" size="small" type="info" effect="plain" style="margin-left: 6px">旧版操作</el-tag>
        </span>
      </el-form-item>

      <template v-if="form && def">
        <div class="behavior">
          <div class="b-title"><el-icon><InfoFilled /></el-icon>{{ def.summary }}</div>
          <ul>
            <li v-for="(b, i) in def.behavior" :key="i">{{ b }}</li>
          </ul>
        </div>

        <el-form-item label="步骤名称" required>
          <el-input v-model="form.name" maxlength="60" style="width: 360px" />
          <el-switch v-model="form.enabled" active-text="启用" style="margin-left: 16px" />
        </el-form-item>

        <el-form-item v-for="p in visibleParams" :key="p.key" :label="p.label" :required="p.required">
          <!-- 代码仓库 -->
          <div v-if="p.type === 'repo'" class="row">
            <el-select v-model="form.params[p.key]" filterable :placeholder="reposOf(p).length ? '选择代码仓库' : '还没有代码仓库，点击右侧添加'" style="flex: 1">
              <el-option v-for="r in reposOf(p)" :key="r.id" :value="r.id" :label="`${r.name}（${r.url}）`">
                <span>{{ r.name }}</span><span class="opt-desc mono">{{ r.url }}</span>
              </el-option>
            </el-select>
            <el-button :icon="Plus" @click="openRepoDialog(p)">添加仓库</el-button>
          </div>
          <!-- 从前面步骤产生的变量中选择 -->
          <el-select v-else-if="p.accept" v-model="form.params[p.key]" filterable allow-create default-first-option clearable
            :placeholder="p.placeholder || '选择变量，或直接输入路径'" style="width: 100%" class="mono-select">
            <el-option-group v-for="g in varGroups(p)" :key="g.label" :label="g.label">
              <el-option v-for="o in g.options" :key="o.value" :value="o.value" :label="o.name">
                <span class="mono">{{ o.name }}</span><span class="opt-desc">{{ o.desc }}</span>
              </el-option>
            </el-option-group>
          </el-select>
          <!-- dotnet 项目文件：从仓库中发现的项目里选择 -->
          <el-select v-else-if="isDotnet && p.key === 'project' && form.params.source" v-model="form.params[p.key]" filterable allow-create
            default-first-option clearable :placeholder="p.placeholder" style="width: 100%" class="mono-select">
            <el-option v-for="pf in projectOptions" :key="pf.path" :value="pf.path" :label="pf.path">
              <span class="mono">{{ pf.path }}</span><span class="opt-desc">{{ kindLabel[pf.kind] }}{{ pf.frameworks.length ? '，' + pf.frameworks.join('、') : '' }}</span>
            </el-option>
          </el-select>
          <!-- Git 分支 / 标签 -->
          <el-select v-else-if="form.action === 'git.checkout' && p.key === 'ref'" v-model="form.params[p.key]" filterable allow-create
            default-first-option clearable :placeholder="p.placeholder" :loading="refsLoading" style="width: 360px" class="mono-select" @visible-change="loadRefs">
            <el-option-group v-if="refs?.branches.length" label="分支">
              <el-option v-for="b in refs.branches" :key="'b' + b" :value="b" :label="b" />
            </el-option-group>
            <el-option-group v-if="refs?.tags.length" label="标签">
              <el-option v-for="t in refs.tags" :key="'t' + t" :value="t" :label="t" />
            </el-option-group>
          </el-select>
          <el-select v-else-if="p.type === 'select'" v-model="form.params[p.key]" :filterable="p.allowCreate" :allow-create="p.allowCreate"
            :clearable="p.allowCreate" :placeholder="p.placeholder || (p.allowCreate ? '可选择或直接输入' : '')" style="width: 100%">
            <el-option v-for="o in p.options" :key="o.value" :label="o.label" :value="o.value" />
          </el-select>
          <el-switch v-else-if="p.type === 'bool'" :model-value="form.params[p.key] === 'true'"
            @update:model-value="(v: string | number | boolean) => (form!.params[p.key] = v ? 'true' : 'false')" />
          <el-input-number v-else-if="p.type === 'number'" :model-value="numberOf(p)" :min="p.min || 0" :max="p.max || undefined"
            controls-position="right" @update:model-value="(v: number | undefined) => (form!.params[p.key] = v === undefined ? '' : String(v))" />
          <template v-else-if="p.type === 'secret'">
            <el-select v-model="form.params[p.key]" clearable :placeholder="secretVars.length ? '选择一个敏感变量' : '还没有敏感变量'" style="width: 320px">
              <el-option v-for="v in secretVars" :key="v.name" :label="`{{${v.name}}}${v.description ? '  ' + v.description : ''}`" :value="`{{${v.name}}}`" />
            </el-select>
          </template>
          <el-input v-else-if="p.type === 'textarea'" v-model="form.params[p.key]" type="textarea" :autosize="{ minRows: 2, maxRows: 10 }"
            class="mono" :placeholder="p.placeholder" />
          <el-input v-else v-model="form.params[p.key]" :class="{ mono: p.type === 'path' || p.remote }" :placeholder="p.placeholder">
            <template v-if="p.type === 'path'" #append>
              <el-dropdown trigger="click" max-height="320px" @command="(n: string) => insertVar(p.key, n)">
                <el-button>变量</el-button>
                <template #dropdown>
                  <el-dropdown-menu>
                    <el-dropdown-item v-for="o in insertables" :key="o.name" :command="o.name">
                      <span class="mono">{{ o.name }}</span><span class="opt-desc">{{ o.desc }}</span>
                    </el-dropdown-item>
                  </el-dropdown-menu>
                </template>
              </el-dropdown>
            </template>
          </el-input>
          <div v-if="p.help || (p.type === 'secret' && !secretVars.length)" class="form-hint" style="width: 100%">
            {{ p.help }}<template v-if="p.type === 'secret' && !secretVars.length">（先在流程的「变量」中添加敏感变量，来源选择环境变量或凭据引用）</template>
          </div>
          <div v-if="isDotnet && p.key === 'project' && form.params.source && sourceRepoId && projects && !projects.cached" class="form-hint" style="width: 100%">
            执行过一次「拉取代码」后，这里可以直接从仓库中的项目里选择。
          </div>
        </el-form-item>
        <el-form-item v-if="advancedParams.length" label="">
          <el-button link type="primary" @click="showAdvanced = !showAdvanced">{{ showAdvanced ? '收起高级参数' : `展开高级参数（${advancedParams.length}）` }}</el-button>
        </el-form-item>

        <el-form-item v-if="def.output" label="产生变量">
          <el-input v-model="form.output" class="mono" style="width: 220px" :placeholder="def.output.name" />
          <div class="form-hint" style="width: 100%">
            {{ def.output.label }}<template v-if="outputWhereText">（{{ outputWhereText }}）</template>。后续步骤的参数可以直接选择这个变量，不用关心实际路径；每次执行都会解析为该次执行自己的目录。
          </div>
        </el-form-item>

        <el-divider content-position="left">执行控制</el-divider>
        <el-form-item v-if="def.kind === 'remote'" label="SSH 会话">
          <el-checkbox :model-value="!sharedSSH" @update:model-value="(v: boolean | string | number) => (form!.sharedSession = !v)">独立 SSH 会话</el-checkbox>
          <div class="form-hint" style="width: 100%">{{ sshHint }}</div>
        </el-form-item>
        <el-form-item label="超时（秒）">
          <el-input-number v-model="form.timeoutSec" :min="0" :max="604800" controls-position="right" />
          <span class="form-hint inline">0 表示使用设置中的默认超时；超时后终止该步骤</span>
        </el-form-item>
        <el-form-item label="执行前确认">
          <el-switch v-model="form.confirm" />
          <span class="form-hint inline">点击「执行下一步」后会再弹窗确认一次，适合停服、覆盖、启动等关键步骤</span>
        </el-form-item>
        <el-form-item label="失败策略">
          <el-switch v-model="form.continueOnError" active-text="失败后仍可继续下一步" inactive-text="失败即停（需重试成功才能继续）" />
        </el-form-item>
        <el-form-item label="前置步骤">
          <el-select v-model="form.requires" multiple clearable placeholder="本次执行中必须已成功的步骤" style="width: 100%">
            <el-option v-for="o in requireOptions" :key="o.value" :label="o.label" :value="o.value" />
          </el-select>
        </el-form-item>
        <template v-if="def.custom">
          <el-form-item label="成功退出码">
            <el-input v-model="codesText" placeholder="默认 0；多个用逗号分隔，如 0, 3" style="width: 280px" class="mono" />
          </el-form-item>
          <el-form-item label="版本提取正则">
            <el-input v-model="form.versionPattern" class="mono" placeholder="可选，如 version\s+(\S+)" />
            <div class="form-hint">成功后从输出中提取第一个捕获组，作为本次执行的版本标识。</div>
          </el-form-item>
        </template>
        <el-form-item label="说明">
          <el-input v-model="form.description" type="textarea" :autosize="{ minRows: 1, maxRows: 4 }" placeholder="可选，执行前确认时会显示" />
        </el-form-item>
        <el-form-item label="可用变量">
          <div class="vars">
            <el-tooltip v-for="v in insertables" :key="v.name" :content="v.desc || v.name" placement="top">
              <code class="var" v-text="`{{${v.name}}}`"></code>
            </el-tooltip>
          </div>
        </el-form-item>
      </template>
      <el-empty v-else description="选择一个操作后填写参数" :image-size="80" />
    </el-form>
    <template #footer>
      <el-button @click="visible = false">取消</el-button>
      <el-button type="primary" :disabled="!form" @click="save">确定</el-button>
    </template>
    <RepoDialog v-model="repoDialog" :repo="null" :type="repoType" @saved="onRepoSaved" />
  </el-dialog>
</template>

<style scoped>
.step-form { max-height: 74vh; overflow: auto; padding-right: 8px; }
.mono :deep(input), .mono :deep(textarea), .mono { font-family: var(--mono); }
.mono-select :deep(.el-select__selected-item), .mono-select :deep(input) { font-family: var(--mono); }
.kind-tag { margin-left: 12px; }
.row { display: flex; gap: 8px; width: 100%; }
.behavior { background: #f8fafc; border: 1px solid #e2e8f0; border-radius: 8px; padding: 10px 14px 6px; margin: 0 0 16px 128px; font-size: 13px; }
.b-title { display: flex; align-items: center; gap: 6px; font-weight: 600; color: #1e3a8a; }
.behavior ul { margin: 6px 0 4px; padding-left: 20px; color: #475569; line-height: 1.7; }
.form-hint.inline { margin: 0 0 0 10px; }
.opt-desc { margin-left: 10px; color: #94a3b8; font-size: 12px; }
.vars { display: flex; flex-wrap: wrap; gap: 6px; }
.var { background: #eef2ff; color: #3730a3; padding: 1px 6px; border-radius: 4px; font-family: var(--mono); font-size: 12px; cursor: default; }
</style>
