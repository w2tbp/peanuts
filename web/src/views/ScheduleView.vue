<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { NButton, NInput, NSelect, NSpin, NSwitch, NTag, useMessage } from 'naive-ui'
import { ApiError, apiFetch } from '../api'
import type {
  ChannelView,
  ChannelsView,
  JobInput,
  JobRunView,
  JobSpecView,
  JobsResponse,
  JobView,
} from '../types'
import { errorText } from '../utils/config'
import { formatTime } from '../utils/format'

const KIND_META: Record<string, { label: string; desc: string }> = {
  proactive: { label: '主动搭话', desc: '按机会评分询问模型是否主动开口；受冷却、静默时段和群节奏约束。' },
  consolidate: { label: '记忆巩固', desc: '把当日对话与笔记整理成日记和关系图谱。' },
  cleanup: { label: '清理过期媒体', desc: '删除超过保留期的媒体缓存文件并释放空间。' },
  digest: { label: '每日小结', desc: '把昨日对话轮数、Token 用量与活跃会话推送到指定会话。' },
}

const kindOptions = Object.entries(KIND_META).map(([value, meta]) => ({
  label: `${meta.label}（${value}）`,
  value,
}))

const triggerOptions = [
  { label: '间隔触发（interval）', value: 'interval' },
  { label: 'cron 表达式', value: 'cron' },
  { label: '单次定时（once）', value: 'once' },
]

const scopeOptions = [
  { label: '私聊（c2c）', value: 'c2c' },
  { label: '群聊（group）', value: 'group' },
]

const occasionOptions = [
  { label: '自动（综合评分）', value: 'auto' },
  { label: '约定（appointment）', value: 'appointment' },
  { label: '想你（miss）', value: 'miss' },
  { label: '随性（random）', value: 'random' },
]

const OCCASION_LABELS: Record<string, string> = {
  appointment: '约定',
  miss: '想你',
  random: '随性',
}

interface FormState {
  id: string
  kind: string
  trigger: string
  cron: string
  every: string
  at: string
  channelId: string
  scope: string
  peerId: string
  occasion: string
  note: string
  enabled: boolean
}

const message = useMessage()

const jobs = ref<JobView[]>([])
const channels = ref<ChannelView[]>([])
const loading = ref(false)
const error = ref('')
const formOpen = ref(false)
const formError = ref('')
const saving = ref(false)
const acting = ref('')
const lastRun = reactive<Record<string, JobRunView>>({})

const form = reactive<FormState>({
  id: '',
  kind: 'proactive',
  trigger: 'interval',
  cron: '0 4 * * *',
  every: '1h',
  at: '',
  channelId: '',
  scope: 'c2c',
  peerId: '',
  occasion: 'auto',
  note: '',
  enabled: true,
})

const channelOptions = computed(() => {
  const ids = channels.value.map((c) => c.id)
  if (form.channelId && !ids.includes(form.channelId)) ids.unshift(form.channelId)
  return ids.map((id) => ({ label: id, value: id }))
})

const needsTarget = computed(() => form.kind === 'proactive' || form.kind === 'digest')
const isProactive = computed(() => form.kind === 'proactive')

function kindLabel(kind: string): string {
  return KIND_META[kind]?.label ?? kind
}

function kindDesc(kind: string): string {
  return KIND_META[kind]?.desc ?? ''
}

function triggerText(spec: JobSpecView): string {
  switch (spec.trigger) {
    case 'interval':
      return `每 ${spec.every || '—'}`
    case 'cron':
      return `cron ${spec.cron || '—'}`
    case 'once':
      return `单次 ${spec.at || '—'}`
    default:
      return spec.trigger || '—'
  }
}

function targetText(spec: JobSpecView): string {
  const t = spec.target
  if (!t) return ''
  return `${t.channel_id}:${t.scope}:${t.peer_id}`
}

function occasionText(spec: JobSpecView): string {
  if (!spec.occasion && !spec.note) return ''
  const label = spec.occasion ? OCCASION_LABELS[spec.occasion] ?? spec.occasion : '自动'
  return spec.note ? `${label} · ${spec.note}` : label
}

function isActing(jobId: string, action: string): boolean {
  return acting.value === `${jobId}:${action}`
}

async function loadJobs() {
  loading.value = true
  error.value = ''
  try {
    const res = await apiFetch<JobsResponse>('/api/v1/jobs')
    jobs.value = res.jobs ?? []
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
  } finally {
    loading.value = false
  }
}

async function loadChannels() {
  try {
    const res = await apiFetch<ChannelsView>('/api/v1/channels')
    channels.value = res.channels ?? []
  } catch {
    // channel list is optional for editing existing jobs
  }
}

function blankForm(): FormState {
  return {
    id: '',
    kind: 'proactive',
    trigger: 'interval',
    cron: '0 4 * * *',
    every: '1h',
    at: '',
    channelId: channels.value[0]?.id ?? '',
    scope: 'c2c',
    peerId: '',
    occasion: 'auto',
    note: '',
    enabled: true,
  }
}

function startCreate() {
  Object.assign(form, blankForm())
  formOpen.value = true
  formError.value = ''
}

function startEdit(j: JobView) {
  Object.assign(form, {
    id: j.id,
    kind: j.kind,
    trigger: j.spec.trigger,
    cron: j.spec.cron ?? '',
    every: j.spec.every ?? '',
    at: j.spec.at ?? '',
    channelId: j.spec.target?.channel_id ?? '',
    scope: j.spec.target?.scope || 'c2c',
    peerId: j.spec.target?.peer_id ?? '',
    occasion: j.spec.occasion || 'auto',
    note: j.spec.note ?? '',
    enabled: j.enabled,
  })
  formOpen.value = true
  formError.value = ''
}

function cancelForm() {
  formOpen.value = false
  formError.value = ''
}

function buildSpec(): JobSpecView | null {
  const spec: JobSpecView = { trigger: form.trigger }
  if (form.trigger === 'interval') {
    const v = form.every.trim()
    if (!v) {
      formError.value = '请填写间隔时长，例如 1h、30m'
      return null
    }
    spec.every = v
  } else if (form.trigger === 'cron') {
    const v = form.cron.trim()
    if (!v) {
      formError.value = '请填写 5 段 cron 表达式，例如 0 4 * * *'
      return null
    }
    spec.cron = v
  } else if (form.trigger === 'once') {
    const v = form.at.trim()
    if (!v) {
      formError.value = '请填写单次运行时间（RFC3339，例如 2026-12-31T20:00:00+08:00）'
      return null
    }
    spec.at = v
  } else {
    formError.value = '请选择触发器'
    return null
  }
  if (needsTarget.value) {
    const ch = form.channelId.trim()
    const peer = form.peerId.trim()
    if (!ch || !peer) {
      formError.value = '请填写目标通道和会话对象（peer_id）'
      return null
    }
    spec.target = { channel_id: ch, scope: form.scope, peer_id: peer }
  }
  if (isProactive.value) {
    if (form.occasion !== 'auto') spec.occasion = form.occasion
    const note = form.note.trim()
    if (note) spec.note = note
  }
  return spec
}

async function save() {
  if (saving.value) return
  formError.value = ''
  const spec = buildSpec()
  if (!spec) return
  const payload: JobInput = { kind: form.kind, spec, enabled: form.enabled }
  saving.value = true
  try {
    if (form.id) {
      await apiFetch<JobView>(`/api/v1/jobs/${encodeURIComponent(form.id)}`, {
        method: 'PATCH',
        body: JSON.stringify(payload),
      })
      message.success('任务已更新')
    } else {
      await apiFetch<JobView>('/api/v1/jobs', {
        method: 'POST',
        body: JSON.stringify(payload),
      })
      message.success('任务已创建')
    }
    formOpen.value = false
    await loadJobs()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    formError.value = errorText(e)
    message.error(formError.value)
  } finally {
    saving.value = false
  }
}

async function runJob(j: JobView) {
  if (acting.value) return
  acting.value = `${j.id}:run`
  error.value = ''
  try {
    const res = await apiFetch<JobRunView>(`/api/v1/jobs/${encodeURIComponent(j.id)}/run`, { method: 'POST' })
    lastRun[j.id] = res
    if (res.error) {
      message.warning(res.summary || res.error)
    } else {
      message.success(res.summary || '运行完成')
    }
    await loadJobs()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    acting.value = ''
  }
}

async function toggleJob(j: JobView) {
  if (acting.value) return
  acting.value = `${j.id}:toggle`
  error.value = ''
  try {
    await apiFetch<JobView>(`/api/v1/jobs/${encodeURIComponent(j.id)}`, {
      method: 'PATCH',
      body: JSON.stringify({ kind: '', spec: undefined, enabled: !j.enabled }),
    })
    message.success(j.enabled ? '任务已停用' : '任务已启用')
    await loadJobs()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    acting.value = ''
  }
}

async function removeJob(j: JobView) {
  if (acting.value) return
  if (!window.confirm(`确定删除排期任务「${kindLabel(j.kind)}」？删除后不会再次自动触发。`)) return
  acting.value = `${j.id}:delete`
  error.value = ''
  try {
    await apiFetch<{ ok: boolean; id: string }>(`/api/v1/jobs/${encodeURIComponent(j.id)}`, { method: 'DELETE' })
    delete lastRun[j.id]
    message.success('任务已删除')
    await loadJobs()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    acting.value = ''
  }
}

onMounted(() => {
  void loadJobs()
  void loadChannels()
})
</script>

<template>
  <div class="page schedule-page">
    <div v-if="error" class="warning-item">{{ error }}</div>

    <div class="card">
      <div class="card-head">
        <div class="card-title">排期任务（{{ jobs.length }}）</div>
        <div class="media-actions">
          <n-button size="small" secondary :loading="loading" @click="loadJobs">刷新</n-button>
          <n-button v-if="!formOpen" size="small" type="primary" @click="startCreate">新建任务</n-button>
        </div>
      </div>
      <div class="muted schedule-intro">
        调度器每 30 秒检查一次到期任务；群内可用 /silent [分钟] 临时静音，用 /quiet /normal /chatty 切换群节奏。主动搭话还需在「设置」中开启并配置阈值与防打扰。
      </div>

      <div v-if="formOpen" class="schedule-form">
        <div class="schedule-form-title">{{ form.id ? '编辑任务' : '新建任务' }}</div>
        <div class="upload-grid">
          <div class="upload-field">
            <div class="field-label">任务类型</div>
            <n-select v-model:value="form.kind" size="small" :options="kindOptions" />
          </div>
          <div class="upload-field">
            <div class="field-label">触发器</div>
            <n-select v-model:value="form.trigger" size="small" :options="triggerOptions" />
          </div>
          <div v-if="form.trigger === 'interval'" class="upload-field">
            <div class="field-label">间隔（如 1h / 30m）</div>
            <n-input v-model:value="form.every" size="small" placeholder="例如 1h" />
          </div>
          <div v-else-if="form.trigger === 'cron'" class="upload-field">
            <div class="field-label">cron（分 时 日 月 周）</div>
            <n-input v-model:value="form.cron" size="small" placeholder="例如 0 4 * * *" />
          </div>
          <div v-else class="upload-field">
            <div class="field-label">单次时间（RFC3339）</div>
            <n-input v-model:value="form.at" size="small" placeholder="2026-12-31T20:00:00+08:00" />
          </div>
          <div class="upload-field">
            <div class="field-label">启用</div>
            <div class="schedule-switch-row">
              <n-switch v-model:value="form.enabled" />
              <span class="muted">{{ form.enabled ? '启用后按计划触发' : '仅保存不自动触发' }}</span>
            </div>
          </div>
        </div>

        <div v-if="needsTarget" class="upload-grid schedule-form-row">
          <div class="upload-field">
            <div class="field-label">目标通道</div>
            <n-select
              v-model:value="form.channelId"
              size="small"
              :options="channelOptions"
              filterable
              tag
              placeholder="选择或输入通道 ID"
            />
          </div>
          <div class="upload-field">
            <div class="field-label">会话类型</div>
            <n-select v-model:value="form.scope" size="small" :options="scopeOptions" />
          </div>
          <div class="upload-field">
            <div class="field-label">会话对象（peer_id）</div>
            <n-input v-model:value="form.peerId" size="small" placeholder="私聊填用户 ID，群聊填群 ID" />
          </div>
        </div>

        <div v-if="isProactive" class="upload-grid schedule-form-row">
          <div class="upload-field">
            <div class="field-label">机会类型</div>
            <n-select v-model:value="form.occasion" size="small" :options="occasionOptions" />
          </div>
          <div class="upload-field schedule-note-field">
            <div class="field-label">约定 / 说明（可选）</div>
            <n-input v-model:value="form.note" size="small" placeholder="例如：约好晚上一起看星星" />
          </div>
        </div>

        <div v-if="formError" class="warning-item schedule-form-error">{{ formError }}</div>
        <div class="schedule-form-actions">
          <n-button size="small" type="primary" :loading="saving" @click="save">保存任务</n-button>
          <n-button size="small" secondary :disabled="saving" @click="cancelForm">取消</n-button>
        </div>
      </div>

      <div v-if="!jobs.length && loading" class="center-box">
        <n-spin size="small" />
      </div>
      <div v-else-if="!jobs.length" class="muted empty-hint">
        还没有排期任务。可以从「记忆巩固」「清理过期媒体」或「每日小结」开始创建一个。
      </div>
      <div v-else class="schedule-list">
        <div v-for="j in jobs" :key="j.id" class="schedule-item">
          <div class="schedule-item-top">
            <div class="schedule-item-title">
              <span class="schedule-kind">{{ kindLabel(j.kind) }}</span>
              <n-tag size="tiny" :type="j.enabled ? 'success' : 'default'" :bordered="false">
                {{ j.enabled ? '已启用' : '已停用' }}
              </n-tag>
            </div>
            <div class="schedule-item-actions">
              <n-button
                size="tiny"
                type="primary"
                :loading="isActing(j.id, 'run')"
                :disabled="Boolean(acting)"
                @click="runJob(j)"
              >
                立即运行
              </n-button>
              <n-button
                size="tiny"
                secondary
                :loading="isActing(j.id, 'toggle')"
                :disabled="Boolean(acting)"
                @click="toggleJob(j)"
              >
                {{ j.enabled ? '停用' : '启用' }}
              </n-button>
              <n-button size="tiny" secondary :disabled="Boolean(acting)" @click="startEdit(j)">编辑</n-button>
              <n-button
                size="tiny"
                secondary
                type="error"
                :loading="isActing(j.id, 'delete')"
                :disabled="Boolean(acting)"
                @click="removeJob(j)"
              >
                删除
              </n-button>
            </div>
          </div>
          <div class="schedule-desc muted">{{ kindDesc(j.kind) }}</div>
          <div class="schedule-spec">
            <span class="schedule-chip">{{ triggerText(j.spec) }}</span>
            <span v-if="targetText(j.spec)" class="schedule-chip">{{ targetText(j.spec) }}</span>
            <span v-if="occasionText(j.spec)" class="schedule-chip">{{ occasionText(j.spec) }}</span>
          </div>
          <div class="schedule-times muted">
            下次运行：{{ j.next_run_at ? formatTime(j.next_run_at) : j.enabled ? '—' : '已停用' }}
            · 上次运行：{{ j.last_run_at ? formatTime(j.last_run_at) : '尚未运行' }}
          </div>
          <div
            v-if="lastRun[j.id]"
            class="schedule-last"
            :class="{ error: Boolean(lastRun[j.id].error) }"
          >
            本次结果（{{ formatTime(lastRun[j.id].ran_at) }}）：{{ lastRun[j.id].summary || '无摘要' }}
            <template v-if="lastRun[j.id].error"> · 错误：{{ lastRun[j.id].error }}</template>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
