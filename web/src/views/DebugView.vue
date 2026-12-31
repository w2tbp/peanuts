<script setup lang="ts">
import { nextTick, ref } from 'vue'
import { NButton, NInput, useMessage } from 'naive-ui'
import { ApiError, apiFetch } from '../api'
import type { DebugResult } from '../types'

interface Turn {
  role: 'user' | 'assistant'
  content: string
  meta?: DebugResult
  isError?: boolean
}

const message = useMessage()
const turns = ref<Turn[]>([])
const input = ref('')
const sending = ref(false)
const listEl = ref<HTMLElement | null>(null)

async function scrollToBottom() {
  await nextTick()
  const el = listEl.value
  if (el) el.scrollTop = el.scrollHeight
}

async function send() {
  const text = input.value.trim()
  if (!text || sending.value) return
  sending.value = true
  turns.value.push({ role: 'user', content: text })
  input.value = ''
  await scrollToBottom()
  try {
    const res = await apiFetch<DebugResult>('/api/v1/debug/chat', {
      method: 'POST',
      body: JSON.stringify({ message: text }),
    })
    turns.value.push({ role: 'assistant', content: res.reply || '（空回复）', meta: res })
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    const msg = e instanceof Error ? e.message : '请求失败'
    turns.value.push({ role: 'assistant', content: msg, isError: true })
    message.error(msg)
  } finally {
    sending.value = false
    await scrollToBottom()
  }
}

async function copyText(text: string) {
  try {
    await navigator.clipboard.writeText(text)
    message.success('已复制回复')
  } catch {
    message.error('复制失败')
  }
}

function onKeydown(e: KeyboardEvent) {
  if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
    e.preventDefault()
    void send()
  }
}

function clearTurns() {
  turns.value = []
}
</script>

<template>
  <div class="page debug-page">
    <div class="debug-bar">
      <div class="debug-bar-info">
        <span class="status-dot" :class="sending ? 'warn' : 'ok'"></span>
        <span>调试会话 · {{ turns.length }} 条消息</span>
      </div>
      <n-button size="tiny" quaternary :disabled="sending || !turns.length" @click="clearTurns">清空视图</n-button>
    </div>
    <div ref="listEl" class="chat-box">
      <div v-if="!turns.length" class="chat-empty">
        不经过 QQ 直接与机器人对话，用于自测模型、人格、知识库与工具配置。<br />
        对话保存在服务端 debug 会话中，重启后仍可继续；重新加载页面会清空本地显示。
      </div>
      <div v-for="(t, i) in turns" :key="i" class="bubble-row" :class="t.role">
        <div class="bubble">
          <div :style="t.isError ? 'color: var(--err)' : ''">{{ t.content }}</div>
          <div v-if="t.meta" class="bubble-meta">
            <span>
              {{ t.meta.model }} · {{ t.meta.provider }} · 输入 {{ t.meta.usage.input_tokens }} / 输出
              {{ t.meta.usage.output_tokens }} tokens
              <template v-if="t.meta.usage.cached_tokens"> · 缓存 {{ t.meta.usage.cached_tokens }}</template>
              · {{ t.meta.iterations }} 轮
            </span>
            <button type="button" class="bubble-copy" @click="copyText(t.content)">复制</button>
          </div>
        </div>
      </div>
      <div v-if="sending" class="bubble-row assistant">
        <div class="bubble bubble-typing">
          <span class="typing-dot"></span>
          <span class="typing-dot"></span>
          <span class="typing-dot"></span>
        </div>
      </div>
    </div>
    <div class="composer">
      <n-input
        v-model:value="input"
        type="textarea"
        :autosize="{ minRows: 2, maxRows: 6 }"
        placeholder="输入消息，Ctrl+Enter 发送"
        :disabled="sending"
        @keydown="onKeydown"
      />
      <div style="display: flex; gap: 8px">
        <n-button type="primary" :loading="sending" :disabled="!input.trim()" @click="send">发送</n-button>
      </div>
    </div>
  </div>
</template>
