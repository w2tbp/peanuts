<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { NButton, NInput, NSelect, NSpin, NTag, useMessage } from 'naive-ui'
import { ApiError, apiFetch } from '../api'
import { useBotsStore } from '../stores/bots'
import type { PersonaFile, PersonaFileInfo, PersonaView } from '../types'
import { errorText } from '../utils/config'
import { formatBytes, formatTime } from '../utils/format'

const message = useMessage()
const bots = useBotsStore()
const view = ref<PersonaView | null>(null)
const selected = ref('direct.md')
const editor = ref('')
const saved = ref('')
const fileInfo = ref<PersonaFile | null>(null)
const loading = ref(false)
const fileLoading = ref(false)
const saving = ref(false)
const deleting = ref(false)
const error = ref('')
const previewScope = ref<'direct' | 'group'>('direct')
const newLesson = ref('')
// The persona editor targets one file set at a time. Keeping it local to this
// view avoids cross-writing when the shared bot selection changes elsewhere.
const targetChannelId = ref('')

const dirty = computed(() => editor.value !== saved.value)
const fileKind = computed(() => (selected.value.startsWith('lessons/') ? 'lessons' : selected.value.startsWith('worldbook/') ? 'worldbook' : ''))
const deletable = computed(() => fileKind.value !== '')
const fileList = computed<PersonaFileInfo[]>(() => {
  const list = view.value?.files ?? []
  if (selected.value && !list.some((f) => f.path === selected.value)) {
    const kind = selected.value.startsWith('worldbook/') ? 'worldbook' : 'lessons'
    return [...list, { path: selected.value, kind, exists: false, size: 0 }]
  }
  return list
})
const previewText = computed(() => (view.value ? view.value.preview[previewScope.value] : ''))
const targetOptions = computed(() => [
  { label: '全局默认人格（默认回退）', value: '' },
  ...bots.options,
])

function kindLabel(kind: string): string {
  switch (kind) {
    case 'direct':
      return '私聊人格'
    case 'group':
      return '群聊人格'
    case 'sticker_levels':
      return '档位文案'
    case 'lessons':
      return '经验'
    case 'worldbook':
      return '世界书'
    default:
      return kind
  }
}

function stickerLabel(level: string): string {
  switch (level) {
    case 'off':
      return '关闭'
    case 'quiet':
      return '低'
    case 'normal':
      return '普通'
    case 'active':
      return '活跃'
    default:
      return level
  }
}

// Persona files live per bot; channel_id "" keeps the global persona files.
function channelQuery(prefix: '?' | '&'): string {
  const id = targetChannelId.value
  return id ? `${prefix}channel_id=${encodeURIComponent(id)}` : ''
}

async function loadView() {
  view.value = await apiFetch<PersonaView>(`/api/v1/persona${channelQuery('?')}`)
}

async function loadFile() {
  fileLoading.value = true
  error.value = ''
  try {
    const file = await apiFetch<PersonaFile>(
      `/api/v1/persona/file?path=${encodeURIComponent(selected.value)}${channelQuery('&')}`,
    )
    fileInfo.value = file
    editor.value = file.content ?? ''
    saved.value = file.content ?? ''
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
  } finally {
    fileLoading.value = false
  }
}

async function selectFile(path: string) {
  if (path === selected.value && !fileLoading.value) return
  if (dirty.value && !window.confirm('当前文件有未保存修改，切换会丢弃这些修改，确定继续？')) return
  selected.value = path
  await loadFile()
}

async function reload(loadBots = true) {
  loading.value = true
  error.value = ''
  try {
    if (loadBots) {
      await bots.load()
      targetChannelId.value = bots.selected?.id ?? ''
    }
    await loadView()
    await loadFile()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
  } finally {
    loading.value = false
  }
}

async function onSelectTarget(nextId: string) {
  if (nextId === targetChannelId.value) return
  if (dirty.value && !window.confirm('当前文件有未保存修改，切换目标会丢弃这些修改，确定继续？')) return
  targetChannelId.value = nextId
  if (nextId) bots.select(nextId)
  editor.value = ''
  saved.value = ''
  selected.value = 'direct.md'
  await reload(false)
}

onMounted(async () => {
  await reload()
})

async function refreshPreview() {
  error.value = ''
  try {
    await loadView()
    message.success('预览已刷新')
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
  }
}

async function saveFile() {
  if (saving.value || fileLoading.value) return
  saving.value = true
  error.value = ''
  try {
    const res = await apiFetch<PersonaFile>(`/api/v1/persona${channelQuery('?')}`, {
      method: 'PUT',
      body: JSON.stringify({ path: selected.value, content: editor.value }),
    })
    fileInfo.value = res
    saved.value = editor.value
    await loadView()
    message.success('已保存，预览已刷新')
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    saving.value = false
  }
}

async function createPersonaFile(kind: 'lessons' | 'worldbook') {
  const label = kind === 'worldbook' ? '世界书' : '经验'
  const name = newLesson.value.trim()
  if (!name) {
    message.warning(`请输入${label}文件名`)
    return
  }
  if (name.length > 120 || !name.toLowerCase().endsWith('.md') || name.length <= 3) {
    message.warning('文件名需以 .md 结尾且不超过 120 个字符')
    return
  }
  if (name.startsWith('.') || /[\\/:]/.test(name)) {
    message.warning('文件名不能以点开头，也不能包含路径分隔符或冒号')
    return
  }
  if (dirty.value && !window.confirm('当前文件有未保存修改，切换会丢弃这些修改，确定继续？')) return
  const path = `${kind}/${name}`
  newLesson.value = ''
  if (view.value?.files.some((f) => f.path === path && f.exists)) {
    selected.value = path
    await loadFile()
    return
  }
  selected.value = path
  fileInfo.value = { path, content: '', exists: false, size: 0 }
  editor.value = ''
  saved.value = ''
}

async function deleteFile() {
  if (deleting.value) return
  if (!deletable.value || !fileInfo.value?.exists) return
  const label = fileKind.value === 'worldbook' ? '世界书' : '经验'
  if (!window.confirm(`删除${label}文件 ${selected.value}？此操作不可恢复。`)) return
  deleting.value = true
  error.value = ''
  try {
    await apiFetch(`/api/v1/persona/file?path=${encodeURIComponent(selected.value)}${channelQuery('&')}`, { method: 'DELETE' })
    selected.value = 'direct.md'
    editor.value = ''
    saved.value = ''
    fileInfo.value = null
    await loadView()
    await loadFile()
    message.success(`已删除${label}文件`)
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    deleting.value = false
  }
}

function discard() {
  if (!dirty.value) return
  if (!window.confirm('放弃未保存的修改？')) return
  editor.value = saved.value
}
</script>

<template>
  <div class="page persona-page">
    <div v-if="error" class="warning-item">{{ error }}</div>

    <div v-if="!view && loading" class="card center-box">
      <n-spin size="small" />
    </div>

    <template v-if="view">
      <div class="card persona-head">
        <div class="flex-head" style="margin-bottom: 10px">
          <span>当前机器人</span>
          <span class="toolbar-spacer" />
          <n-select
            :value="targetChannelId"
            :options="targetOptions"
            size="small"
            style="width: 220px"
            placeholder="选择人格目标"
            @update:value="onSelectTarget"
          />
        </div>
        <div class="persona-head-tags">
          <n-tag size="small" :type="view.enabled ? 'success' : 'warning'" :bordered="false">
            {{ view.enabled ? '人格已启用' : '人格已停用' }}
          </n-tag>
          <n-tag size="small" :bordered="false">梗图档位：{{ stickerLabel(view.sticker_level) }}</n-tag>
        </div>
        <div class="muted">
          每个机器人的文件位于 <span class="mono">data/bots/&lt;id&gt;/persona</span>，缺失时回退到全局人格文件。人格文件会在保存后清空缓存并立即生效；私聊使用 direct.md，群聊使用 group.md，lessons 下的经验对两种场景共享；worldbook 下的世界书按关键词和范围命中后才注入。
        </div>
        <div v-if="!view.enabled" class="warning-item">人格功能当前在配置中关闭（persona.enabled = false），修改文件不会生效。</div>
      </div>

      <div class="card">
        <div class="card-title">人格文件</div>
        <div class="file-list">
          <button
            v-for="f in fileList"
            :key="f.path"
            type="button"
            class="file-chip"
            :class="{ active: selected === f.path }"
            @click="selectFile(f.path)"
          >
            <span class="file-chip-path mono">{{ f.path }}</span>
            <span class="file-chip-meta">
              {{ kindLabel(f.kind) }} · {{ f.exists ? formatBytes(f.size) : '未创建' }}
            </span>
          </button>
        </div>
        <div class="lesson-create">
          <n-input
            v-model:value="newLesson"
            size="small"
            placeholder="新文件名，例如 语气习惯.md"
            @keyup.enter="createPersonaFile('lessons')"
          />
          <n-button size="small" @click="createPersonaFile('lessons')">新建经验</n-button>
          <n-button size="small" @click="createPersonaFile('worldbook')">新建世界书</n-button>
        </div>
      </div>

      <div class="card">
        <div class="card-title persona-editor-head">
          <span class="mono">{{ selected }}</span>
          <n-tag v-if="fileInfo && !fileInfo.exists" size="small" type="warning" :bordered="false">未创建</n-tag>
          <n-tag v-if="dirty" size="small" type="warning" :bordered="false">未保存</n-tag>
          <span class="toolbar-spacer" />
          <span v-if="fileInfo?.updated_at" class="muted">更新于 {{ formatTime(fileInfo.updated_at) }}</span>
        </div>
        <div v-if="fileLoading" class="center-box" style="padding: 24px">
          <n-spin size="small" />
        </div>
        <template v-else>
          <div v-if="fileKind === 'worldbook'" class="muted" style="margin-bottom: 8px">
            世界书文件使用 YAML front matter，例如 keywords: [咖啡, 拿铁] 与 scope: group（all / c2c / group）；消息命中关键词时正文才会注入提示词。
          </div>
          <n-input
            v-model:value="editor"
            type="textarea"
            class="persona-editor"
            :autosize="{ minRows: 10, maxRows: 24 }"
            :placeholder="fileInfo?.exists ? '' : '该文件尚未创建，输入内容后保存即可创建。'"
          />
          <div class="persona-editor-foot">
            <span class="muted">{{ editor.length }} 字符 · 上限 512 KB</span>
            <span class="toolbar-spacer" />
            <n-button v-if="deletable && fileInfo?.exists" size="small" type="error" ghost :loading="deleting" :disabled="saving || deleting" @click="deleteFile">
              删除{{ fileKind === 'worldbook' ? '世界书' : '经验' }}
            </n-button>
            <n-button size="small" quaternary :disabled="!dirty || saving" @click="discard">放弃修改</n-button>
            <n-button size="small" type="primary" :loading="saving" :disabled="!dirty || saving || deleting" @click="saveFile">
              保存文件
            </n-button>
          </div>
        </template>
      </div>

      <div class="card">
        <div class="card-title persona-editor-head">
          <span>系统提示预览</span>
          <span class="toolbar-spacer" />
          <n-button
            size="tiny"
            :type="previewScope === 'direct' ? 'primary' : 'default'"
            secondary
            @click="previewScope = 'direct'"
          >
            私聊
          </n-button>
          <n-button
            size="tiny"
            :type="previewScope === 'group' ? 'primary' : 'default'"
            secondary
            @click="previewScope = 'group'"
          >
            群聊
          </n-button>
          <n-button size="tiny" quaternary @click="refreshPreview">刷新预览</n-button>
        </div>
        <pre class="persona-preview">{{ previewText || '（无内容）' }}</pre>
      </div>
    </template>
  </div>
</template>
