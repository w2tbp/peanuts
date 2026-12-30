<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { NButton, NInput, NSelect, NTag, useMessage } from 'naive-ui'
import { ApiError, apiFetch } from '../api'
import type { LogEntry, LogsResponse, TicketResponse } from '../types'
import { formatLogTime } from '../utils/format'

const LEVEL_OPTIONS = [
  { label: '全部级别', value: 'all' },
  { label: 'DEBUG', value: 'debug' },
  { label: 'INFO', value: 'info' },
  { label: 'WARN', value: 'warn' },
  { label: 'ERROR', value: 'error' },
]

const RANK: Record<string, number> = { debug: 0, info: 1, warn: 2, warning: 2, error: 3 }
const MAX_ENTRIES = 1500
const HISTORY_LIMIT = 300

const message = useMessage()
const level = ref('all')
const keyword = ref('')
const entries = ref<LogEntry[]>([])
const connected = ref(false)
const reconnecting = ref(false)
const autoScroll = ref(true)
const loadingHistory = ref(false)
const listEl = ref<HTMLElement | null>(null)

let source: EventSource | null = null
let reconnectTimer: number | undefined
let stopped = false

function passes(e: LogEntry): boolean {
  if (level.value === 'all') return true
  return (RANK[e.level.toLowerCase()] ?? 1) >= (RANK[level.value] ?? 0)
}

const filtered = computed(() => {
  const kw = keyword.value.trim().toLowerCase()
  return entries.value.filter((e) => {
    if (!kw) return true
    const attrs = e.attrs ? JSON.stringify(e.attrs) : ''
    return e.message.toLowerCase().includes(kw) || attrs.toLowerCase().includes(kw)
  })
})

const connectionType = computed<'success' | 'warning' | 'error'>(() => {
  if (connected.value) return 'success'
  if (reconnecting.value) return 'warning'
  return 'error'
})

const connectionLabel = computed(() => {
  if (connected.value) return 'SSE 已连接'
  if (reconnecting.value) return '重连中…'
  return '未连接'
})

async function scrollToBottom() {
  if (!autoScroll.value) return
  await nextTick()
  const el = listEl.value
  if (el) el.scrollTop = el.scrollHeight
}

function pushEntry(e: LogEntry) {
  entries.value.push(e)
  if (entries.value.length > MAX_ENTRIES) {
    entries.value.splice(0, entries.value.length - MAX_ENTRIES)
  }
  void scrollToBottom()
}

async function loadHistory() {
  loadingHistory.value = true
  try {
    const params = new URLSearchParams({ limit: String(HISTORY_LIMIT) })
    if (level.value !== 'all') params.set('level', level.value)
    const res = await apiFetch<LogsResponse>(`/api/v1/logs?${params.toString()}`)
    entries.value = res.entries ?? []
    void scrollToBottom()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    message.error(e instanceof Error ? e.message : '加载日志失败')
  } finally {
    loadingHistory.value = false
  }
}

function scheduleReconnect() {
  if (stopped || reconnectTimer !== undefined) return
  reconnectTimer = window.setTimeout(() => {
    reconnectTimer = undefined
    void connect()
  }, 2000)
}

async function connect() {
  if (stopped) return
  reconnecting.value = false
  try {
    const { ticket } = await apiFetch<TicketResponse>('/api/v1/events/ticket', { method: 'POST' })
    if (stopped) return
    const es = new EventSource(`/api/v1/events?ticket=${encodeURIComponent(ticket)}`)
    source = es
    es.addEventListener('ready', () => {
      if (source !== es) return
      connected.value = true
      reconnecting.value = false
    })
    es.addEventListener('log', (ev: Event) => {
      if (source !== es) return
      try {
        const entry = JSON.parse((ev as MessageEvent<string>).data) as LogEntry
        if (passes(entry)) pushEntry(entry)
      } catch {
        // Ignore malformed frames.
      }
    })
    es.onerror = () => {
      // A consumed ticket cannot be reused, so close and fetch a fresh one.
      es.close()
      if (source === es) source = null
      connected.value = false
      if (stopped) return
      reconnecting.value = true
      scheduleReconnect()
    }
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    connected.value = false
    if (stopped) return
    reconnecting.value = true
    scheduleReconnect()
  }
}

function disconnect() {
  stopped = true
  if (reconnectTimer !== undefined) {
    window.clearTimeout(reconnectTimer)
    reconnectTimer = undefined
  }
  if (source) {
    source.close()
    source = null
  }
  connected.value = false
}

function clearEntries() {
  entries.value = []
}

function formatPlain(e: LogEntry): string {
  const attrs = e.attrs && Object.keys(e.attrs).length ? ' ' + JSON.stringify(e.attrs) : ''
  return `${e.time} [${e.level.toUpperCase()}] ${e.message}${attrs}`
}

async function copyText(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    // Fall back to execCommand below.
  }
  const ta = document.createElement('textarea')
  ta.value = text
  ta.style.position = 'fixed'
  ta.style.opacity = '0'
  document.body.appendChild(ta)
  ta.select()
  let ok = false
  try {
    ok = document.execCommand('copy')
  } catch {
    ok = false
  }
  ta.remove()
  return ok
}

async function copyVisible() {
  if (!filtered.value.length) {
    message.info('没有可复制的日志')
    return
  }
  const ok = await copyText(filtered.value.map(formatPlain).join('\n'))
  if (ok) {
    message.success(`已复制 ${filtered.value.length} 条日志`)
  } else {
    message.error('复制失败（浏览器可能限制剪贴板权限）')
  }
}

watch(level, () => {
  void loadHistory()
})

onMounted(() => {
  void loadHistory()
  void connect()
})

onBeforeUnmount(() => {
  disconnect()
})
</script>

<template>
  <div class="page logs-page">
    <div class="logs-layout">
      <div class="toolbar">
        <n-select v-model:value="level" :options="LEVEL_OPTIONS" size="small" style="width: 128px" />
        <n-input
          v-model:value="keyword"
          size="small"
          placeholder="搜索消息或字段"
          clearable
          style="width: 240px; max-width: 100%"
        />
        <n-tag size="small" :type="connectionType" :bordered="false">{{ connectionLabel }}</n-tag>
        <div class="toolbar-spacer" />
        <n-button size="small" :loading="loadingHistory" @click="loadHistory">刷新历史</n-button>
        <n-button size="small" @click="copyVisible">复制显示</n-button>
        <n-button size="small" @click="clearEntries">清空</n-button>
      </div>
      <div class="log-toolbar">
        <label class="auto-scroll">
          <input v-model="autoScroll" type="checkbox" />
          自动滚动到底部
        </label>
        <span class="muted">显示 {{ filtered.length }} / 缓存 {{ entries.length }} 条（上限 {{ MAX_ENTRIES }}）</span>
      </div>
      <div ref="listEl" class="log-list mono">
        <div v-if="!filtered.length" class="log-empty">暂无日志</div>
        <div v-for="(e, i) in filtered" :key="i" class="log-row">
          <span class="log-time">{{ formatLogTime(e.time) }}</span>
          <span class="log-level" :class="'lvl-' + e.level.toLowerCase()">{{ e.level.toUpperCase() }}</span>
          <span class="log-msg">{{ e.message }}</span>
          <span v-if="e.attrs && Object.keys(e.attrs).length" class="log-attrs">{{ JSON.stringify(e.attrs) }}</span>
        </div>
      </div>
    </div>
  </div>
</template>
