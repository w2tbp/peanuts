<script setup lang="ts">
import { computed, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NButton } from 'naive-ui'
import { useAuthStore } from '../stores/auth'
import { useThemeStore } from '../stores/theme'

interface NavItem {
  name: string
  path: string
  label: string
  icon: string
}

interface NavGroup {
  label: string
  items: NavItem[]
}

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const theme = useThemeStore()

const collapsed = ref(localStorage.getItem('peanuts.sidebar_collapsed') === '1')

function toggleSidebar() {
  collapsed.value = !collapsed.value
  localStorage.setItem('peanuts.sidebar_collapsed', collapsed.value ? '1' : '0')
}

const navGroups: NavGroup[] = [
  {
    label: '运行监控',
    items: [
      {
        name: 'overview',
        path: '/',
        label: '概览',
        icon: 'M3 13h8V3H3v10zm0 8h8v-6H3v6zm10 0h8V11h-8v10zm0-18v6h8V3h-8z',
      },
      {
        name: 'logs',
        path: '/logs',
        label: '实时日志',
        icon: 'M4 5h16v2H4V5zm0 6h16v2H4v-2zm0 6h10v2H4v-2z',
      },
      {
        name: 'debug',
        path: '/debug',
        label: '调试对话',
        icon: 'M20 2H4c-1.1 0-2 .9-2 2v18l4-4h14c1.1 0 2-.9 2-2V4c0-1.1-.9-2-2-2z',
      },
    ],
  },
  {
    label: '机器人与对话',
    items: [
      {
        name: 'bots',
        path: '/bots',
        label: '机器人',
        icon: 'M12 2a2 2 0 0 1 2 2c0 .74-.4 1.39-1 1.73V7h1a7 7 0 0 1 7 7h1a1 1 0 0 1 1 1v3a1 1 0 0 1-1 1h-1v1a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-1H2a1 1 0 0 1-1-1v-3a1 1 0 0 1 1-1h1a7 7 0 0 1 7-7h1V5.73c-.6-.34-1-.99-1-1.73a2 2 0 0 1 2-2zM7.5 13A1.5 1.5 0 0 0 6 14.5 1.5 1.5 0 0 0 7.5 16 1.5 1.5 0 0 0 9 14.5 1.5 1.5 0 0 0 7.5 13zm9 0a1.5 1.5 0 0 0-1.5 1.5 1.5 1.5 0 0 0 1.5 1.5 1.5 1.5 0 0 0 1.5-1.5 1.5 1.5 0 0 0-1.5-1.5z',
      },
      {
        name: 'bind',
        path: '/bind',
        label: '接入',
        icon: 'M3.9 12c0-1.71 1.39-3.1 3.1-3.1h4V7H7a5 5 0 0 0 0 10h4v-1.9H7c-1.71 0-3.1-1.39-3.1-3.1zM8 13h8v-2H8v2zm9-6h-4v1.9h4c1.71 0 3.1 1.39 3.1 3.1s-1.39 3.1-3.1 3.1h-4V17h4a5 5 0 0 0 0-10z',
      },
      {
        name: 'rules',
        path: '/rules',
        label: '群规则',
        icon: 'M12 1L3 5v6c0 5.55 3.84 10.74 9 12 5.16-1.26 9-6.45 9-12V5l-9-4z',
      },
      {
        name: 'persona',
        path: '/persona',
        label: '人格',
        icon: 'M12 12c2.21 0 4-1.79 4-4s-1.79-4-4-4-4 1.79-4 4 1.79 4 4 4zm0 2c-2.67 0-8 1.34-8 4v2h16v-2c0-2.66-5.33-4-8-4z',
      },
      {
        name: 'sessions',
        path: '/sessions',
        label: '会话',
        icon: 'M21 6h-2v9H6v2c0 .55.45 1 1 1h11l4 4V7c0-.55-.45-1-1-1zm-4 6V3c0-.55-.45-1-1-1H3c-.55 0-1 .45-1 1v14l4-4h10c.55 0 1-.45 1-1z',
      },
    ],
  },
  {
    label: '记忆与知识',
    items: [
      {
        name: 'memory',
        path: '/memory',
        label: '记忆',
        icon: 'M12 3a9 9 0 0 0-9 9c0 3.31 1.8 6.2 4.47 7.75L9 17.5A6.5 6.5 0 1 1 18.5 12h-2l3.25 3.75L23 12h-2a9 9 0 0 0-9-9z',
      },
      {
        name: 'kb',
        path: '/kb',
        label: '知识库',
        icon: 'M18 2H6c-1.1 0-2 .9-2 2v16c0 1.1.9 2 2 2h12c1.1 0 2-.9 2-2V4c0-1.1-.9-2-2-2zM6 4h5v8l-2.5-1.5L6 12V4z',
      },
      {
        name: 'stickers',
        path: '/stickers',
        label: '梗图/媒体',
        icon: 'M21 19V5c0-1.1-.9-2-2-2H5c-1.1 0-2 .9-2 2v14c0 1.1.9 2 2 2h14c1.1 0 2-.9 2-2zM8.5 13.5l2.5 3.01L14.5 12l4.5 6H5l3.5-4.5z',
      },
    ],
  },
  {
    label: '能力与系统',
    items: [
      {
        name: 'tools',
        path: '/tools',
        label: '工具',
        icon: 'M22.7 19l-9.1-9.1c.9-2.3.4-5-1.5-6.9-2-2-5-2.4-7.4-1.3L9 6 6 9 1.6 4.7C.4 7.1.9 10.1 2.9 12.1c1.9 1.9 4.6 2.4 6.9 1.5l9.1 9.1c.4.4 1 .4 1.4 0l2.3-2.3c.5-.4.5-1.1.1-1.4z',
      },
      {
        name: 'extensions',
        path: '/extensions',
        label: '扩展',
        icon: 'M20.5 11H19V7c0-1.1-.9-2-2-2h-4V3.5a2.5 2.5 0 0 0-5 0V5H4c-1.1 0-1.99.9-1.99 2v3.8H3.5a2.7 2.7 0 0 1 0 5.4H2V20c0 1.1.9 2 2 2h3.8v-1.5a2.7 2.7 0 0 1 5.4 0V22H17c1.1 0 2-.9 2-2v-4h1.5a2.5 2.5 0 0 0 0-5z',
      },
      {
        name: 'schedule',
        path: '/schedule',
        label: '排期',
        icon: 'M11.99 2C6.47 2 2 6.48 2 12s4.47 10 9.99 10C17.52 22 22 17.52 22 12S17.52 2 11.99 2zM12 20c-4.42 0-8-3.58-8-8s3.58-8 8-8 8 3.58 8 8-3.58 8-8 8zm.5-13H11v6l5.25 3.15.75-1.23-4.5-2.67z',
      },
      {
        name: 'providers',
        path: '/providers',
        label: '模型接入',
        icon: 'M12 2L2 7l10 5 10-5-10-5zm0 11.5L2 8.5v3l10 5 10-5v-3l-10 5zm0 4L2 12.5v3l10 5 10-5v-3l-10 5z',
      },
      {
        name: 'settings',
        path: '/settings',
        label: '设置',
        icon: 'M19.14 12.94c.04-.31.06-.63.06-.94s-.02-.63-.06-.94l2.03-1.58a.49.49 0 0 0 .12-.61l-1.92-3.32a.49.49 0 0 0-.59-.22l-2.39.96a7.03 7.03 0 0 0-1.62-.94l-.36-2.54a.484.484 0 0 0-.48-.41h-3.84a.484.484 0 0 0-.48.41l-.36 2.54c-.59.24-1.13.57-1.62.94l-2.39-.96a.49.49 0 0 0-.59.22L2.74 8.87a.48.48 0 0 0 .12.61l2.03 1.58c-.04.31-.06.63-.06.94s.02.63.06.94l-2.03 1.58a.49.49 0 0 0-.12.61l1.92 3.32c.12.22.37.29.59.22l2.39-.96c.5.37 1.03.7 1.62.94l.36 2.54c.05.24.24.41.48.41h3.84c.24 0 .44-.17.48-.41l.36-2.54c.59-.24 1.13-.56 1.62-.94l2.39.96c.22.08.47 0 .59-.22l1.92-3.32a.49.49 0 0 0-.12-.61l-2.01-1.58zM12 15.6A3.6 3.6 0 1 1 12 8.4a3.6 3.6 0 0 1 0 7.2z',
      },
      {
        name: 'backups',
        path: '/backups',
        label: '备份',
        icon: 'M19 12v7H5v-7H3v7c0 1.1.9 2 2 2h14c1.1 0 2-.9 2-2v-7h-2zm-6 .67l2.59-2.58L17 11.5l-5 5-5-5 1.41-1.41L11 12.67V3h2v9.67z',
      },
    ],
  },
]

const flatNavs = computed(() => navGroups.flatMap((g) => g.items))
const title = computed(() => (route.meta.title as string | undefined) ?? '')
const currentGroup = computed(() => {
  const cur = navGroups.find((g) => g.items.some((i) => i.name === route.name))
  return cur?.label ?? ''
})

function logout() {
  auth.logout()
  router.replace({ name: 'login' })
}
</script>

<template>
  <div class="shell" :class="{ 'sidebar-collapsed': collapsed }">
    <aside class="sidebar">
      <div class="brand">
        <div class="brand-mark">p</div>
        <div v-show="!collapsed" class="brand-text">
          <div class="brand-name">peanuts</div>
          <div class="brand-sub">QQ Bot Console</div>
        </div>
        <button
          type="button"
          class="sidebar-toggle"
          :title="collapsed ? '展开侧边栏' : '收起侧边栏'"
          @click="toggleSidebar"
        >
          <svg viewBox="0 0 24 24" width="16" height="16" fill="currentColor" aria-hidden="true">
            <path
              v-if="collapsed"
              d="M8.59 16.59L13.17 12 8.59 7.41 10 6l6 6-6 6-1.41-1.41z"
            />
            <path
              v-else
              d="M15.41 16.59L10.83 12l4.58-4.59L14 6l-6 6 6 6 1.41-1.41z"
            />
          </svg>
        </button>
      </div>
      <nav class="nav">
        <div v-for="group in navGroups" :key="group.label" class="nav-group">
          <div v-show="!collapsed" class="nav-group-label">{{ group.label }}</div>
          <router-link
            v-for="n in group.items"
            :key="n.name"
            :to="n.path"
            class="nav-item"
            :class="{ active: route.name === n.name }"
            :title="collapsed ? n.label : undefined"
          >
            <svg class="nav-icon" viewBox="0 0 24 24" width="16" height="16" fill="currentColor" aria-hidden="true">
              <path :d="n.icon" />
            </svg>
            <span v-show="!collapsed" class="nav-label">{{ n.label }}</span>
          </router-link>
        </div>
      </nav>
      <div class="sidebar-foot">
        <n-button size="small" quaternary block @click="theme.toggle()">
          {{ collapsed ? (theme.isDark ? '☀' : '☾') : theme.isDark ? '切换到浅色' : '切换到深色' }}
        </n-button>
        <n-button size="small" quaternary block @click="logout">
          {{ collapsed ? '退出' : '退出登录' }}
        </n-button>
      </div>
    </aside>
    <div class="main">
      <header class="topbar">
        <div class="topbar-crumb">
          <span v-if="currentGroup" class="topbar-group">{{ currentGroup }}</span>
          <span v-if="currentGroup" class="topbar-sep">/</span>
          <span class="topbar-title">{{ title }}</span>
        </div>
        <div class="topbar-desktop-actions">
          <router-link v-if="route.name !== 'debug'" to="/debug" class="topbar-pill">调试对话</router-link>
          <router-link v-if="route.name !== 'logs'" to="/logs" class="topbar-pill">实时日志</router-link>
        </div>
        <div class="topbar-actions">
          <n-button size="small" quaternary @click="theme.toggle()">{{ theme.isDark ? '浅色' : '深色' }}</n-button>
          <n-button size="small" quaternary @click="logout">退出</n-button>
        </div>
      </header>
      <nav class="mobile-nav">
        <router-link
          v-for="n in flatNavs"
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
