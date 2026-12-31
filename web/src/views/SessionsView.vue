<script setup lang="ts">
import { nextTick, onMounted, ref } from 'vue'
import { NButton, NSpin, NTag, useMessage } from 'naive-ui'
import { ApiError, apiFetch } from '../api'
import type { MessageView, SessionView } from '../types'
import { errorText, scopeLabel } from '../utils/config'
import { formatTime } from '../utils/format'

const message = useMessage()
const sessions = ref<SessionView[]>([])
const listLoading = ref(false)
const error = ref('')
const selectedId = ref('')
const current = ref<SessionView | null>(null)
const messages = ref<MessageView[]>([])
const messagesLoading = ref(false)
const messagesError = ref('')
const resetting = ref(false)
const stopping = ref(false)
const deleting = ref(false)
const detailEl = ref<HTMLElement | null>(null)

function roleLabel(role: string): string {
  switch (role) {
    case 'user':
      return '用户'
    case 'assistant':
      return '助手'
    case 'system':
      return '系统'
    case 'tool':
      return '工具'
    default:
      return role
  }
}

async function loadSessions() {
  listLoading.value = true
  error.value = ''
  try {
    const res = await apiFetch<{ sessions: SessionView[] }>('/api/v1/sessions')
    sessions.value = res.sessions ?? []
    if (selectedId.value) {
      const found = sessions.value.find((s) => s.id === selectedId.value)
      if (found) current.value = found
    }
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
  } finally {
    listLoading.value = false
  }
}

async function reloadMessages() {
  const id = selectedId.value
  if (!id) return
  messagesLoading.value = true
  messagesError.value = ''
  try {
    const res = await apiFetch<{ session: SessionView; messages: MessageView[] }>(
      `/api/v1/sessions/${encodeURIComponent(id)}/messages?limit=200`,
    )
    current.value = res.session
    messages.value = res.messages ?? []
    const idx = sessions.value.findIndex((s) => s.id === res.session.id)
    if (idx >= 0) sessions.value[idx] = res.session
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    messagesError.value = errorText(e)
  } finally {
    messagesLoading.value = false
  }
}

async function openSession(id: string) {
  if (selectedId.value === id && !messagesLoading.value) return
  selectedId.value = id
  current.value = sessions.value.find((s) => s.id === id) ?? null
  messages.value = []
  await reloadMessages()
  if (window.innerWidth <= 768) {
    await nextTick()
    detailEl.value?.scrollIntoView({ behavior: 'smooth', block: 'start' })
  }
}

onMounted(() => {
  void loadSessions()
})

async function resetCurrent() {
  if (!current.value || resetting.value) return
  const id = current.value.id
  if (
    !window.confirm(
      `重置会话 ${id} 将开启新的对话纪元：后续对话不再携带当前上下文，历史消息仍会保留。确定继续？`,
    )
  ) {
    return
  }
  resetting.value = true
  error.value = ''
  try {
    const res = await apiFetch<{ session: SessionView }>(
      `/api/v1/sessions/${encodeURIComponent(id)}/reset`,
      { method: 'POST' },
    )
    current.value = res.session
    message.success(`会话已重置，当前为第 ${res.session.epoch} 纪元`)
    await reloadMessages()
    await loadSessions()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    resetting.value = false
  }
}

async function deleteCurrent() {
  if (!current.value || deleting.value) return
  const id = current.value.id
  if (
    !window.confirm(
      `删除会话 ${id} 将永久删除该会话及其全部消息记录，且无法恢复。确定继续？`,
    )
  ) {
    return
  }
  deleting.value = true
  error.value = ''
  try {
    await apiFetch<{ ok: boolean; id: string }>(
      `/api/v1/sessions/${encodeURIComponent(id)}`,
      { method: 'DELETE' },
    )
    message.success('会话已删除')
    selectedId.value = ''
    current.value = null
    messages.value = []
    messagesError.value = ''
    await loadSessions()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    deleting.value = false
  }
}

async function stopCurrent() {
  if (!current.value || stopping.value) return
  const id = current.value.id
  stopping.value = true
  error.value = ''
  try {
    const res = await apiFetch<{ ok: boolean; stopped: boolean }>(
      `/api/v1/sessions/${encodeURIComponent(id)}/stop`,
      { method: 'POST' },
    )
    if (res.stopped) {
      message.success('已请求停止当前处理')
    } else {
      message.info('当前会话没有正在进行的任务')
    }
    await loadSessions()
    await reloadMessages()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    stopping.value = false
  }
}
</script>

<template>
  <div class="page sessions-page">
    <div v-if="error" class="warning-item">{{ error }}</div>

    <div class="sessions-layout">
      <div class="card session-list-panel">
        <div class="card-title flex-head">
          <span>会话列表</span>
          <span class="toolbar-spacer" />
          <n-button size="tiny" quaternary :loading="listLoading" @click="loadSessions">刷新</n-button>
        </div>
        <div v-if="!sessions.length && listLoading" class="center-box">
          <n-spin size="small" />
        </div>
        <div v-else-if="!sessions.length" class="muted">暂无会话记录。</div>
        <div v-else class="session-list">
          <button
            v-for="s in sessions"
            :key="s.id"
            type="button"
            class="session-item"
            :class="{ active: selectedId === s.id }"
            @click="openSession(s.id)"
          >
            <div class="session-item-top">
              <span class="session-item-title">{{ s.title || s.peer_id || s.id }}</span>
              <n-tag v-if="s.busy" size="tiny" type="warning" :bordered="false">处理中</n-tag>
            </div>
            <div class="session-item-meta">
              <n-tag size="tiny" :bordered="false">{{ scopeLabel(s.scope) }}</n-tag>
              <span class="mono muted">{{ s.channel_id }}</span>
              <span class="muted session-item-id">· {{ s.id }}</span>
            </div>
            <div class="session-item-meta muted">
              <span>第 {{ s.epoch }} 纪元</span>
              <span v-if="s.model"> · {{ s.model }}</span>
              <span v-if="s.pending || s.running"> · 排队 {{ s.pending }} / 运行 {{ s.running }}</span>
            </div>
            <div class="session-item-meta muted">更新于 {{ formatTime(s.updated_at) }}</div>
          </button>
        </div>
      </div>

      <div ref="detailEl" class="card session-detail-panel">
        <div v-if="!selectedId" class="muted center-box" style="padding: 30px">
          从左侧选择一个会话查看消息。
        </div>
        <template v-else>
          <div class="card-title flex-head">
            <span class="mono session-detail-id">{{ selectedId }}</span>
            <span class="toolbar-spacer" />
            <n-button size="tiny" :loading="messagesLoading" @click="reloadMessages">刷新消息</n-button>
            <n-button
              size="tiny"
              type="warning"
              secondary
              :loading="stopping"
              :disabled="!current || !current.busy"
              @click="stopCurrent"
            >
              停止处理
            </n-button>
            <n-button size="tiny" type="error" ghost :loading="resetting" @click="resetCurrent">
              重置会话
            </n-button>
            <n-button size="tiny" type="error" :loading="deleting" @click="deleteCurrent">
              删除会话
            </n-button>
          </div>

          <div v-if="current" class="session-detail-meta muted">
            <n-tag size="tiny" :bordered="false">{{ scopeLabel(current.scope) }}</n-tag>
            <span class="mono">{{ current.channel_id }}</span>
            <span>对端 {{ current.peer_id }}</span>
            <span>第 {{ current.epoch }} 纪元</span>
            <span v-if="current.model">模型 {{ current.model }}</span>
            <span v-if="current.preset">预设 {{ current.preset }}</span>
            <span>排队 {{ current.pending }} · 运行 {{ current.running }}</span>
          </div>

          <div v-if="messagesError" class="warning-item">{{ messagesError }}</div>

          <div v-if="messagesLoading && !messages.length" class="center-box" style="padding: 24px">
            <n-spin size="small" />
          </div>
          <div v-else-if="!messages.length" class="muted" style="padding: 12px 0">该会话暂无消息。</div>
          <div v-else class="messages-list">
            <div v-for="m in messages" :key="m.id" class="msg-row" :class="'role-' + m.role">
              <div class="msg-head">
                <span class="msg-role">{{ roleLabel(m.role) }}</span>
                <span v-if="m.sender_name || m.sender_id" class="muted">{{ m.sender_name || m.sender_id }}</span>
                <n-tag v-if="current && m.epoch !== current.epoch" size="tiny" :bordered="false">
                  纪元 {{ m.epoch }}
                </n-tag>
                <n-tag v-if="m.compacted" size="tiny" type="info" :bordered="false">已压缩</n-tag>
                <span class="toolbar-spacer" />
                <span class="muted">{{ formatTime(m.created_at) }}</span>
              </div>
              <div class="msg-content">{{ m.content }}</div>
            </div>
          </div>
        </template>
      </div>
    </div>
  </div>
</template>
