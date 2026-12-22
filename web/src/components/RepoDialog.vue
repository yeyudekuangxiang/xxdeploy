<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { Connection } from '@element-plus/icons-vue'
import { api, errMsg } from '../api'
import type { RepoAuth, RepoInfo, RepoInput, RepoType, Repository } from '../types'
import { repoAuthMeta } from '../utils'

const props = defineProps<{ repo: Repository | null; autoTest?: boolean; type?: RepoType }>()
const emit = defineEmits<{ (e: 'saved', r: Repository): void }>()
const visible = defineModel<boolean>({ required: true })

const form = ref<RepoInput>(blank('svn'))
const saving = ref(false)
const testing = ref(false)
const test = ref<RepoInfo | null>(null)
const isNew = computed(() => !props.repo)

function blank(type: RepoType): RepoInput {
  return { name: '', type, url: '', branch: '', authType: 'password', username: '', password: '', keyPath: '~/.ssh/id_ed25519', insecureTls: false, description: '' }
}

watch(visible, async (v) => {
  if (!v) return
  test.value = null
  const r = props.repo
  form.value = r
    ? { id: r.id, name: r.name, type: r.type, url: r.url, branch: r.branch, authType: r.authType, username: r.username, password: '',
        keyPath: r.keyPath || '~/.ssh/id_ed25519', insecureTls: r.insecureTls, description: r.description }
    : blank(props.type || 'svn')
  if (props.autoTest && r) {
    await nextTick()
    runTest()
  }
})

const authOptions = computed<RepoAuth[]>(() => (form.value.type === 'git' ? ['none', 'password', 'key'] : ['none', 'password']))
watch(() => form.value.type, () => {
  if (!authOptions.value.includes(form.value.authType)) form.value.authType = 'password'
})
const urlPlaceholder = computed(() =>
  form.value.type === 'git' ? 'https://git.example.com/team/myapp.git 或 git@git.example.com:team/myapp.git' : 'svn://svn.example.com/myapp/trunk 或 https://svn.example.com/repos/myapp/trunk',
)

async function runTest() {
  testing.value = true
  test.value = null
  try {
    test.value = await api.testRepo({ ...form.value })
  } catch (e) {
    ElMessage.error(errMsg(e))
  } finally {
    testing.value = false
  }
}

async function save() {
  saving.value = true
  try {
    const r = isNew.value ? await api.createRepo(form.value) : await api.updateRepo(props.repo!.id, form.value)
    ElMessage.success(isNew.value ? '已添加代码仓库' : '已保存')
    emit('saved', r)
    visible.value = false
  } catch (e) {
    ElMessage.error(errMsg(e))
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <el-dialog v-model="visible" :title="isNew ? '添加代码仓库' : `编辑代码仓库：${repo?.name}`" width="740px" top="6vh" :close-on-click-modal="false" append-to-body>
    <el-form :model="form" label-width="96px" class="repo-form">
      <el-form-item label="类型">
        <el-radio-group v-model="form.type" :disabled="!isNew">
          <el-radio-button value="svn">SVN</el-radio-button>
          <el-radio-button value="git">Git</el-radio-button>
        </el-radio-group>
      </el-form-item>
      <el-form-item label="仓库地址" required>
        <el-input v-model="form.url" class="mono" :placeholder="urlPlaceholder" />
        <div class="form-hint">{{ form.type === 'svn' ? '填写要发布的目录，通常是 trunk 或某个分支目录' : '拉取时可以在步骤中指定分支、标签或提交' }}</div>
      </el-form-item>
      <el-form-item v-if="form.type === 'git'" label="默认分支">
        <el-input v-model="form.branch" class="mono" placeholder="留空使用远程仓库的默认分支（如 main）" style="width: 320px" />
      </el-form-item>
      <el-form-item label="名称">
        <el-input v-model="form.name" placeholder="留空时根据地址生成，如 myapp/trunk" maxlength="60" />
      </el-form-item>
      <el-form-item label="登录方式">
        <el-radio-group v-model="form.authType">
          <el-radio-button v-for="k in authOptions" :key="k" :value="k">{{ repoAuthMeta[k].label }}</el-radio-button>
        </el-radio-group>
        <div class="form-hint" style="width: 100%">{{ repoAuthMeta[form.authType].desc }}</div>
      </el-form-item>
      <template v-if="form.authType === 'password'">
        <el-form-item label="用户名" required>
          <el-input v-model="form.username" class="mono" style="width: 320px" :placeholder="form.type === 'git' ? '使用访问令牌时 GitLab 可填 oauth2' : 'SVN 账号'" />
        </el-form-item>
        <el-form-item :label="form.type === 'git' ? '密码 / 令牌' : '密码'" :required="!repo?.hasPassword">
          <el-input v-model="form.password" type="password" show-password autocomplete="new-password"
            :placeholder="repo?.hasPassword ? '已保存，留空表示不修改' : form.type === 'git' ? '密码或访问令牌（推荐只读权限的令牌）' : 'SVN 密码'" />
          <div class="form-hint">加密保存在本机数据目录；拉取时{{ form.type === 'git' ? '由 xxdeploy 回答 git 的密码提问' : '经标准输入传给 svn' }}，不会出现在命令行和日志中。</div>
        </el-form-item>
      </template>
      <el-form-item v-if="form.authType === 'key'" label="私钥文件" required>
        <el-input v-model="form.keyPath" class="mono" placeholder="~/.ssh/id_ed25519" />
        <div class="form-hint">用于 ssh:// 或 git@ 形式的地址；私钥有密码时请先加入 ssh-agent，再选择「无需认证 / 本机凭据」。首次使用前请在终端执行一次 ssh -T 确认 Git 服务器的主机指纹。</div>
      </el-form-item>
      <el-form-item label="证书">
        <el-checkbox v-model="form.insecureTls">忽略 HTTPS 证书错误（仅用于内网自签名证书）</el-checkbox>
      </el-form-item>
      <el-form-item label="说明">
        <el-input v-model="form.description" placeholder="可选" />
      </el-form-item>
    </el-form>

    <div v-if="testing || test" v-loading="testing" element-loading-text="正在连接仓库……" class="test-box">
      <template v-if="test">
        <el-alert :type="test.ok ? 'success' : 'error'" :closable="false" show-icon :title="test.message" />
        <ul v-if="test.details.length" class="details">
          <li v-for="(d, i) in test.details" :key="i">{{ d }}</li>
        </ul>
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
.repo-form .mono :deep(input) { font-family: var(--mono); }
.test-box { min-height: 50px; border-top: 1px solid #f0f0f0; padding-top: 12px; }
.details { margin: 8px 0 0; padding-left: 20px; line-height: 1.8; font-size: 13px; color: #374151; word-break: break-all; }
:deep(.el-dialog__footer) { display: flex; align-items: center; }
</style>
