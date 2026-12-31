<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { NButton, NInput, NInputNumber, NSelect, NSpin, NSwitch, NTag, useMessage } from 'naive-ui'
import QRCode from 'qrcode'
import { ApiError, apiFetch } from '../api'
import SettingField from '../components/SettingField.vue'
import { useBotsStore } from '../stores/bots'
import type { BindState, ChannelPatch, ChannelView, ChannelsView } from '../types'
import { errorText } from '../utils/config'
import { formatTime } from '../utils/format'

interface ChannelDraft {
  enabled: boolean
  app_id: string
  app_secret: string
  streaming: boolean
  text_chunk_limit: number | null
}

interface ChannelForm {
  ch: ChannelView
  draft: ChannelDraft
  orig: ChannelDraft
}

const message = useMessage()
const bots = useBotsStore()
const state = ref<BindState | null>(null)
const error = ref('')
const busy = ref('')
const qrDataUrl = ref('')
let pollTimer: number | undefined
let qrUrl = ''
// Monotonic request generation: switching bots invalidates in-flight bind
// responses so an old bot's QR code can never appear on the new bot's page.
let bindReqSeq = 0

const forms = ref<ChannelForm[]>([])
const channelsLoading = ref(false)
const channelsError = ref('')
const channelSaving = ref('')
const channelRestarting = ref('')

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
  const seq = bindReqSeq
  try {
    const data = await QRCode.toDataURL(url, {
      width: 320,
      margin: 1,
      errorCorrectionLevel: 'M',
      color: { dark: '#1b1916ff', light: '#fff8f1ff' },
    })
    if (qrUrl === url && seq === bindReqSeq) qrDataUrl.value = data
  } catch {
    if (qrUrl === url && seq === bindReqSeq) error.value = '二维码渲染失败，请直接点击下方链接打开绑定页'
  }
}

function apply(next: BindState) {
  const prev = state.value
  state.value = next
  if (prev && prev.phase !== next.phase && (next.phase === 'bound' || prev.phase === 'bound')) {
    void loadChannels()
  }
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

function bindPath(action?: string): string {
  const id = bots.selected?.id ?? ''
  const base = id ? `/api/v1/bind/qq/${encodeURIComponent(id)}` : '/api/v1/bind/qq'
  return action ? `${base}/${action}` : base
}

async function loadState(seq = ++bindReqSeq): Promise<BindState | null> {
  if (!bots.selected) {
    if (seq !== bindReqSeq) return null
    const empty = { phase: 'unavailable', bound: false, reason: '尚未配置机器人，请先到「机器人」页新增。' } as BindState
    apply(empty)
    return empty
  }
  const path = bindPath()
  const next = await apiFetch<BindState>(path)
  if (seq !== bindReqSeq) return null
  apply(next)
  return next
}

async function poll() {
  if (busy.value) return
  try {
    await loadState(bindReqSeq)
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    // transient polling errors are ignored; the next tick retries
  }
}

async function runAction(action: 'start' | 'refresh' | 'unbind') {
  if (busy.value) return
  const seq = ++bindReqSeq
  busy.value = action
  error.value = ''
  try {
    const path = bindPath(action)
    const next = await apiFetch<BindState>(path, { method: 'POST' })
    if (seq !== bindReqSeq) return
    apply(next)
  } catch (e) {
    if (seq !== bindReqSeq || (e instanceof ApiError && e.status === 401)) return
    error.value = errorText(e)
    try {
      await loadState()
    } catch {
      /* keep the current state */
    }
  } finally {
    if (seq === bindReqSeq) busy.value = ''
  }
}

function onUnbind() {
  if (!window.confirm(`解绑 ${bots.selected?.id ?? ''} 会删除已保存的机器人凭据并停止通道，确定继续？`)) return
  void runAction('unbind')
}

function draftFromChannel(ch: ChannelView): ChannelDraft {
  const c = ch.config ?? {}
  return {
    enabled: typeof c.enabled === 'boolean' ? c.enabled : ch.enabled,
    app_id: typeof c.app_id === 'string' ? c.app_id : '',
    app_secret: '',
    streaming: c.streaming === true,
    text_chunk_limit:
      typeof c.text_chunk_limit === 'number' && c.text_chunk_limit > 0 ? c.text_chunk_limit : 4500,
  }
}

function buildForm(ch: ChannelView): ChannelForm {
  const d = draftFromChannel(ch)
  return { ch, draft: d, orig: { ...d } }
}

function chSource(ch: ChannelView, field: string): string {
  return ch.sources?.[field] ?? 'default'
}

function chLockedBy(ch: ChannelView, field: string): string {
  return ch.locked?.[field] ?? ''
}

function chLocked(ch: ChannelView, field: string): boolean {
  return Boolean(chLockedBy(ch, field))
}

function formDirty(f: ChannelForm): boolean {
  const d = f.draft
  const o = f.orig
  return (
    d.enabled !== o.enabled ||
    d.app_id !== o.app_id ||
    d.streaming !== o.streaming ||
    d.text_chunk_limit !== o.text_chunk_limit ||
    d.app_secret.trim() !== ''
  )
}

function resetChannelForm(f: ChannelForm) {
  f.draft = { ...f.orig }
}

async function loadChannels() {
  channelsLoading.value = true
  channelsError.value = ''
  try {
    const res = await apiFetch<ChannelsView>('/api/v1/channels')
    forms.value = (res.channels ?? []).map(buildForm)
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    channelsError.value = errorText(e)
  } finally {
    channelsLoading.value = false
  }
}

async function refreshChannelStates() {
  const res = await apiFetch<ChannelsView>('/api/v1/channels')
  for (const item of res.channels ?? []) {
    const f = forms.value.find((x) => x.ch.id === item.id)
    if (f) f.ch = item
  }
}

async function saveChannel(f: ChannelForm) {
  if (channelSaving.value) return
  const d = f.draft
  const o = f.orig
  if (
    d.text_chunk_limit === null ||
    typeof d.text_chunk_limit !== 'number' ||
    !Number.isFinite(d.text_chunk_limit) ||
    d.text_chunk_limit <= 0
  ) {
    message.warning('文本分片上限需为大于 0 的数字')
    return
  }
  const patch: ChannelPatch = {}
  if (d.enabled !== o.enabled) patch.enabled = d.enabled
  if (d.app_id !== o.app_id) patch.app_id = d.app_id.trim()
  if (d.streaming !== o.streaming) patch.streaming = d.streaming
  if (d.text_chunk_limit !== o.text_chunk_limit) patch.text_chunk_limit = d.text_chunk_limit
  const secret = d.app_secret.trim()
  if (secret !== '' && secret !== '****') patch.app_secret = secret
  if (Object.keys(patch).length === 0) {
    message.info('没有需要保存的修改')
    return
  }
  channelSaving.value = f.ch.id
  channelsError.value = ''
  try {
    const updated = await apiFetch<ChannelView>(`/api/v1/channels/${encodeURIComponent(f.ch.id)}`, {
      method: 'PATCH',
      body: JSON.stringify(patch),
    })
    const fresh = draftFromChannel(updated)
    f.ch = updated
    f.draft = fresh
    f.orig = { ...fresh }
    message.success(`通道 ${updated.id} 已保存并即时生效`)
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    channelsError.value = errorText(e)
    message.error(channelsError.value)
  } finally {
    channelSaving.value = ''
  }
}

async function restartChannel(f: ChannelForm) {
  if (channelRestarting.value) return
  if (!window.confirm(`重启通道 ${f.ch.id} 会断开当前连接并重新启动，确定继续？`)) return
  channelRestarting.value = f.ch.id
  channelsError.value = ''
  try {
    await apiFetch<{ ok: boolean; id: string }>(
      `/api/v1/channels/${encodeURIComponent(f.ch.id)}/restart`,
      { method: 'POST' },
    )
    message.success(`通道 ${f.ch.id} 已重启`)
    await refreshChannelStates()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    channelsError.value = errorText(e)
    message.error(channelsError.value)
  } finally {
    channelRestarting.value = ''
  }
}

function stateType(state: string): 'success' | 'warning' | 'error' | 'default' {
  switch (state) {
    case 'connected':
      return 'success'
    case 'connecting':
    case 'reconnecting':
    case 'unbound':
    case 'stopped':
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
      return '未启用'
    case 'stopped':
      return '未启动'
    default:
      return state
  }
}

async function initState() {
  try {
    const next = await loadState()
    if (next && next.phase === 'idle') await runAction('start')
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
  }
}

let ready = false
onMounted(async () => {
  try {
    await bots.load()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    channelsError.value = errorText(e)
  }
  void loadChannels()
  ready = true
  await initState()
})

watch(
  () => bots.selectedId,
  () => {
    if (!ready) return
    bindReqSeq++
    busy.value = ''
    stopPolling()
    qrUrl = ''
    qrDataUrl.value = ''
    error.value = ''
    void initState()
    void loadChannels()
  },
)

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
          <span class="toolbar-spacer" />
          <n-select
            :value="bots.selectedId"
            :options="bots.options"
            :disabled="!bots.options.length"
            size="small"
            style="width: 220px"
            placeholder="选择机器人"
            @update:value="bots.select"
          />
          <n-tag v-if="state.channel_id" size="small" :bordered="false">{{ state.channel_id }}</n-tag>
        </div>
        <div class="muted" style="margin-bottom: 10px">
          每个机器人独立扫码绑定；新增/删除机器人请到
          <router-link to="/bots" class="inline-link">机器人</router-link> 页。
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

      <div class="card">
        <div class="card-title flex-head">
          <span>通道配置</span>
          <span class="toolbar-spacer" />
          <n-button size="tiny" quaternary :loading="channelsLoading" @click="loadChannels">刷新通道</n-button>
        </div>
        <div class="muted" style="margin-bottom: 10px">
          通道级参数（启用、凭据、流式、分片上限）可在此修改并即时生效；主人、访问控制与唤醒规则请到
          <router-link to="/rules" class="inline-link">群规则</router-link> 页配置。
        </div>
        <div v-if="channelsError" class="warning-item" style="margin-bottom: 10px">{{ channelsError }}</div>
        <div v-if="!forms.length && channelsLoading" class="center-box">
          <n-spin size="small" />
        </div>
        <div v-else-if="!forms.length" class="muted">未配置任何通道。</div>
        <div v-else class="channel-admin-list">
          <div v-for="f in forms" :key="f.ch.id" class="channel-admin">
            <div class="rules-channel-head">
              <span class="channel-id">{{ f.ch.id }}</span>
              <n-tag size="tiny" :type="stateType(f.ch.state)" :bordered="false">{{ stateLabel(f.ch.state) }}</n-tag>
              <n-tag size="tiny" :bordered="false">{{ f.ch.kind }}</n-tag>
              <n-tag v-if="f.ch.bound" size="tiny" type="success" :bordered="false">已绑定</n-tag>
              <n-tag v-else size="tiny" type="warning" :bordered="false">未绑定</n-tag>
              <span class="muted">channels.{{ f.ch.id }}</span>
              <span class="toolbar-spacer" />
              <n-button
                size="tiny"
                :loading="channelRestarting === f.ch.id"
                :disabled="!f.ch.enabled || !f.ch.bound || !!channelRestarting"
                @click="restartChannel(f)"
              >
                重启通道
              </n-button>
            </div>
            <div v-if="f.ch.last_error" class="channel-error">{{ f.ch.last_error }}</div>
            <div class="muted channel-admin-times">
              <template v-if="f.ch.since">状态始于 {{ formatTime(f.ch.since) }}</template>
              <template v-if="f.ch.last_event_at"> · 最近事件 {{ formatTime(f.ch.last_event_at) }}</template>
            </div>

            <div class="channel-fields">
              <SettingField
                label="启用通道"
                hint="停用后不会连接 QQ 开放平台。"
                :source="chSource(f.ch, 'enabled')"
                :locked-by="chLockedBy(f.ch, 'enabled')"
              >
                <n-switch v-model:value="f.draft.enabled" :disabled="chLocked(f.ch, 'enabled')" />
              </SettingField>
              <SettingField
                label="AppID"
                hint="QQ 机器人 AppID。"
                :source="chSource(f.ch, 'app_id')"
                :locked-by="chLockedBy(f.ch, 'app_id')"
              >
                <n-input
                  v-model:value="f.draft.app_id"
                  placeholder="QQ 机器人 AppID"
                  :disabled="chLocked(f.ch, 'app_id')"
                />
              </SettingField>
              <SettingField
                label="AppSecret"
                :hint="f.ch.bound ? '已保存凭据，留空表示保持不变；填写新值会覆盖当前密钥。' : '尚未设置，填写后保存即可绑定凭据。'"
                :source="chSource(f.ch, 'app_secret')"
                :locked-by="chLockedBy(f.ch, 'app_secret')"
              >
                <n-input
                  v-model:value="f.draft.app_secret"
                  type="password"
                  show-password-on="click"
                  :placeholder="f.ch.bound ? '当前已设置（留空保持不变）' : '请输入 AppSecret'"
                  :disabled="chLocked(f.ch, 'app_secret')"
                />
              </SettingField>
              <SettingField
                label="流式输出"
                hint="开启后回复会边生成边分段发送。"
                :source="chSource(f.ch, 'streaming')"
                :locked-by="chLockedBy(f.ch, 'streaming')"
              >
                <n-switch v-model:value="f.draft.streaming" :disabled="chLocked(f.ch, 'streaming')" />
              </SettingField>
              <SettingField
                label="文本分片上限"
                hint="单条文本消息的最大长度（> 0），超出会分片发送。"
                :source="chSource(f.ch, 'text_chunk_limit')"
                :locked-by="chLockedBy(f.ch, 'text_chunk_limit')"
              >
                <n-input-number
                  v-model:value="f.draft.text_chunk_limit"
                  :min="1"
                  :show-button="false"
                  :disabled="chLocked(f.ch, 'text_chunk_limit')"
                />
              </SettingField>
            </div>

            <div class="channel-admin-actions">
              <span class="muted">{{ formDirty(f) ? '有未保存的修改' : '已保存' }}</span>
              <span class="toolbar-spacer" />
              <n-button
                size="small"
                quaternary
                :disabled="!formDirty(f) || !!channelSaving"
                @click="resetChannelForm(f)"
              >
                放弃修改
              </n-button>
              <n-button
                size="small"
                type="primary"
                :loading="channelSaving === f.ch.id"
                :disabled="!formDirty(f) || !!channelSaving"
                @click="saveChannel(f)"
              >
                保存通道
              </n-button>
            </div>
          </div>
        </div>
      </div>
    </template>
  </div>
</template>
