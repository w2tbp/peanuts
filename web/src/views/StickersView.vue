<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { NButton, NInput, NSelect, NSpin, NTag, useMessage } from 'naive-ui'
import { ApiError, apiFetch, apiFetchBlob } from '../api'
import type {
  ConfigView,
  MediaCleanupView,
  MediaEntryView,
  MediaView,
  StickerItemView,
  StickerView,
} from '../types'
import { errorText, isLockedBy, sourceLabel } from '../utils/config'
import { formatBytes, formatTime } from '../utils/format'

const LEVEL_LABELS: Record<string, string> = {
  off: '关闭',
  quiet: '克制',
  normal: '正常',
  active: '活跃',
}

const message = useMessage()

const view = ref<StickerView | null>(null)
const loading = ref(false)
const stickerError = ref('')
const level = ref('normal')
const savingLevel = ref(false)
const categoryFilter = ref('all')
const category = ref('')
const tagsInput = ref('')
const fileInput = ref<HTMLInputElement | null>(null)
const uploadFile = ref<File | null>(null)
const uploading = ref(false)
const editingKey = ref('')
const tagDraft = ref('')
const savingTag = ref('')
const deletingKey = ref('')

const thumbs = reactive<Record<string, string>>({})
const thumbError = reactive<Record<string, boolean>>({})
const pendingThumbs = new Set<string>()
let alive = true

const media = ref<MediaView | null>(null)
const mediaLoading = ref(false)
const mediaError = ref('')
const mediaActing = ref('')

const levelOptions = computed(() =>
  (view.value?.levels ?? ['off', 'quiet', 'normal', 'active']).map((v) => ({
    label: `${v} · ${LEVEL_LABELS[v] ?? v}`,
    value: v,
  })),
)
const levelLocked = computed(() => isLockedBy(view.value?.level_locked))
const filteredStickers = computed(() => {
  const list = view.value?.stickers ?? []
  if (categoryFilter.value === 'all') return list
  return list.filter((s) => s.category === categoryFilter.value)
})

function keyOf(s: StickerItemView): string {
  return `${s.category}/${s.file}`
}

function entryActing(e: MediaEntryView): boolean {
  return mediaActing.value === `entry:${e.id}`
}

function cleanupThumbs(keep: Set<string>) {
  for (const key of Object.keys(thumbs)) {
    if (!keep.has(key)) {
      URL.revokeObjectURL(thumbs[key])
      delete thumbs[key]
    }
  }
  for (const key of Object.keys(thumbError)) {
    if (!keep.has(key)) delete thumbError[key]
  }
}

async function loadThumb(s: StickerItemView) {
  const key = keyOf(s)
  if (thumbs[key] || thumbError[key] || pendingThumbs.has(key)) return
  pendingThumbs.add(key)
  try {
    const params = new URLSearchParams({ category: s.category, file: s.file })
    const blob = await apiFetchBlob(`/api/v1/stickers/file?${params.toString()}`)
    if (!alive) return
    const url = URL.createObjectURL(blob)
    if (!alive) {
      URL.revokeObjectURL(url)
      return
    }
    thumbs[key] = url
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    if (alive) thumbError[key] = true
  } finally {
    pendingThumbs.delete(key)
  }
}

async function loadStickers() {
  loading.value = true
  stickerError.value = ''
  try {
    const res = await apiFetch<StickerView>('/api/v1/stickers')
    view.value = res
    level.value = res.level
    cleanupThumbs(new Set(res.stickers.map(keyOf)))
    if (categoryFilter.value !== 'all' && !res.categories.some((c) => c.name === categoryFilter.value)) {
      categoryFilter.value = 'all'
    }
    for (const s of res.stickers) void loadThumb(s)
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    stickerError.value = errorText(e)
  } finally {
    loading.value = false
  }
}

async function loadMedia() {
  mediaLoading.value = true
  mediaError.value = ''
  try {
    media.value = await apiFetch<MediaView>('/api/v1/media')
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    mediaError.value = errorText(e)
  } finally {
    mediaLoading.value = false
  }
}

function onFileChange(e: Event) {
  const input = e.target as HTMLInputElement
  uploadFile.value = input.files && input.files[0] ? input.files[0] : null
}

async function saveLevel() {
  if (!view.value || savingLevel.value || levelLocked.value) return
  if (level.value === view.value.level) return
  savingLevel.value = true
  stickerError.value = ''
  try {
    await apiFetch<ConfigView>('/api/v1/settings', {
      method: 'PATCH',
      body: JSON.stringify({ set: { 'rules.sticker_level': level.value } }),
    })
    await loadStickers()
    message.success('梗图档位已保存并即时生效')
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    const text = e instanceof ApiError && e.lockedBy
      ? `${e.message}（由 ${sourceLabel(e.lockedBy)} 锁定）`
      : errorText(e)
    stickerError.value = text
    message.error(text)
    level.value = view.value?.level ?? level.value
  } finally {
    savingLevel.value = false
  }
}

async function upload() {
  if (uploading.value) return
  const cat = category.value.trim()
  if (!cat) {
    message.warning('请填写分类')
    return
  }
  if (!uploadFile.value) {
    message.warning('请选择要上传的图片')
    return
  }
  const form = new FormData()
  form.append('category', cat)
  const rawTags = tagsInput.value.trim()
  if (rawTags) form.append('tags', rawTags)
  form.append('file', uploadFile.value)
  uploading.value = true
  stickerError.value = ''
  try {
    const item = await apiFetch<StickerItemView>('/api/v1/stickers/upload', { method: 'POST', body: form })
    message.success(`已上传 ${item.category}/${item.file}`)
    tagsInput.value = ''
    uploadFile.value = null
    if (fileInput.value) fileInput.value.value = ''
    categoryFilter.value = item.category
    await loadStickers()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    stickerError.value = errorText(e)
    message.error(stickerError.value)
  } finally {
    uploading.value = false
  }
}

function startEdit(s: StickerItemView) {
  editingKey.value = keyOf(s)
  tagDraft.value = (s.explicit_tags ?? []).join(', ')
}

function cancelEdit() {
  editingKey.value = ''
  tagDraft.value = ''
}

async function saveTags(s: StickerItemView) {
  const key = keyOf(s)
  if (savingTag.value) return
  savingTag.value = key
  stickerError.value = ''
  try {
    const raw = tagDraft.value.trim()
    await apiFetch<StickerItemView>('/api/v1/stickers/tags', {
      method: 'PUT',
      body: JSON.stringify({ category: s.category, file: s.file, tags: raw ? [raw] : [] }),
    })
    editingKey.value = ''
    tagDraft.value = ''
    message.success('标签已更新')
    await loadStickers()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    stickerError.value = errorText(e)
    message.error(stickerError.value)
  } finally {
    savingTag.value = ''
  }
}

async function removeSticker(s: StickerItemView) {
  if (deletingKey.value) return
  if (!window.confirm(`确定删除梗图 ${s.category}/${s.file}？图片和标签文件都会被删除，且不可恢复。`)) return
  const key = keyOf(s)
  deletingKey.value = key
  stickerError.value = ''
  try {
    const params = new URLSearchParams({ category: s.category, file: s.file })
    await apiFetch<{ ok: boolean }>(`/api/v1/stickers?${params.toString()}`, { method: 'DELETE' })
    if (editingKey.value === key) cancelEdit()
    message.success('梗图已删除')
    await loadStickers()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    stickerError.value = errorText(e)
    message.error(stickerError.value)
  } finally {
    deletingKey.value = ''
  }
}

async function cleanupMedia() {
  if (mediaActing.value) return
  const pending = media.value?.usage.expired_files ?? 0
  if (pending > 0 && !window.confirm(`将清理 ${pending} 个过期媒体缓存并删除对应文件，确定继续？`)) return
  mediaActing.value = 'cleanup'
  mediaError.value = ''
  try {
    const res = await apiFetch<MediaCleanupView>('/api/v1/media/cleanup', { method: 'POST' })
    message.success(`已清理 ${res.removed} 个过期媒体，释放 ${formatBytes(res.freed_bytes)}`)
    await loadMedia()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    mediaError.value = errorText(e)
    message.error(mediaError.value)
  } finally {
    mediaActing.value = ''
  }
}

async function removeMediaEntry(e: MediaEntryView) {
  if (mediaActing.value) return
  if (!window.confirm(`确定删除媒体条目 #${e.id}（${e.channel_id}/${e.file || '未知文件'}）？将同时删除缓存文件。`)) return
  mediaActing.value = `entry:${e.id}`
  mediaError.value = ''
  try {
    await apiFetch<{ ok: boolean; id: number }>(`/api/v1/media/${e.id}`, { method: 'DELETE' })
    message.success('媒体条目已删除')
    await loadMedia()
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) return
    mediaError.value = errorText(err)
    message.error(mediaError.value)
  } finally {
    mediaActing.value = ''
  }
}

onMounted(() => {
  void loadStickers()
  void loadMedia()
})

onBeforeUnmount(() => {
  alive = false
  for (const url of Object.values(thumbs)) URL.revokeObjectURL(url)
  pendingThumbs.clear()
})
</script>

<template>
  <div class="page media-page">
    <div v-if="stickerError" class="warning-item">{{ stickerError }}</div>

    <div v-if="!view && loading" class="card center-box">
      <n-spin size="small" />
    </div>

    <template v-if="view">
      <div class="card">
        <div class="card-title">梗图发送档位</div>
        <div class="level-row">
          <n-select
            v-model:value="level"
            class="level-select"
            size="small"
            :options="levelOptions"
            :disabled="levelLocked || savingLevel"
          />
          <n-button
            type="primary"
            size="small"
            :loading="savingLevel"
            :disabled="levelLocked || level === view.level"
            @click="saveLevel"
          >
            保存档位
          </n-button>
        </div>
        <div class="level-meta">
          <n-tag size="small" :bordered="false">来源：{{ sourceLabel(view.level_source) }}</n-tag>
          <n-tag v-if="levelLocked" size="small" type="warning" :bordered="false">
            已由 {{ sourceLabel(view.level_locked) }} 锁定
          </n-tag>
          <span class="muted">决定机器人主动发送梗图的频率：off 关闭、quiet 克制、normal 正常、active 活跃。</span>
        </div>
      </div>

      <div class="card">
        <div class="card-title">上传梗图</div>
        <div class="upload-grid">
          <div class="upload-field">
            <div class="field-label">分类</div>
            <n-input v-model:value="category" size="small" placeholder="例如：开心 / 无语" />
          </div>
          <div class="upload-field">
            <div class="field-label">标签（可选）</div>
            <n-input
              v-model:value="tagsInput"
              size="small"
              placeholder="逗号或空格分隔，例如：笑死, 开心"
              @keyup.enter="upload"
            />
          </div>
          <div class="upload-field">
            <div class="field-label">图片文件</div>
            <input
              ref="fileInput"
              class="file-input"
              type="file"
              accept="image/png,image/jpeg,image/gif,image/webp,image/bmp"
              @change="onFileChange"
            />
          </div>
          <div class="upload-field upload-submit">
            <n-button type="primary" size="small" :loading="uploading" @click="upload">上传</n-button>
          </div>
        </div>
        <div v-if="view.categories.length" class="cat-suggest">
          <span class="muted">已有分类：</span>
          <button
            v-for="c in view.categories"
            :key="c.name"
            type="button"
            class="filter-chip"
            :class="{ active: category === c.name }"
            @click="category = c.name"
          >
            {{ c.name }} ({{ c.count }})
          </button>
        </div>
        <div class="muted upload-hint">
          支持 png / jpg / jpeg / gif / webp / bmp，单张最大 8 MB；同名文件会自动追加序号，不会覆盖已有梗图。
        </div>
      </div>

      <div class="card">
        <div class="card-head">
          <div class="card-title">梗图库（{{ view.total }}）</div>
          <div class="filter-chips">
            <button
              type="button"
              class="filter-chip"
              :class="{ active: categoryFilter === 'all' }"
              @click="categoryFilter = 'all'"
            >
              全部 ({{ view.total }})
            </button>
            <button
              v-for="c in view.categories"
              :key="c.name"
              type="button"
              class="filter-chip"
              :class="{ active: categoryFilter === c.name }"
              @click="categoryFilter = c.name"
            >
              {{ c.name }} ({{ c.count }})
            </button>
          </div>
        </div>
        <div v-if="!filteredStickers.length" class="muted empty-hint">还没有梗图，先在上方上传一张吧。</div>
        <div v-else class="sticker-grid">
          <div v-for="s in filteredStickers" :key="keyOf(s)" class="sticker-card">
            <div class="sticker-thumb">
              <img v-if="thumbs[keyOf(s)]" :src="thumbs[keyOf(s)]" :alt="s.name" loading="lazy" />
              <span v-else-if="thumbError[keyOf(s)]" class="muted">无法预览</span>
              <n-spin v-else size="small" />
            </div>
            <div class="sticker-info">
              <div class="sticker-title">
                <span class="sticker-name">{{ s.name }}</span>
                <n-tag size="tiny" :bordered="false">{{ s.category }}</n-tag>
              </div>
              <div class="sticker-sub">{{ s.file }} · {{ formatBytes(s.size) }}</div>
              <div class="tag-list">
                <span v-for="t in s.tags" :key="t" class="tag-chip">{{ t }}</span>
                <span v-if="!s.tags.length" class="muted">无标签</span>
              </div>
              <template v-if="editingKey === keyOf(s)">
                <n-input
                  v-model:value="tagDraft"
                  size="small"
                  placeholder="标签，逗号或空格分隔；留空保存即清除"
                  @keyup.enter="saveTags(s)"
                />
                <div class="sticker-actions">
                  <n-button size="tiny" type="primary" :loading="savingTag === keyOf(s)" @click="saveTags(s)">
                    保存标签
                  </n-button>
                  <n-button size="tiny" secondary @click="cancelEdit">取消</n-button>
                </div>
              </template>
              <template v-else>
                <div class="sticker-actions">
                  <n-button size="tiny" secondary @click="startEdit(s)">编辑标签</n-button>
                  <n-button
                    size="tiny"
                    secondary
                    type="error"
                    :loading="deletingKey === keyOf(s)"
                    @click="removeSticker(s)"
                  >
                    删除
                  </n-button>
                </div>
              </template>
            </div>
          </div>
        </div>
      </div>
    </template>

    <div class="card media-card">
      <div class="card-head">
        <div class="card-title">媒体缓存与用量</div>
        <div class="media-actions">
          <n-button size="small" secondary :loading="mediaLoading" @click="loadMedia">刷新</n-button>
          <n-button
            size="small"
            secondary
            type="warning"
            :loading="mediaActing === 'cleanup'"
            :disabled="!media || Boolean(mediaActing)"
            @click="cleanupMedia"
          >
            清理过期
          </n-button>
        </div>
      </div>

      <div v-if="mediaError" class="warning-item">{{ mediaError }}</div>
      <div v-if="!media && mediaLoading" class="center-box">
        <n-spin size="small" />
      </div>

      <template v-if="media">
        <div v-if="!media.enabled" class="warning-item media-warning">
          媒体下载当前已关闭，可在设置页开启 media.enabled 后生效。
        </div>
        <div class="muted media-policy">
          单文件上限 {{ media.max_mb }} MB · 保留 {{ media.ttl_hours }} 小时 · 每日上限 {{ media.daily_limit }} 条
        </div>

        <div class="stat-grid">
          <div class="card media-stat">
            <div class="card-title">缓存文件</div>
            <div class="stat-value">{{ media.usage.total_files }}</div>
            <div class="stat-sub">过期 {{ media.usage.expired_files }} 个</div>
          </div>
          <div class="card media-stat">
            <div class="card-title">占用空间</div>
            <div class="stat-value">{{ formatBytes(media.usage.total_bytes) }}</div>
            <div class="stat-sub">其中过期占用 {{ formatBytes(media.usage.expired_bytes) }}</div>
          </div>
          <div class="card media-stat">
            <div class="card-title">待清理文件</div>
            <div class="stat-value">{{ media.usage.expired_files }}</div>
            <div class="stat-sub">释放 {{ formatBytes(media.usage.expired_bytes) }}</div>
          </div>
          <div class="card media-stat">
            <div class="card-title">活跃连接</div>
            <div class="stat-value">{{ media.channels.length }}</div>
            <div class="stat-sub">有媒体缓存的通道数</div>
          </div>
        </div>

        <div v-if="media.channels.length" class="media-section">
          <div class="media-section-title">按连接统计</div>
          <div class="channel-list">
            <div v-for="ch in media.channels" :key="ch.channel_id" class="channel-row">
              <span class="channel-id">{{ ch.channel_id }}</span>
              <span class="channel-meta">{{ ch.files }} 个文件 · {{ formatBytes(ch.bytes) }}</span>
            </div>
          </div>
        </div>

        <div class="media-section">
          <div class="media-section-title">缓存条目（最多显示最近 500 条）</div>
          <div v-if="!media.entries.length" class="muted">暂无媒体缓存。</div>
          <div v-else class="media-list">
            <div v-for="e in media.entries" :key="e.id" class="media-row">
              <div class="media-info">
                <div class="media-main">
                  <span class="channel-id">{{ e.channel_id }}</span>
                  <span class="media-file">{{ e.file || '—' }}</span>
                  <n-tag v-if="e.expired" size="tiny" type="warning" :bordered="false">已过期</n-tag>
                </div>
                <div class="media-meta muted">
                  #{{ e.id }} · {{ formatBytes(e.size) }}<template v-if="e.mime"> · {{ e.mime }}</template> · 创建
                  {{ formatTime(e.created_at) }}<template v-if="e.expires_at"> · 过期 {{ formatTime(e.expires_at) }}</template>
                </div>
              </div>
              <n-button
                size="tiny"
                secondary
                type="error"
                :loading="entryActing(e)"
                @click="removeMediaEntry(e)"
              >
                删除
              </n-button>
            </div>
          </div>
        </div>
      </template>
    </div>
  </div>
</template>
