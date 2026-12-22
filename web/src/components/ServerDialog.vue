<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { CircleCheckFilled, CircleCloseFilled, Connection, Lock, RemoveFilled, WarningFilled } from '@element-plus/icons-vue'
import { api, errMsg } from '../api'
import type { Server, ServerInput, ServerTest } from '../types'
import { authMeta, sudoMeta } from '../utils'

const props = defineProps<{ server: Server | null; autoTest?: boolean }>()
const emit = defineEmits<{ (e: 'saved', s: Server): void }>()
const visible = defineModel<boolean>({ required: true })

const form = ref<ServerInput>(blank())
const saving = ref(false)
const testing = ref(false)
const test = ref<ServerTest | null>(null)
const isNew = computed(() => !props.server)

function blank(): ServerInput {
  return { name: '', host: '', port: 22, user: 'deploy', authType: 'password', keySource: 'path', keyPath: '~/.ssh/id_ed25519', description: '', password: '', keyContent: '', passphrase: '', hostKey: '',
    sudoMode: '', sudoPassword: '' }
}

watch(visible, async (v) => {
  if (!v) return
  test.value = null
  const s = props.server
  form.value = s
    ? { id: s.id, name: s.name, host: s.host, port: s.port || 22, user: s.user, authType: s.authType, keySource: s.hasKeyContent ? 'content' : 'path',
        keyPath: s.keyPath || '~/.ssh/id_ed25519', description: s.description, password: '', keyContent: '', passphrase: '', hostKey: '',
        sudoMode: s.sudoMode || '', sudoPassword: '' }
    : blank()
  if (props.autoTest && s) {
    await nextTick()
    runTest()
  }
})

// 「使用登录密码」只适用于账号密码登录
watch(() => form.value.authType, (t) => {
  if (t !== 'password' && form.value.sudoMode === 'login') form.value.sudoMode = 'custom'
})

const trusted = computed(() => {
  if (form.value.hostKey) return { fp: fingerprintOf(), pending: true }
  if (props.server?.hostKeyFingerprint && props.server.host === form.value.host && (props.server.port || 22) === form.value.port) {
    return { fp: props.server.hostKeyFingerprint, pending: false }
  }
  return null
})

function fingerprintOf() {
  return test.value?.hostKey?.fingerprint || ''
}

async function runTest() {
  testing.value = true
  test.value = null
  try {
    test.value = await api.testServer(form.value)
    // 校验通过（已信任或系统 known_hosts 中已有）：保存时一并记住该主机公钥
    if (test.value.ok && test.value.hostKey?.key) form.value.hostKey = test.value.hostKey.key
  } catch (e) {
    ElMessage.error(errMsg(e))
  } finally {
    testing.value = false
  }
}

async function trustAndRetry(mismatch = false) {
  const hk = test.value?.hostKey
  if (!hk) return
  if (mismatch) {
    try {
      await ElMessageBox.confirm(
        `服务器出示的指纹与之前信任的不一致。只有在确认服务器重装或更换过密钥时才能信任新指纹，否则可能遭到中间人攻击。\n\n新指纹：${hk.fingerprint}`,
        '确认信任新的主机指纹',
        { type: 'warning', confirmButtonText: '我已核实，信任新指纹', cancelButtonText: '取消' },
      )
    } catch {
      return
    }
  }
  form.value.hostKey = hk.key
  await runTest()
}

async function save() {
  saving.value = true
  try {
    const s = isNew.value ? await api.createServer(form.value) : await api.updateServer(props.server!.id, form.value)
    ElMessage.success(isNew.value ? '已添加服务器' : '已保存')
    emit('saved', s)
    visible.value = false
  } catch (e) {
    ElMessage.error(errMsg(e))
  } finally {
    saving.value = false
  }
}

const statusColor = { ok: '#16a34a', warn: '#d97706', fail: '#dc2626', skip: '#9ca3af' }
const savedHint = (has?: boolean) => (has ? '已保存，留空表示不修改' : '')
</script>

<template>
  <el-dialog v-model="visible" :title="isNew ? '添加服务器' : `编辑服务器：${server?.name}`" width="760px" top="6vh" :close-on-click-modal="false">
    <el-form :model="form" label-width="96px" class="srv-form">
      <el-form-item label="名称">
        <el-input v-model="form.name" placeholder="如 app01、客户A-生产1（留空使用主机地址）" maxlength="60" />
      </el-form-item>
      <el-form-item label="地址" required>
        <div class="addr">
          <el-input v-model="form.host" class="mono" placeholder="10.0.0.10 或主机名" style="flex: 1" />
          <span class="muted">端口</span>
          <el-input-number v-model="form.port" :min="1" :max="65535" :controls="false" style="width: 90px" />
          <span class="muted">用户</span>
          <el-input v-model="form.user" class="mono" placeholder="deploy" style="width: 150px" />
        </div>
      </el-form-item>
      <el-form-item label="登录方式">
        <el-radio-group v-model="form.authType">
          <el-radio-button v-for="(m, k) in authMeta" :key="k" :value="k">{{ m.label }}</el-radio-button>
        </el-radio-group>
        <div class="form-hint" style="width: 100%">{{ authMeta[form.authType].desc }}</div>
      </el-form-item>
      <el-form-item v-if="form.authType === 'password'" label="登录密码" :required="!server?.hasPassword">
        <el-input v-model="form.password" type="password" show-password autocomplete="new-password"
          :placeholder="savedHint(server?.hasPassword) || '服务器上该用户的密码'" />
        <div class="form-hint">密码用本机密钥加密保存在数据目录，页面和日志中都不会显示。</div>
      </el-form-item>
      <template v-if="form.authType === 'key'">
        <el-form-item label="私钥来源">
          <el-radio-group v-model="form.keySource">
            <el-radio value="path">私钥文件</el-radio>
            <el-radio value="content">粘贴私钥内容</el-radio>
          </el-radio-group>
        </el-form-item>
        <el-form-item v-if="form.keySource === 'path'" label="私钥文件" required>
          <el-input v-model="form.keyPath" class="mono" placeholder="~/.ssh/id_ed25519（Windows 如 C:/Users/me/.ssh/id_rsa）" />
        </el-form-item>
        <el-form-item v-else label="私钥内容" :required="!server?.hasKeyContent">
          <el-input v-model="form.keyContent" type="textarea" :rows="5" class="mono" autocomplete="off"
            :placeholder="savedHint(server?.hasKeyContent) || '-----BEGIN OPENSSH PRIVATE KEY-----\n……'" />
          <div class="form-hint">私钥内容加密保存在本机。</div>
        </el-form-item>
        <el-form-item label="私钥密码">
          <el-input v-model="form.passphrase" type="password" show-password autocomplete="new-password"
            :placeholder="savedHint(server?.hasPassphrase) || '私钥没有设置密码时留空'" />
        </el-form-item>
      </template>
      <el-form-item v-if="form.authType === 'agent'" label="">
        <div class="form-hint">会依次尝试 ssh-agent 中的密钥和 ~/.ssh 下未加密的 id_ed25519 / id_ecdsa / id_rsa。私钥有密码时请先 ssh-add，或改用「私钥」方式。</div>
      </el-form-item>
      <el-form-item label="sudo">
        <el-radio-group v-model="form.sudoMode">
          <el-radio value="">{{ sudoMeta[''].label }}</el-radio>
          <el-radio value="login" :disabled="form.authType !== 'password'">{{ sudoMeta.login.label }}</el-radio>
          <el-radio value="custom">{{ sudoMeta.custom.label }}</el-radio>
        </el-radio-group>
        <div class="form-hint" style="width: 100%">{{ sudoMeta[form.sudoMode].desc }}</div>
      </el-form-item>
      <el-form-item v-if="form.sudoMode === 'custom'" label="sudo 密码" :required="!server?.hasSudoPassword">
        <el-input v-model="form.sudoPassword" type="password" show-password autocomplete="new-password"
          :placeholder="savedHint(server?.hasSudoPassword) || '登录用户执行 sudo 时要输入的密码'" />
      </el-form-item>
      <el-form-item label="说明">
        <el-input v-model="form.description" placeholder="可选，如所属客户、环境" />
      </el-form-item>
      <el-form-item label="主机指纹">
        <span v-if="trusted" class="fp"><el-icon color="#16a34a"><Lock /></el-icon>
          <span class="mono">{{ trusted.fp || '（将在保存时记住测试连接时校验的指纹）' }}</span>
          <el-tag v-if="trusted.pending" size="small" type="warning" effect="plain">保存后生效</el-tag>
        </span>
        <span v-else class="muted">尚未确认。点击「测试连接」，核对服务器的主机指纹后信任；本机 known_hosts 中已有的主机会自动通过。</span>
      </el-form-item>
    </el-form>

    <div v-if="testing || test" v-loading="testing" element-loading-text="正在连接……" class="test-box">
      <template v-if="test">
        <el-alert v-if="test.hostKey?.status === 'unknown'" type="warning" :closable="false" show-icon title="首次连接该服务器，请核对主机指纹">
          <div class="hk">
            <div>服务器出示的主机密钥：<b class="mono">{{ test.hostKey.keyType }} {{ test.hostKey.fingerprint }}</b></div>
            <div class="muted">请与服务器管理员核对（在服务器上执行 <code>ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub</code>），一致后再信任。</div>
            <el-button type="warning" size="small" style="margin-top: 8px" @click="trustAndRetry()">指纹一致，信任并继续测试</el-button>
          </div>
        </el-alert>
        <el-alert v-else-if="test.hostKey?.status === 'mismatch'" type="error" :closable="false" show-icon title="主机密钥与之前信任的不一致">
          <div class="hk">
            <div>服务器出示：<b class="mono">{{ test.hostKey.fingerprint }}</b></div>
            <div>之前信任：<b class="mono">{{ test.hostKey.expected }}</b>（来自{{ test.hostKey.source }}）</div>
            <div class="muted">可能是服务器重装，也可能存在中间人攻击。请先与管理员核实。</div>
            <el-button type="danger" plain size="small" style="margin-top: 8px" @click="trustAndRetry(true)">已核实，信任新指纹</el-button>
          </div>
        </el-alert>
        <el-alert v-else :type="test.ok ? 'success' : 'error'" :closable="false" show-icon :title="test.ok ? '连接成功' : '连接失败'" :description="test.ok ? '' : test.message" />
        <div v-for="(r, i) in test.results" :key="i" class="row">
          <el-icon :color="statusColor[r.status]" size="16">
            <CircleCheckFilled v-if="r.status === 'ok'" />
            <WarningFilled v-else-if="r.status === 'warn'" />
            <CircleCloseFilled v-else-if="r.status === 'fail'" />
            <RemoveFilled v-else />
          </el-icon>
          <div class="name">{{ r.name }}</div>
          <div class="detail">{{ r.detail }}</div>
        </div>
      </template>
    </div>

    <template #footer>
      <el-button :icon="Connection" :loading="testing" @click="runTest">测试连接</el-button>
      <span style="flex: 1" />
      <el-button @click="visible = false">取消</el-button>
      <el-button type="primary" :loading="saving" @click="save">保存</el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.srv-form .mono :deep(input), .srv-form .mono :deep(textarea) { font-family: var(--mono); }
.addr { display: flex; gap: 8px; align-items: center; width: 100%; }
.fp { display: inline-flex; align-items: center; gap: 6px; }
.test-box { min-height: 60px; border-top: 1px solid #f0f0f0; padding-top: 12px; }
.hk { line-height: 1.8; }
.row { display: grid; grid-template-columns: 22px 110px 1fr; gap: 8px; padding: 7px 2px; border-bottom: 1px dashed #eee; align-items: start; font-size: 13px; }
.name { font-weight: 500; }
.detail { white-space: pre-wrap; word-break: break-all; color: #374151; }
:deep(.el-dialog__footer) { display: flex; align-items: center; }
</style>
