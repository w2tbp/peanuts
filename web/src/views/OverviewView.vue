<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { NButton, NSpin, NTag } from 'naive-ui'
import { ApiError, apiFetch } from '../api'
import type { ChannelStatus, StatusResponse, UsageDayView, UsageView } from '../types'
import { formatBytes, formatDuration, formatTime } from '../utils/format'

const status = ref<StatusResponse | null>(null)
const error = ref('')
const loading = ref(false)
let timer: number | undefined

const usage = ref<UsageView | null>(null)
const usageDays = ref(30)
const usageRanges = [7, 30, 90]
const usageLoading = ref(false)
const usageError = ref('')
const hoveredDay = ref<UsageDayView | null>(null)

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

async function loadUsage() {
  usageLoading.value = true
  try {
    usage.value = await apiFetch<UsageView>(`/api/v1/usage?days=${usageDays.value}`)
    usageError.value = ''
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    usageError.value = e instanceof Error ? e.message : '用量加载失败'
  } finally {
    usageLoading.value = false
  }
}

function setUsageDays(days: number) {
  if (usageDays.value === days) return
  usageDays.value = days
  hoveredDay.value = null
  void loadUsage()
}

onMounted(() => {
  void refresh()
  void loadUsage()
  timer = window.setInterval(() => {
    void refresh()
  }, 5000)
})

onBeforeUnmount(() => {
  if (timer !== undefined) window.clearInterval(timer)
})

const channels = computed<ChannelStatus[]>(() => status.value?.channels ?? [])
const warnings = computed(() => status.value?.config_warnings ?? [])
const usageSeries = computed<UsageDayView[]>(() => usage.value?.series ?? [])
const usageTotalTokens = computed(() => (usage.value?.totals.input_tokens ?? 0) + (usage.value?.totals.output_tokens ?? 0))
const usagePeak = computed(() => Math.max(0, ...usageSeries.value.map(dayTokens)))
const usageActiveDays = computed(() => usageSeries.value.filter((d) => d.turns > 0).length)
const connectedCount = computed(() => channels.value.filter((c) => c.state === 'connected').length)

function fmtNum(n: number): string {
  return n.toLocaleString('zh-CN')
}

function dayTokens(d: UsageDayView): number {
  return d.input_tokens + d.output_tokens
}

function barHeight(d: UsageDayView): string {
  const tokens = dayTokens(d)
  if (tokens <= 0) return '2px'
  return `${Math.max(4, (tokens / Math.max(1, usagePeak.value)) * 100)}%`
}

function avgDuration(): string {
  const totals = usage.value?.totals
  if (!totals || totals.turns <= 0) return '—'
  const ms = totals.duration_ms / totals.turns
  if (ms < 1000) return `${Math.round(ms)} ms`
  return `${(ms / 1000).toFixed(1)} s`
}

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

function stateDotClass(state: string): string {
  switch (state) {
    case 'connected':
      return 'ok'
    case 'connecting':
    case 'reconnecting':
    case 'unbound':
      return 'warn'
    case 'disconnected':
      return 'err'
    default:
      return 'idle'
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

    <div v-if="!status && loading" class="card center-box" style="padding: 48px">
      <n-spin size="small" />
    </div>

    <template v-if="status">
      <div class="quick-bar">
        <div class="quick-status">
          <span class="status-dot" :class="connectedCount > 0 ? 'ok' : 'idle'"></span>
          <span>
            运行中 · {{ connectedCount }}/{{ channels.length }} 通道在线
          </span>
        </div>
        <div class="quick-links">
          <router-link to="/debug" class="quick-link">调试对话</router-link>
          <router-link to="/kb" class="quick-link">知识库</router-link>
          <router-link to="/logs" class="quick-link">实时日志</router-link>
          <router-link to="/bots" class="quick-link">机器人</router-link>
          <router-link to="/providers" class="quick-link">模型接入</router-link>
        </div>
      </div>

      <div class="stat-grid">
        <div class="card stat-card">
          <div class="card-title">版本</div>
          <div class="stat-value mono">{{ status.version }}</div>
          <div class="stat-sub">启动于 {{ formatTime(status.started_at) }}</div>
        </div>
        <div class="card stat-card">
          <div class="card-title">运行时长</div>
          <div class="stat-value">{{ formatDuration(status.uptime_ms) }}</div>
          <div class="stat-sub">当前 {{ formatTime(status.now) }}</div>
        </div>
        <div class="card stat-card">
          <div class="card-title">内存（Go 运行时）</div>
          <div class="stat-value">{{ formatBytes(status.memory.heap_alloc_bytes) }}</div>
          <div class="stat-sub">
            Alloc {{ formatBytes(status.memory.alloc_bytes) }} · Sys {{ formatBytes(status.memory.sys_bytes) }}
          </div>
        </div>
        <div class="card stat-card">
          <div class="card-title">协程与 GC</div>
          <div class="stat-value">{{ fmtNum(status.memory.goroutines) }} <span class="stat-unit">goroutines</span></div>
          <div class="stat-sub">GC 次数 {{ fmtNum(status.memory.num_gc) }}</div>
        </div>
      </div>

      <div class="card">
        <div class="card-head">
          <div class="card-title">用量趋势（{{ usage?.days ?? usageDays }} 天）</div>
          <div class="usage-controls">
            <div class="filter-chips">
              <button
                v-for="d in usageRanges"
                :key="d"
                type="button"
                class="filter-chip"
                :class="{ active: usageDays === d }"
                @click="setUsageDays(d)"
              >
                {{ d }} 天
              </button>
            </div>
            <n-button size="tiny" quaternary :loading="usageLoading" @click="loadUsage">刷新</n-button>
          </div>
        </div>
        <div v-if="usageError" class="warning-item usage-error">{{ usageError }}</div>
        <div v-if="!usage && usageLoading" class="center-box">
          <n-spin size="small" />
        </div>
        <template v-if="usage">
          <div class="stat-grid usage-stats">
            <div class="usage-stat">
              <div class="card-title">总 Token</div>
              <div class="stat-value">{{ fmtNum(usageTotalTokens) }}</div>
              <div class="stat-sub">
                输入 {{ fmtNum(usage.totals.input_tokens) }} · 输出 {{ fmtNum(usage.totals.output_tokens) }}
              </div>
            </div>
            <div class="usage-stat">
              <div class="card-title">对话回合</div>
              <div class="stat-value">{{ fmtNum(usage.totals.turns) }}</div>
              <div class="stat-sub">活跃 {{ usageActiveDays }} 天 · 错误 {{ usage.totals.errors }} 次</div>
            </div>
            <div class="usage-stat">
              <div class="card-title">缓存命中 Token</div>
              <div class="stat-value">{{ fmtNum(usage.totals.cached_tokens) }}</div>
              <div class="stat-sub">按 Provider 返回的 cached tokens 统计</div>
            </div>
            <div class="usage-stat">
              <div class="card-title">平均耗时</div>
              <div class="stat-value">{{ avgDuration() }}</div>
              <div class="stat-sub">每回合平均，共 {{ (usage.totals.duration_ms / 1000).toFixed(1) }} 秒</div>
            </div>
          </div>
          <div class="usage-chart-wrap" @mouseleave="hoveredDay = null">
            <div class="usage-chart-head muted">
              <span v-if="hoveredDay" class="usage-hover-info">
                <strong>{{ hoveredDay.day }}</strong>：{{ fmtNum(dayTokens(hoveredDay)) }} Token ·
                {{ hoveredDay.turns }} 回合<template v-if="hoveredDay.errors > 0"> · {{ hoveredDay.errors }} 次错误</template>
              </span>
              <span v-else>{{ usage.from }} → {{ usage.to }}</span>
              <span>每日 Token（输入 + 输出）<template v-if="usage.totals.errors > 0"> · 警示色为含错误回合</template></span>
            </div>
            <div class="usage-chart" role="img" aria-label="每日 Token 用量柱状图">
              <div
                v-for="d in usageSeries"
                :key="d.day"
                class="usage-bar"
                :class="{ zero: dayTokens(d) <= 0, error: d.errors > 0, active: hoveredDay?.day === d.day }"
                :style="{ height: barHeight(d) }"
                :title="`${d.day}：${fmtNum(dayTokens(d))} Token，${d.turns} 回合${d.errors > 0 ? `，${d.errors} 次错误` : ''}`"
                @mouseenter="hoveredDay = d"
              ></div>
            </div>
            <div class="usage-axis muted">
              <span>{{ usage.from }}</span>
              <span>峰值 {{ fmtNum(usagePeak) }} Token</span>
              <span>{{ usage.to }}</span>
            </div>
          </div>
        </template>
      </div>

      <div class="card">
        <div class="card-title" style="display: flex; align-items: center; justify-content: space-between">
          <span>通道健康</span>
          <n-button size="tiny" quaternary :loading="loading" @click="refresh">刷新</n-button>
        </div>
        <div v-if="!channels.length" class="muted">未配置启用的通道</div>
        <div v-else class="channel-list">
          <div v-for="ch in channels" :key="ch.id" class="channel-row">
            <span class="status-dot" :class="stateDotClass(ch.state)"></span>
            <span class="channel-id mono">{{ ch.id }}</span>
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
