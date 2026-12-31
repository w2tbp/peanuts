<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { NButton, NInput, NInputNumber, NSpin, NTag, useMessage } from 'naive-ui'
import { ApiError, apiFetch } from '../api'
import type { KBDocView, KBDocsResponse, KBHitView, KBImportResponse, KBSearchResponse } from '../types'
import { errorText } from '../utils/config'
import { formatTime } from '../utils/format'

const message = useMessage()

const data = ref<KBDocsResponse | null>(null)
const loading = ref(false)
const loadError = ref('')
const filterKbId = ref('')
let pollTimer: number | undefined

// Import form
const importKbId = ref('default')
const importTitle = ref('')
const importPath = ref('')
const selectedFile = ref<File | null>(null)
const fileInputEl = ref<HTMLInputElement | null>(null)
const importing = ref(false)
const actingId = ref<string>('')

// Search form
const searchQuery = ref('')
const searchKbId = ref('default')
const searchMaxChapter = ref<number | null>(null)
const searchTopK = ref<number | null>(6)
const searching = ref(false)
const searched = ref(false)
const searchError = ref('')
const searchMeta = ref<{ degraded: boolean; reranked: boolean; rerankSkipped: boolean } | null>(null)
const hits = ref<KBHitView[]>([])

const docs = computed<KBDocView[]>(() => data.value?.docs ?? [])
const totalChunks = computed(() => docs.value.reduce((acc, d) => acc + (d.total_chunks || 0), 0))
const readyCount = computed(() => docs.value.filter((d) => d.status === 'ready').length)
const hasIndexing = computed(() => docs.value.some((d) => d.status === 'indexing'))

function stopPolling() {
  if (pollTimer !== undefined) {
    window.clearInterval(pollTimer)
    pollTimer = undefined
  }
}

function syncPolling() {
  if (hasIndexing.value && pollTimer === undefined) {
    pollTimer = window.setInterval(() => {
      void loadDocs(true)
    }, 2500)
  } else if (!hasIndexing.value) {
    stopPolling()
  }
}

async function loadDocs(silent = false) {
  if (!silent) loading.value = true
  try {
    const qs = filterKbId.value.trim() ? `?kb_id=${encodeURIComponent(filterKbId.value.trim())}` : ''
    data.value = await apiFetch<KBDocsResponse>(`/api/v1/kb/docs${qs}`)
    loadError.value = ''
    syncPolling()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    loadError.value = errorText(e)
  } finally {
    if (!silent) loading.value = false
  }
}

onMounted(() => {
  void loadDocs()
})

onBeforeUnmount(() => {
  stopPolling()
})

function onFileChange(e: Event) {
  const input = e.target as HTMLInputElement
  const f = input.files?.[0] ?? null
  selectedFile.value = f
  if (f && !importTitle.value.trim()) {
    importTitle.value = f.name.replace(/\.(txt|md)$/i, '')
  }
}

async function importDoc() {
  if (importing.value) return
  if (!selectedFile.value && !importPath.value.trim()) {
    message.warning('请选择 .txt/.md 文件，或填写服务端路径')
    return
  }
  importing.value = true
  try {
    let res: KBImportResponse
    if (selectedFile.value) {
      const fd = new FormData()
      fd.append('file', selectedFile.value)
      if (importKbId.value.trim()) fd.append('kb_id', importKbId.value.trim())
      if (importTitle.value.trim()) fd.append('title', importTitle.value.trim())
      res = await apiFetch<KBImportResponse>('/api/v1/kb/import', {
        method: 'POST',
        body: fd,
      })
    } else {
      res = await apiFetch<KBImportResponse>('/api/v1/kb/import', {
        method: 'POST',
        body: JSON.stringify({
          kb_id: importKbId.value.trim() || 'default',
          title: importTitle.value.trim(),
          source_path: importPath.value.trim(),
        }),
      })
    }
    if (res.skipped) {
      message.info(`《${res.doc.title}》内容未变化且已就绪，跳过重复导入`)
    } else {
      message.success(`已提交《${res.doc.title}》，后台正在建索引`)
    }
    selectedFile.value = null
    importTitle.value = ''
    importPath.value = ''
    if (fileInputEl.value) fileInputEl.value.value = ''
    await loadDocs()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    message.error(errorText(e))
  } finally {
    importing.value = false
  }
}

async function reindexDoc(doc: KBDocView) {
  if (actingId.value) return
  actingId.value = `reindex:${doc.id}`
  try {
    await apiFetch(`/api/v1/kb/docs/${doc.id}/reindex`, { method: 'POST' })
    message.success(`已开始重建《${doc.title}》索引`)
    await loadDocs()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    message.error(errorText(e))
  } finally {
    actingId.value = ''
  }
}

async function deleteDoc(doc: KBDocView) {
  if (actingId.value) return
  if (!window.confirm(`确定删除知识库文档《${doc.title}》及其全部 ${doc.total_chunks} 个切片？此操作不可恢复。`)) {
    return
  }
  actingId.value = `delete:${doc.id}`
  try {
    await apiFetch(`/api/v1/kb/docs/${doc.id}`, { method: 'DELETE' })
    message.success(`已删除《${doc.title}》`)
    await loadDocs()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    message.error(errorText(e))
  } finally {
    actingId.value = ''
  }
}

async function runSearch() {
  const q = searchQuery.value.trim()
  if (!q || searching.value) return
  searching.value = true
  searchError.value = ''
  try {
    const res = await apiFetch<KBSearchResponse>('/api/v1/kb/search', {
      method: 'POST',
      body: JSON.stringify({
        kb_id: searchKbId.value.trim() || 'default',
        query: q,
        max_chapter: searchMaxChapter.value ?? 0,
        top_k: searchTopK.value ?? 6,
      }),
    })
    hits.value = res.hits ?? []
    searchMeta.value = {
      degraded: res.degraded,
      reranked: res.reranked,
      rerankSkipped: res.rerank_skipped,
    }
    searched.value = true
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    searchError.value = errorText(e)
  } finally {
    searching.value = false
  }
}

function statusTagType(status: string): 'success' | 'warning' | 'error' | 'default' {
  switch (status) {
    case 'ready':
      return 'success'
    case 'indexing':
      return 'warning'
    case 'failed':
      return 'error'
    default:
      return 'default'
  }
}

function statusText(doc: KBDocView): string {
  switch (doc.status) {
    case 'ready':
      return '已就绪'
    case 'indexing':
      if (doc.total_chunks > 0) {
        return `索引中 ${doc.indexed_chunks}/${doc.total_chunks}`
      }
      return '切分中'
    case 'failed':
      return '失败'
    default:
      return doc.status
  }
}

function fmtScore(v?: number): string {
  if (v === undefined || v === null) return '—'
  return v.toFixed(4)
}
</script>

<template>
  <div class="page kb-page">
    <div v-if="loadError" class="warning-item">{{ loadError }}</div>

    <div v-if="!data && loading" class="card center-box">
      <n-spin size="small" />
    </div>

    <template v-if="data">
      <div v-if="!data.enabled" class="warning-item">
        知识库工具（kb_search）当前未开启（可在配置文件设置 <span class="mono">kb.enabled: true</span>），仍可在此导入与调试检索。
      </div>

      <div class="stat-grid">
        <div class="card stat-card">
          <div class="card-title">知识库状态</div>
          <div class="stat-value">{{ data.enabled ? '已开启' : '未开启' }}</div>
          <div class="stat-sub">按需调用 kb_search，不自动注入 system prompt</div>
        </div>
        <div class="card stat-card">
          <div class="card-title">嵌入模型</div>
          <div class="stat-value stat-value-sm mono">
            {{ data.embedder.type && data.embedder.type !== 'none' ? data.embedder.model || '—' : '纯关键词' }}
          </div>
          <div class="stat-sub">
            {{ data.embedder.type && data.embedder.type !== 'none' ? `${data.embedder.type} · ${data.embedder.dims} 维` : 'FTS5 / LIKE 降级模式' }}
          </div>
        </div>
        <div class="card stat-card">
          <div class="card-title">精排模型</div>
          <div class="stat-value stat-value-sm mono">
            {{ data.reranker.type && data.reranker.type !== 'none' ? data.reranker.model || '—' : '未启用' }}
          </div>
          <div class="stat-sub">
            {{ data.reranker.type && data.reranker.type !== 'none' ? `${data.reranker.type} · top_n ${data.reranker.top_n}` : '使用 RRF 融合排序' }}
          </div>
        </div>
        <div class="card stat-card">
          <div class="card-title">文档与切片</div>
          <div class="stat-value">{{ docs.length }} 篇</div>
          <div class="stat-sub">就绪 {{ readyCount }} 篇 · 共 {{ totalChunks.toLocaleString('zh-CN') }} 个切片</div>
        </div>
      </div>

      <div class="card">
        <div class="card-title">导入小说 / 文档</div>
        <div class="kb-upload-grid">
          <div>
            <div class="muted" style="margin-bottom: 4px">上传 UTF-8 文件（.txt / .md）</div>
            <input ref="fileInputEl" class="kb-file-input" type="file" accept=".txt,.md,text/plain,text/markdown" @change="onFileChange" />
          </div>
          <div>
            <div class="muted" style="margin-bottom: 4px">知识库 ID（默认 default）</div>
            <n-input v-model:value="importKbId" size="small" placeholder="default" />
          </div>
          <div>
            <div class="muted" style="margin-bottom: 4px">文档标题（留空取文件名）</div>
            <n-input v-model:value="importTitle" size="small" placeholder="例如：三体" />
          </div>
          <div>
            <div class="muted" style="margin-bottom: 4px">或指定服务端路径（可选）</div>
            <n-input v-model:value="importPath" size="small" placeholder="例如：/data/novels/book.txt" />
          </div>
        </div>
        <div class="kb-upload-actions">
          <span class="muted">自动按章节切分（500 字 / 100 字重叠），SHA-256 防重复导入。</span>
          <n-button type="primary" size="small" :loading="importing" @click="importDoc">导入并建索引</n-button>
        </div>
      </div>

      <div class="card">
        <div class="card-title flex-head">
          <span>文档列表</span>
          <span class="toolbar-spacer" />
          <n-input
            v-model:value="filterKbId"
            size="tiny"
            placeholder="按 kb_id 过滤"
            style="width: 140px"
            @keyup.enter="loadDocs()"
          />
          <n-button size="tiny" quaternary :loading="loading" @click="loadDocs()">刷新</n-button>
        </div>
        <div v-if="!docs.length" class="muted">暂无知识库文档，请先上传 .txt 或 .md 文件。</div>
        <div v-else class="kb-doc-list">
          <div v-for="doc in docs" :key="doc.id" class="kb-doc-row">
            <div class="kb-doc-main">
              <div class="kb-doc-title">
                <span>{{ doc.title }}</span>
                <n-tag size="tiny" :bordered="false">{{ doc.kb_id }}</n-tag>
                <n-tag size="tiny" :type="statusTagType(doc.status)" :bordered="false">
                  {{ statusText(doc) }}
                </n-tag>
              </div>
              <div class="muted">
                #{{ doc.id }} · {{ doc.total_chapters }} 章 · {{ doc.indexed_chunks }}/{{ doc.total_chunks }} 切片 ·
                更新于 {{ formatTime(doc.updated_at) }}
              </div>
              <div v-if="doc.error" class="channel-error">{{ doc.error }}</div>
            </div>
            <div class="kb-doc-actions">
              <n-button
                size="tiny"
                :loading="actingId === `reindex:${doc.id}`"
                :disabled="!!actingId || doc.status === 'indexing' || !doc.source_path"
                @click="reindexDoc(doc)"
              >
                重建索引
              </n-button>
              <n-button
                size="tiny"
                type="error"
                ghost
                :loading="actingId === `delete:${doc.id}`"
                :disabled="!!actingId"
                @click="deleteDoc(doc)"
              >
                删除
              </n-button>
            </div>
          </div>
        </div>
      </div>

      <div class="card">
        <div class="card-title">调试检索</div>
        <div class="search-form">
          <n-input
            v-model:value="searchQuery"
            placeholder="输入自然语言问题或专有名词，例如：主角为什么离开学院"
            @keyup.enter="runSearch"
          />
          <div class="search-filters">
            <n-input v-model:value="searchKbId" size="small" placeholder="知识库 ID（默认 default）" />
            <n-input-number
              v-model:value="searchMaxChapter"
              size="small"
              :min="0"
              placeholder="最大章节号（防剧透）"
              clearable
            />
            <n-input-number
              v-model:value="searchTopK"
              size="small"
              :min="1"
              :max="30"
              placeholder="TopK（默认 6）"
            />
          </div>
          <div class="search-actions">
            <n-button size="small" type="primary" :loading="searching" :disabled="!searchQuery.trim()" @click="runSearch">
              测试检索
            </n-button>
          </div>
        </div>
        <div v-if="searchError" class="warning-item" style="margin-top: 10px">{{ searchError }}</div>

        <div v-if="searched" class="hits">
          <div v-if="searchMeta" class="flex-head" style="margin: 10px 0 6px">
            <span class="muted">共命中 {{ hits.length }} 条</span>
            <n-tag v-if="searchMeta.reranked" size="tiny" type="success" :bordered="false">已精排</n-tag>
            <n-tag v-if="searchMeta.rerankSkipped" size="tiny" type="warning" :bordered="false">精排失败已回退 RRF</n-tag>
            <n-tag v-if="searchMeta.degraded" size="tiny" type="warning" :bordered="false">仅关键词（向量不可用）</n-tag>
          </div>
          <div v-if="!hits.length" class="muted" style="padding: 8px 0">未检索到相关片段。</div>
          <div v-for="h in hits" :key="h.chunk_id" class="memory-hit">
            <div class="kb-hit-head">
              <span class="kb-hit-source">{{ h.source }}</span>
              <div class="kb-hit-scores">
                <n-tag size="tiny" type="info" :bordered="false">分数 {{ fmtScore(h.score) }}</n-tag>
                <n-tag size="tiny" :bordered="false">RRF {{ fmtScore(h.rrf_score) }}</n-tag>
                <n-tag v-if="h.vector_score" size="tiny" :bordered="false">向量 {{ fmtScore(h.vector_score) }}</n-tag>
                <n-tag v-if="h.reranked" size="tiny" type="success" :bordered="false">精排 {{ fmtScore(h.rerank_score) }}</n-tag>
              </div>
            </div>
            <div class="memory-hit-text">{{ h.text }}</div>
          </div>
        </div>
      </div>
    </template>
  </div>
</template>
