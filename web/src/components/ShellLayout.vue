<script setup lang="ts">
import { computed } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NButton } from 'naive-ui'
import { useAuthStore } from '../stores/auth'
import { useThemeStore } from '../stores/theme'

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const theme = useThemeStore()

const navs = [
  { name: 'overview', path: '/', label: '概览' },
  { name: 'bots', path: '/bots', label: '机器人' },
  { name: 'bind', path: '/bind', label: '接入' },
  { name: 'rules', path: '/rules', label: '群规则' },
  { name: 'persona', path: '/persona', label: '人格' },
  { name: 'memory', path: '/memory', label: '记忆' },
  { name: 'stickers', path: '/stickers', label: '梗图/媒体' },
  { name: 'sessions', path: '/sessions', label: '会话' },
  { name: 'tools', path: '/tools', label: '工具' },
  { name: 'extensions', path: '/extensions', label: '扩展' },
  { name: 'schedule', path: '/schedule', label: '排期' },
  { name: 'providers', path: '/providers', label: '模型接入' },
  { name: 'settings', path: '/settings', label: '设置' },
  { name: 'backups', path: '/backups', label: '备份' },
  { name: 'logs', path: '/logs', label: '实时日志' },
  { name: 'debug', path: '/debug', label: '调试对话' },
]

const title = computed(() => (route.meta.title as string | undefined) ?? '')

function logout() {
  auth.logout()
  router.replace({ name: 'login' })
}
</script>

<template>
  <div class="shell">
    <aside class="sidebar">
      <div class="brand">
        <div class="brand-mark">p</div>
        <div>
          <div class="brand-name">peanuts</div>
          <div class="brand-sub">QQ Bot Console</div>
        </div>
      </div>
      <nav class="nav">
        <router-link
          v-for="n in navs"
          :key="n.name"
          :to="n.path"
          class="nav-item"
          :class="{ active: route.name === n.name }"
        >
          {{ n.label }}
        </router-link>
      </nav>
      <div class="sidebar-foot">
        <n-button size="small" quaternary @click="theme.toggle()">
          {{ theme.isDark ? '切换到浅色' : '切换到深色' }}
        </n-button>
        <n-button size="small" quaternary @click="logout">退出登录</n-button>
      </div>
    </aside>
    <div class="main">
      <header class="topbar">
        <div class="topbar-title">{{ title }}</div>
        <div class="topbar-actions">
          <n-button size="small" quaternary @click="theme.toggle()">{{ theme.isDark ? '浅色' : '深色' }}</n-button>
          <n-button size="small" quaternary @click="logout">退出</n-button>
        </div>
      </header>
      <nav class="mobile-nav">
        <router-link
          v-for="n in navs"
          :key="n.name"
          :to="n.path"
          class="nav-item"
          :class="{ active: route.name === n.name }"
        >
          {{ n.label }}
        </router-link>
      </nav>
      <main class="content">
        <router-view />
      </main>
    </div>
  </div>
</template>
