import { createRouter, createWebHashHistory } from 'vue-router'
import { getToken } from './api'
import ShellLayout from './components/ShellLayout.vue'
import LoginView from './views/LoginView.vue'
import OverviewView from './views/OverviewView.vue'
import LogsView from './views/LogsView.vue'
import DebugView from './views/DebugView.vue'
import BindView from './views/BindView.vue'
import BotsView from './views/BotsView.vue'
import RulesView from './views/RulesView.vue'
import PersonaView from './views/PersonaView.vue'
import MemoryView from './views/MemoryView.vue'
import KbView from './views/KbView.vue'
import StickersView from './views/StickersView.vue'
import SessionsView from './views/SessionsView.vue'
import ToolsView from './views/ToolsView.vue'
import ExtensionsView from './views/ExtensionsView.vue'
import ProvidersView from './views/ProvidersView.vue'
import SettingsView from './views/SettingsView.vue'
import ScheduleView from './views/ScheduleView.vue'
import BackupsView from './views/BackupsView.vue'

const router = createRouter({
  history: createWebHashHistory(),
  routes: [
    { path: '/login', name: 'login', component: LoginView, meta: { public: true, title: '登录' } },
    {
      path: '/',
      component: ShellLayout,
      children: [
        { path: '', name: 'overview', component: OverviewView, meta: { title: '概览' } },
        { path: 'bots', name: 'bots', component: BotsView, meta: { title: '机器人' } },
        { path: 'bind', name: 'bind', component: BindView, meta: { title: '接入绑定' } },
        { path: 'rules', name: 'rules', component: RulesView, meta: { title: '群规则' } },
        { path: 'persona', name: 'persona', component: PersonaView, meta: { title: '人格' } },
        { path: 'memory', name: 'memory', component: MemoryView, meta: { title: '记忆' } },
        { path: 'kb', name: 'kb', component: KbView, meta: { title: '知识库' } },
        { path: 'stickers', name: 'stickers', component: StickersView, meta: { title: '梗图/媒体' } },
        { path: 'sessions', name: 'sessions', component: SessionsView, meta: { title: '会话' } },
        { path: 'tools', name: 'tools', component: ToolsView, meta: { title: '工具' } },
        { path: 'extensions', name: 'extensions', component: ExtensionsView, meta: { title: '扩展' } },
        { path: 'schedule', name: 'schedule', component: ScheduleView, meta: { title: '排期' } },
        { path: 'providers', name: 'providers', component: ProvidersView, meta: { title: '模型接入' } },
        { path: 'settings', name: 'settings', component: SettingsView, meta: { title: '设置' } },
        { path: 'backups', name: 'backups', component: BackupsView, meta: { title: '备份' } },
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
