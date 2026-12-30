<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { NButton, NSpin, NTag } from 'naive-ui'
import QRCode from 'qrcode'
import { ApiError, apiFetch } from '../api'
import type { BindState } from '../types'
import { formatTime } from '../utils/format'

const state = ref<BindState | null>(null)
const error = ref('')
const busy = ref('')
const qrDataUrl = ref('')
let pollTimer: number | undefined
let qrUrl = ''

function stopPolling() {
  if (pollTimer !== undefined) {
    window.clearInterval(pollTimer)
    pollTimer = undefined
  }
}

function startPolling() {
  if (pollTimer === undefined) {
    pollTimer = window.setInterval(() => {
      void poll()
    }, 2000)
  }
}

async function renderQR(url: string) {
  try {
    const data = await QRCode.toDataURL(url, {
      width: 320,
      margin: 1,
      errorCorrectionLevel: 'M',
      color: { dark: '#1b1916ff', light: '#fff8f1ff' },
    })
    if (qrUrl === url) qrDataUrl.value = data
  } catch {
    if (qrUrl === url) error.value = '二维码渲染失败，请直接点击下方链接打开绑定页'
  }
}

function apply(next: BindState) {
  state.value = next
  if (next.phase === 'waiting' && next.url) {
    if (qrUrl !== next.url) {
      qrUrl = next.url
      qrDataUrl.value = ''
      void renderQR(next.url)
    }
    startPolling()
  } else {
    stopPolling()
    if (next.phase !== 'waiting') qrUrl = ''
  }
}

async function loadState() {
  const next = await apiFetch<BindState>('/api/v1/bind/qq')
  apply(next)
  return next
}

async function poll() {
  if (busy.value) return
  try {
    await loadState()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    // transient polling errors are ignored; the next tick retries
  }
}

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : '请求失败'
}

async function runAction(action: 'start' | 'refresh' | 'unbind') {
  if (busy.value) return
  busy.value = action
  error.value = ''
  try {
    const next = await apiFetch<BindState>(`/api/v1/bind/qq/${action}`, { method: 'POST' })
    apply(next)
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    try {
      await loadState()
    } catch {
      /* keep the current state */
    }
  } finally {
    busy.value = ''
  }
}

function onUnbind() {
  if (!window.confirm('解绑会删除已保存的机器人凭据并停止通道，确定继续？')) return
  void runAction('unbind')
}

onMounted(async () => {
  try {
    const next = await loadState()
    if (next.phase === 'idle') {
      await runAction('start')
    }
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
  }
})

onBeforeUnmount(stopPolling)

const phase = computed(() => state.value?.phase ?? '')
const locked = computed(() => Boolean(state.value?.locked_by))
const lockedLabel = computed(() => (state.value?.locked_by === 'env' ? '环境变量' : 'config.yaml'))
</script>

<template>
  <div class="page bind-page">
    <div v-if="error" class="warning-item">{{ error }}</div>

    <div v-if="!state" class="card" style="display: grid; place-items: center; padding: 40px">
      <n-spin size="small" />
    </div>

    <template v-else>
      <div class="card">
        <div class="card-title bind-head">
          <span>QQ 机器人接入</span>
          <n-tag v-if="state.channel_id" size="small" :bordered="false">{{ state.channel_id }}</n-tag>
        </div>

        <template v-if="phase === 'bound'">
          <div class="bind-status ok">机器人已绑定</div>
          <div class="bind-meta">
            <div>AppID：<span class="mono">{{ state.app_id || '—' }}</span></div>
            <div v-if="locked">凭据来源：{{ lockedLabel }}（只读，无法在管理台修改）</div>
            <div v-else>凭据保存在 SQLite settings 中，重启后自动生效。</div>
          </div>
          <div v-if="!locked" class="bind-actions">
            <n-button size="small" :loading="busy === 'refresh'" :disabled="!!busy" @click="runAction('refresh')">
              重新绑定
            </n-button>
            <n-button size="small" type="error" ghost :loading="busy === 'unbind'" :disabled="!!busy" @click="onUnbind">
              解绑
            </n-button>
          </div>
        </template>

        <template v-else-if="phase === 'waiting' || phase === 'saving'">
          <div class="bind-status">用手机 QQ 扫描二维码，按提示完成机器人绑定</div>
          <div class="bind-qr-wrap">
            <div class="bind-qr">
              <img v-if="qrDataUrl" :src="qrDataUrl" alt="QQ 绑定二维码" width="240" height="240" />
              <n-spin v-else size="small" />
            </div>
            <div class="bind-qr-side">
              <div class="bind-meta">
                <div>扫码后会创建 QQ 机器人，并自动把 AppID / AppSecret 写入配置、热启动通道。</div>
                <div v-if="state.issued_at">二维码生成于 {{ formatTime(state.issued_at) }}，过期会自动刷新。</div>
                <div>无法扫码时，也可在手机 QQ 中打开绑定页：</div>
              </div>
              <a
                v-if="state.url"
                class="bind-link mono"
                :href="state.url"
                target="_blank"
                rel="noopener noreferrer"
              >
                {{ state.url }}
              </a>
              <div class="bind-actions">
                <n-button size="small" :loading="busy === 'refresh'" :disabled="!!busy" @click="runAction('refresh')">
                  刷新二维码
                </n-button>
              </div>
              <div v-if="state.bound" class="muted">
                当前通道已绑定 AppID {{ state.app_id }}，完成扫码会覆盖为新机器人。
              </div>
            </div>
          </div>
          <div v-if="phase === 'saving'" class="muted" style="margin-top: 10px">扫码成功，正在保存凭据并启动通道…</div>
        </template>

        <template v-else-if="phase === 'failed'">
          <div class="bind-status err">绑定未完成</div>
          <div class="bind-meta">
            <div>{{ state.reason || '未知错误' }}</div>
            <div v-if="state.bound && state.app_id">
              当前仍绑定 AppID：<span class="mono">{{ state.app_id }}</span>
            </div>
          </div>
          <div class="bind-actions">
            <n-button
              v-if="!locked"
              size="small"
              type="primary"
              :loading="busy === 'refresh' || busy === 'start'"
              :disabled="!!busy"
              @click="runAction('refresh')"
            >
              重新生成二维码
            </n-button>
            <n-button
              v-if="state.bound && !locked"
              size="small"
              type="error"
              ghost
              :loading="busy === 'unbind'"
              :disabled="!!busy"
              @click="onUnbind"
            >
              解绑
            </n-button>
          </div>
        </template>

        <template v-else-if="phase === 'idle'">
          <div class="bind-status">尚未绑定机器人</div>
          <div class="bind-meta">扫描二维码即可把 QQ 机器人接入 peanuts，无需手动填写 AppID / AppSecret。</div>
          <div class="bind-actions">
            <n-button size="small" type="primary" :loading="busy === 'start'" :disabled="!!busy" @click="runAction('start')">
              生成绑定二维码
            </n-button>
          </div>
        </template>

        <template v-else>
          <div class="bind-status err">{{ phase === 'unavailable' ? '无法绑定' : phase }}</div>
          <div class="bind-meta">{{ state.reason || '当前配置不支持扫码绑定' }}</div>
        </template>
      </div>

      <div class="card">
        <div class="card-title">如何使用</div>
        <ol class="bind-steps">
          <li>点击生成二维码后，用手机 QQ 扫码（或在手机 QQ 中打开绑定链接）。</li>
          <li>在打开的页面确认要绑定的 QQ 机器人；完成后本页会自动更新为「已绑定」。</li>
          <li>peanuts 会把凭据写入 SQLite settings 并立即热启动通道，无需重启服务。</li>
          <li>如需更换机器人可点击「重新绑定」；解绑会删除已保存的凭据并停止通道。</li>
        </ol>
      </div>
    </template>
  </div>
</template>
