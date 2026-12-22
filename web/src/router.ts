import { createRouter, createWebHistory } from 'vue-router'
import { api } from './api'

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/', redirect: '/pipelines' },
    { path: '/login', name: 'login', component: () => import('./views/Login.vue'), meta: { public: true } },
    { path: '/pipelines', name: 'pipelines', component: () => import('./views/PipelineList.vue'), meta: { menu: 'pipelines' } },
    { path: '/pipelines/new', name: 'pipeline-new', component: () => import('./views/PipelineEdit.vue'), meta: { menu: 'pipelines' } },
    { path: '/pipelines/:id', name: 'pipeline-edit', component: () => import('./views/PipelineEdit.vue'), props: true, meta: { menu: 'pipelines' } },
    { path: '/servers', name: 'servers', component: () => import('./views/Servers.vue'), meta: { menu: 'servers' } },
    { path: '/repositories', name: 'repositories', component: () => import('./views/Repositories.vue'), meta: { menu: 'repositories' } },
    { path: '/executions', name: 'executions', component: () => import('./views/ExecutionHistory.vue'), meta: { menu: 'executions' } },
    { path: '/executions/:id', name: 'execution', component: () => import('./views/ExecutionDetail.vue'), props: true, meta: { menu: 'executions' } },
    { path: '/settings', name: 'settings', component: () => import('./views/Settings.vue'), meta: { menu: 'settings' } },
    { path: '/:pathMatch(.*)*', redirect: '/pipelines' },
  ],
})

let authed = false

router.beforeEach(async (to) => {
  if (to.meta.public || authed) return true
  try {
    await api.authCheck()
    authed = true
    return true
  } catch {
    return { name: 'login', query: { redirect: to.fullPath } }
  }
})

export function markAuthed(v: boolean) {
  authed = v
}
