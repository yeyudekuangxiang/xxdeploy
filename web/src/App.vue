<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRoute } from 'vue-router'
import { ElMessage } from 'element-plus'
import { Coin, Files, Histogram, Monitor, Setting } from '@element-plus/icons-vue'
import zhCn from 'element-plus/es/locale/lang/zh-cn'
import { api, errMsg } from './api'

const route = useRoute()
const bare = computed(() => route.meta.public === true)
const active = computed(() => (route.meta.menu as string) || 'pipelines')
const operator = ref('')
const version = ref('')
const desktop = ref(false)

onMounted(async () => {
  try {
    const r = await api.authCheck()
    operator.value = r.operator
    version.value = r.version
    desktop.value = !!r.desktop
  } catch {
    /* 未登录时由路由守卫处理 */
  }
})

// 桌面版：同一个服务也可以在系统浏览器中打开（例如需要多开标签页时）
async function openInBrowser() {
  try {
    await api.openInBrowser()
  } catch (e) {
    ElMessage.error(errMsg(e))
  }
}
</script>

<template>
  <el-config-provider :locale="zhCn">
    <router-view v-if="bare" />
    <el-container v-else class="layout">
      <el-aside width="200px" class="aside">
        <div class="brand">
          <div class="logo">xx</div>
          <div>
            <div class="brand-name">xxdeploy</div>
            <div class="brand-sub">发布编排器</div>
          </div>
        </div>
        <el-menu :default-active="active" router class="menu">
          <el-menu-item index="pipelines" :route="{ name: 'pipelines' }">
            <el-icon><Files /></el-icon><span>发布流程</span>
          </el-menu-item>
          <el-menu-item index="servers" :route="{ name: 'servers' }">
            <el-icon><Monitor /></el-icon><span>服务器</span>
          </el-menu-item>
          <el-menu-item index="repositories" :route="{ name: 'repositories' }">
            <el-icon><Coin /></el-icon><span>代码仓库</span>
          </el-menu-item>
          <el-menu-item index="executions" :route="{ name: 'executions' }">
            <el-icon><Histogram /></el-icon><span>执行历史</span>
          </el-menu-item>
          <el-menu-item index="settings" :route="{ name: 'settings' }">
            <el-icon><Setting /></el-icon><span>设置</span>
          </el-menu-item>
        </el-menu>
        <div class="aside-foot">
          <div v-if="operator">操作人：{{ operator }}</div>
          <div>{{ desktop ? '桌面版' : '仅本机访问' }} · {{ version || 'dev' }}</div>
          <a v-if="desktop" class="foot-link" @click="openInBrowser">在浏览器中打开</a>
        </div>
      </el-aside>
      <el-main class="main">
        <router-view :key="route.fullPath" />
      </el-main>
    </el-container>
  </el-config-provider>
</template>

<style scoped>
.layout { height: 100%; }
.aside { background: #fff; border-right: 1px solid #e5e7eb; display: flex; flex-direction: column; }
.brand { display: flex; align-items: center; gap: 10px; padding: 18px 18px 14px; }
.logo {
  width: 34px; height: 34px; border-radius: 8px; background: #2563eb; color: #fff;
  display: flex; align-items: center; justify-content: center; font-weight: 700; font-size: 15px;
}
.brand-name { font-weight: 700; font-size: 16px; }
.brand-sub { font-size: 12px; color: #6b7280; }
.menu { border-right: none; flex: 1; }
.aside-foot { padding: 12px 18px; font-size: 12px; color: #9ca3af; line-height: 1.7; border-top: 1px solid #f0f0f0; }
.foot-link { color: #6b7280; cursor: pointer; }
.foot-link:hover { color: #1d4ed8; }
.main { padding: 0; overflow: auto; }
</style>
