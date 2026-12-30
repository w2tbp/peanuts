<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { NButton, NInput, NSelect, NSpin, NTag, useMessage } from 'naive-ui'
import { ApiError, apiFetch } from '../api'
import type { MemoryChunkView, MemoryConsolidateResponse, MemoryPeerStat, MemoryStatsResponse } from '../types'
import { errorText, scopeLabel } from '../utils/config'
import { formatTime } from '../utils/format'

const scopeOptions = [
  { label: '全部范围', value: 'all' },
  { label: '私聊', value: 'c2c' },
  { label: '群聊', value: 'group' },
]

const message = useMessage()
const stats = ref<MemoryStatsResponse | null>(null)
const statsLoading = ref(false)
const statsError = ref('')
const q = ref('')
const peer = ref('')
const channel = ref('')
const scope = ref('all')
const hits = ref<MemoryChunkView[]>([])
const searched = ref(false)
const searching = ref(false)
const searchError = ref('')
const acting = ref('')
const consolidating = ref(false)

function peerKey(p: MemoryPeerStat): string {
  return `${p.channel_id}|${p.scope}|${p.peer_id}`
}

async function loadStats() {
  statsLoading.value = true
  statsError.value = ''
  try {
    stats.value = await apiFetch<MemoryStatsResponse>('/api/v1/memory/stats')
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    statsError.value = errorText(e)
  } finally {
    statsLoading.value = false
  }
}

onMounted(() => {
  void loadStats()
})

async function search() {
  const text = q.value.trim()
  if (!text || searching.value) return
  searching.value = true
  searchError.value = ''
  try {
    const params = new URLSearchParams({ q: text, limit: '50' })
    if (peer.value.trim()) params.set('peer', peer.value.trim())
    if (channel.value.trim()) params.set('channel', channel.value.trim())
    if (scope.value !== 'all') params.set('scope', scope.value)
    const res = await apiFetch<{ hits: MemoryChunkView[] }>(`/api/v1/memory/search?${params.toString()}`)
    hits.value = res.hits ?? []
    searched.value = true
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    searchError.value = errorText(e)
  } finally {
    searching.value = false
  }
}

function resetSearch() {
  q.value = ''
  peer.value = ''
  channel.value = ''
  scope.value = 'all'
  hits.value = []
  searched.value = false
  searchError.value = ''
}

async function consolidate() {
  if (consolidating.value || !stats.value?.enabled) return
  consolidating.value = true
  statsError.value = ''
  try {
    const res = await apiFetch<MemoryConsolidateResponse>('/api/v1/memory/consolidate', {
      method: 'POST',
      body: JSON.stringify({ day: '' }),
    })
    message.success(`已巩固 ${res.day}：${res.peers} 个对端，${res.diaries} 篇日记，${res.edges} 条关系`)
    await loadStats()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    statsError.value = errorText(e)
    message.error(statsError.value)
  } finally {
    consolidating.value = false
  }
}

async function actPeer(p: MemoryPeerStat, mode: 'break' | 'archive' | 'delete') {
  if (acting.value) return
  const confirmMsg =
    mode === 'break'
      ? `将断链 ${p.peer_id} 的记忆：断链后不再被提起，数据仍保留、可恢复。确定继续？`
      : mode === 'archive'
        ? `将归档 ${p.peer_id} 的记忆：归档后不再参与召回，但数据仍保留。确定继续？`
        : `将彻底删除 ${p.peer_id} 的 ${p.chunks} 条切片及相关笔记、日记与关系，此操作不可恢复。确定继续？`
  if (!window.confirm(confirmMsg)) return
  acting.value = `${peerKey(p)}:${mode}`
  statsError.value = ''
  try {
    const params = new URLSearchParams({ mode })
    if (p.channel_id) params.set('channel', p.channel_id)
    if (p.scope) params.set('scope', p.scope)
    const res = await apiFetch<{ ok: boolean; affected: number }>(
      `/api/v1/memory/peer/${encodeURIComponent(p.peer_id)}?${params.toString()}`,
      { method: 'DELETE' },
    )
    const verb = mode === 'break' ? '已断链' : mode === 'archive' ? '已归档' : '已删除'
    message.success(`${verb} ${res.affected} 条记忆`)
    await loadStats()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    statsError.value = errorText(e)
    message.error(statsError.value)
  } finally {
    acting.value = ''
  }
}
</script>

<template>
  <div class="page memory-page">
    <div v-if="statsError" class="warning-item">{{ statsError }}</div>

    <div v-if="!stats && statsLoading" class="card center-box">
      <n-spin size="small" />
    </div>

    <template v-if="stats">
      <div v-if="!stats.enabled" class="warning-item">
        记忆功能当前已关闭，可在 <router-link to="/settings" class="inline-link">设置</router-link> 页开启。
      </div>

      <div class="stat-grid">
        <div class="card">
          <div class="card-title">记忆状态</div>
          <div class="stat-value">{{ stats.enabled ? '已开启' : '已关闭' }}</div>
          <div class="stat-sub">
            嵌入器：{{ stats.embedder.type === 'none' || !stats.embedder.type ? '未配置（纯关键词）' : `${stats.embedder.model || '—'} · ${stats.embedder.dims || 0} 维` }}
          </div>
        </div>
        <div class="card">
          <div class="card-title">切片总数</div>
          <div class="stat-value">{{ stats.total }}</div>
          <div class="stat-sub">
            活跃 {{ stats.active }} · 归档 {{ stats.archived }}
            <template v-if="stats.facts"> · 笔记 {{ stats.facts }}（活跃 {{ stats.facts_active }}）</template>
            <template v-if="stats.diaries"> · 日记 {{ stats.diaries }}（活跃 {{ stats.diaries_active }}）</template>
            <template v-if="stats.edges"> · 关系 {{ stats.edges }}（活跃 {{ stats.edges_active }}）</template>
          </div>
        </div>
        <div class="card">
          <div class="card-title">向量化</div>
          <div class="stat-value">{{ stats.embedded }}</div>
          <div class="stat-sub">
            待向量化 {{ stats.pending_vectors }}<template v-if="stats.unattributed"> · 未归属 {{ stats.unattributed }}</template>
          </div>
        </div>
        <div class="card">
          <div class="card-title">最近记忆</div>
          <div class="stat-value stat-value-sm">{{ stats.latest_at ? formatTime(stats.latest_at) : '—' }}</div>
          <div class="stat-sub">
            召回 top_k {{ stats.retrieval.top_k ?? '—' }} · rrf_k {{ stats.retrieval.rrf_k ?? '—' }}
          </div>
        </div>
      </div>

      <div class="card">
        <div class="card-title flex-head">
          <span>记忆分布（按对端）</span>
          <span class="toolbar-spacer" />
          <n-button
            size="tiny"
            type="primary"
            ghost
            :loading="consolidating"
            :disabled="!stats.enabled || !!acting"
            @click="consolidate"
          >
            巩固昨日记忆
          </n-button>
          <n-button size="tiny" quaternary :loading="statsLoading" @click="loadStats">刷新统计</n-button>
        </div>
        <div v-if="!stats.peers?.length" class="muted">暂无记忆数据。</div>
        <div v-else class="peer-list">
          <div v-for="p in stats.peers" :key="peerKey(p)" class="peer-row">
            <div class="peer-main">
              <span class="peer-id mono">{{ p.peer_id }}</span>
              <n-tag size="tiny" :bordered="false">{{ scopeLabel(p.scope) }}</n-tag>
              <n-tag size="tiny" :bordered="false">{{ p.channel_id }}</n-tag>
            </div>
            <div class="peer-meta muted">
              {{ p.chunks }} 条（活跃 {{ p.active }} · 已向量 {{ p.embedded }}）
              <template v-if="p.last_at"> · 最近 {{ formatTime(p.last_at) }}</template>
            </div>
            <div class="peer-actions">
              <n-button
                size="tiny"
                :loading="acting === peerKey(p) + ':break'"
                :disabled="!!acting"
                @click="actPeer(p, 'break')"
              >
                断链
              </n-button>
              <n-button
                size="tiny"
                :loading="acting === peerKey(p) + ':archive'"
                :disabled="!!acting"
                @click="actPeer(p, 'archive')"
              >
                归档
              </n-button>
              <n-button
                size="tiny"
                type="error"
                ghost
                :loading="acting === peerKey(p) + ':delete'"
                :disabled="!!acting"
                @click="actPeer(p, 'delete')"
              >
                删除
              </n-button>
            </div>
          </div>
        </div>
      </div>

      <div class="card">
        <div class="card-title">记忆检索</div>
        <div class="search-form">
          <n-input
            v-model:value="q"
            placeholder="输入关键词，空格分隔多个词（AND 匹配），例如：草莓 蛋糕"
            @keyup.enter="search"
          />
          <div class="search-filters">
            <n-input v-model:value="peer" size="small" placeholder="对端 ID（peer）" />
            <n-input v-model:value="channel" size="small" placeholder="通道 ID（如 qq-main）" />
            <n-select v-model:value="scope" size="small" :options="scopeOptions" />
          </div>
          <div class="search-actions">
            <n-button size="small" quaternary :disabled="searching" @click="resetSearch">清空</n-button>
            <n-button size="small" type="primary" :loading="searching" :disabled="!q.trim()" @click="search">
              搜索
            </n-button>
          </div>
        </div>
        <div v-if="searchError" class="warning-item" style="margin-top: 10px">{{ searchError }}</div>

        <div v-if="searched" class="hits">
          <div v-if="!hits.length" class="muted" style="padding: 8px 0">没有找到匹配的记忆片段。</div>
          <div v-for="h in hits" :key="h.id" class="memory-hit">
            <div class="memory-hit-text">{{ h.text }}</div>
            <div class="memory-hit-meta muted">
              #{{ h.id }} · {{ h.channel_id }} / {{ scopeLabel(h.scope) }} / {{ h.peer_id }} · 区间
              {{ h.seq_start }}-{{ h.seq_end }}<template v-if="h.kind"> · {{ h.kind }}</template> ·
              {{ formatTime(h.created_at) }}
            </div>
            <div class="memory-hit-tags">
              <n-tag size="tiny" :type="h.status === 'active' ? 'success' : 'default'" :bordered="false">
                {{ h.status === 'active' ? '活跃' : h.status }}
              </n-tag>
              <n-tag size="tiny" :type="h.has_vector ? 'info' : 'default'" :bordered="false">
                {{ h.has_vector ? `向量 ${h.dims ?? ''}` : '仅关键词' }}
              </n-tag>
              <n-tag v-if="h.embed_model" size="tiny" :bordered="false">{{ h.embed_model }}</n-tag>
            </div>
          </div>
        </div>
      </div>
    </template>
  </div>
</template>
