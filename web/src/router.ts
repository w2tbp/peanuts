import { createRouter, createWebHashHistory } from 'vue-router'
import { getToken } from './api'
import ShellLayout from './components/ShellLayout.vue'
import LoginView from './views/LoginView.vue'
import OverviewView from './views/OverviewView.vue'
import LogsView from './views/LogsView.vue'
import DebugView from './views/DebugView.vue'
import BindView from './views/BindView.vue'

const router = createRouter({
  history: createWebHashHistory(),
  routes: [
    { path: '/login', name: 'login', component: LoginView, meta: { public: true, title: '登录' } },
    {
      path: '/',
      component: ShellLayout,
      children: [
        { path: '', name: 'overview', component: OverviewView, meta: { title: '概览' } },
        { path: 'bind', name: 'bind', component: BindView, meta: { title: '接入绑定' } },
        { path: 'logs', name: 'logs', component: LogsView, meta: { title: '实时日志' } },
        { path: 'debug', name: 'debug', component: DebugView, meta: { title: '调试对话' } },
      ],
    },
    { path: '/:pathMatch(.*)*', redirect: '/' },
  ],
})

router.beforeEach((to) => {
  const authed = getToken() !== ''
  if (!to.meta.public && !authed) {
    return { name: 'login', query: { redirect: to.fullPath } }
  }
  if (to.name === 'login' && authed) {
    return { name: 'overview' }
  }
  return true
})

router.afterEach((to) => {
  const title = (to.meta.title as string | undefined) ?? ''
  document.title = title ? `${title} · peanuts` : 'peanuts'
})

export default router
