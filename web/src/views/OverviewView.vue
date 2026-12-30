<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { NButton, NSpin, NTag } from 'naive-ui'
import { ApiError, apiFetch } from '../api'
import type { ChannelStatus, StatusResponse } from '../types'
import { formatBytes, formatDuration, formatTime } from '../utils/format'

const status = ref<StatusResponse | null>(null)
const error = ref('')
const loading = ref(false)
let timer: number | undefined

async function refresh() {
  loading.value = true
  try {
    status.value = await apiFetch<StatusResponse>('/api/v1/status')
    error.value = ''
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = e instanceof Error ? e.message : '加载失败'
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  void refresh()
  timer = window.setInterval(() => {
    void refresh()
  }, 5000)
})

onBeforeUnmount(() => {
  if (timer !== undefined) window.clearInterval(timer)
})

const channels = computed<ChannelStatus[]>(() => status.value?.channels ?? [])
const warnings = computed(() => status.value?.config_warnings ?? [])

function stateType(state: string): 'success' | 'warning' | 'error' | 'default' {
  switch (state) {
    case 'connected':
      return 'success'
    case 'connecting':
    case 'reconnecting':
    case 'unbound':
      return 'warning'
    case 'disconnected':
      return 'error'
    default:
      return 'default'
  }
}

function stateLabel(state: string): string {
  switch (state) {
    case 'connected':
      return '已连接'
    case 'connecting':
      return '连接中'
    case 'reconnecting':
      return '重连中'
    case 'disconnected':
      return '已断开'
    case 'unbound':
      return '未绑定'
    case 'disabled':
      return '未启动'
    default:
      return state
  }
}
</script>

<template>
  <div class="page">
    <div v-if="error" class="warning-item">{{ error }}</div>

    <div v-if="!status && loading" class="card" style="display: grid; place-items: center; padding: 40px">
      <n-spin size="small" />
    </div>

    <template v-if="status">
      <div class="stat-grid">
        <div class="card">
          <div class="card-title">版本</div>
          <div class="stat-value">{{ status.version }}</div>
          <div class="stat-sub">启动于 {{ formatTime(status.started_at) }}</div>
        </div>
        <div class="card">
          <div class="card-title">运行时长</div>
          <div class="stat-value">{{ formatDuration(status.uptime_ms) }}</div>
          <div class="stat-sub">当前时间 {{ formatTime(status.now) }}</div>
        </div>
        <div class="card">
          <div class="card-title">内存（Go 运行时）</div>
          <div class="stat-value">{{ formatBytes(status.memory.heap_alloc_bytes) }}</div>
          <div class="stat-sub">
            Alloc {{ formatBytes(status.memory.alloc_bytes) }} · Sys {{ formatBytes(status.memory.sys_bytes) }}
          </div>
        </div>
        <div class="card">
          <div class="card-title">协程与 GC</div>
          <div class="stat-value">{{ status.memory.goroutines }} goroutines</div>
          <div class="stat-sub">GC 次数 {{ status.memory.num_gc }}</div>
        </div>
      </div>

      <div class="card">
        <div class="card-title" style="display: flex; align-items: center; justify-content: space-between">
          <span>通道健康</span>
          <n-button size="tiny" quaternary :loading="loading" @click="refresh">刷新</n-button>
        </div>
        <div v-if="!channels.length" class="muted">未配置启用的通道</div>
        <div v-else class="channel-list">
          <div v-for="ch in channels" :key="ch.id" class="channel-row">
            <span class="channel-id">{{ ch.id }}</span>
            <n-tag size="small" :type="stateType(ch.state)" :bordered="false">{{ stateLabel(ch.state) }}</n-tag>
            <router-link v-if="ch.state === 'unbound'" to="/bind" class="bind-hint-link">去扫码绑定</router-link>
            <span class="channel-meta">
              <template v-if="ch.since">状态始于 {{ formatTime(ch.since) }}</template>
              <template v-if="ch.last_event_at"> · 最近事件 {{ formatTime(ch.last_event_at) }}</template>
            </span>
            <div v-if="ch.last_error" class="channel-error">{{ ch.last_error }}</div>
          </div>
        </div>
      </div>

      <div v-if="warnings.length" class="card">
        <div class="card-title">配置警告</div>
        <div class="warning-list">
          <div v-for="(w, i) in warnings" :key="i" class="warning-item">{{ w }}</div>
        </div>
      </div>
    </template>
  </div>
</template>
