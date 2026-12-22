<script setup lang="ts">
import { ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { api, errMsg } from '../api'
import { markAuthed } from '../router'

const route = useRoute()
const router = useRouter()
const token = ref('')
const busy = ref(false)
const invalid = route.query.invalid === '1'

async function login() {
  if (!token.value.trim()) return
  busy.value = true
  try {
    await api.login(token.value.trim())
    markAuthed(true)
    const to = typeof route.query.redirect === 'string' && route.query.redirect.startsWith('/') ? route.query.redirect : '/'
    router.replace(to)
  } catch (e) {
    ElMessage.error(errMsg(e))
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="wrap">
    <el-card class="card" shadow="never">
      <h2>xxdeploy 发布编排器</h2>
      <el-alert v-if="invalid" type="error" :closable="false" show-icon title="链接中的访问令牌无效或已重新生成" style="margin-bottom: 14px" />
      <p class="muted">
        请使用启动 xxdeploy 时终端打印的链接访问；也可以粘贴访问令牌（数据目录下 <code>token</code> 文件的内容）。
      </p>
      <el-form @submit.prevent="login">
        <el-input v-model="token" type="password" show-password placeholder="访问令牌" size="large" autofocus />
        <el-button type="primary" size="large" :loading="busy" native-type="submit" style="width: 100%; margin-top: 14px">登录</el-button>
      </el-form>
    </el-card>
  </div>
</template>

<style scoped>
.wrap { min-height: 100%; display: flex; align-items: center; justify-content: center; }
.card { width: 420px; }
h2 { margin: 0 0 12px; }
</style>
