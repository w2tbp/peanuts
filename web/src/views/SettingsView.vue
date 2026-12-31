<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { NButton, NInput, NInputNumber, NSelect, NSpin, NSwitch, useMessage } from 'naive-ui'
import { ApiError, apiFetch } from '../api'
import SettingField from '../components/SettingField.vue'
import type { ConfigView, SettingValue } from '../types'
import { asBool, asNumber, asString, errorText, getPath, sameValue } from '../utils/config'

const KEYS = [
  'llm.default_provider',
  'llm.default_model',
  'agent.max_tool_iterations',
  'agent.processing_timeout',
  'agent.max_queue',
  'agent.history_limit',
  'agent.stream_throttle_ms',
  'agent.show_reasoning',
  'agent.context.compress_at_ratio',
  'agent.context.keep_recent',
  'agent.context.window_tokens',
  'tools.qq_send.mode',
  'memory.enabled',
  'memory.consolidate.enabled',
  'memory.consolidate.schedule',
  'media.enabled',
  'tts.enabled',
  'tts.provider',
  'tts.model',
  'tts.voice',
  'tts.format',
  'tts.speed',
  'tts.max_chars',
  'schedule.enabled',
  'schedule.threshold',
  'schedule.cooldown_minutes',
  'schedule.hourly_cap',
  'schedule.quiet_start',
  'schedule.quiet_end',
  'schedule.goodnight_minutes',
] as const

type SettingKey = (typeof KEYS)[number]

const NUMERIC_KEYS: readonly SettingKey[] = [
  'agent.max_tool_iterations',
  'agent.max_queue',
  'agent.history_limit',
  'agent.stream_throttle_ms',
  'agent.context.compress_at_ratio',
  'agent.context.keep_recent',
  'agent.context.window_tokens',
  'schedule.threshold',
  'schedule.cooldown_minutes',
  'schedule.hourly_cap',
  'schedule.quiet_start',
  'schedule.quiet_end',
  'schedule.goodnight_minutes',
  'tts.speed',
  'tts.max_chars',
]

const TRIMMED_KEYS = new Set<SettingKey>([
  'agent.processing_timeout',
  'memory.consolidate.schedule',
  'tts.provider',
  'tts.model',
  'tts.voice',
])

const qqSendOptions = [
  { label: '纯文本自动发送（auto）', value: 'auto' },
  { label: '必须调用 qq_send（tool）', value: 'tool' },
]

const formatOptions = [
  { label: 'MP3 (audio/mpeg)', value: 'mp3' },
  { label: 'Opus (audio/ogg)', value: 'opus' },
  { label: 'AAC (audio/aac)', value: 'aac' },
  { label: 'FLAC (audio/flac)', value: 'flac' },
  { label: 'WAV (audio/wav)', value: 'wav' },
]

const message = useMessage()
const view = ref<ConfigView | null>(null)
const draft = ref<Record<string, any>>({})
const orig = ref<Record<string, any>>({})
const loading = ref(false)
const saving = ref(false)
const resettingKey = ref('')
const error = ref('')

function draftFrom(v: ConfigView): Record<string, any> {
  const c = v.config
  return {
    'llm.default_provider': asString(getPath(c, 'llm.default_provider')),
    'llm.default_model': asString(getPath(c, 'llm.default_model')),
    'agent.max_tool_iterations': asNumber(getPath(c, 'agent.max_tool_iterations')),
    'agent.processing_timeout': asString(getPath(c, 'agent.processing_timeout')),
    'agent.max_queue': asNumber(getPath(c, 'agent.max_queue')),
    'agent.history_limit': asNumber(getPath(c, 'agent.history_limit')),
    'agent.stream_throttle_ms': asNumber(getPath(c, 'agent.stream_throttle_ms')),
    'agent.show_reasoning': asBool(getPath(c, 'agent.show_reasoning')),
    'agent.context.compress_at_ratio': asNumber(getPath(c, 'agent.context.compress_at_ratio')),
    'agent.context.keep_recent': asNumber(getPath(c, 'agent.context.keep_recent')),
    'agent.context.window_tokens': asNumber(getPath(c, 'agent.context.window_tokens')),
    'tools.qq_send.mode': asString(getPath(c, 'tools.qq_send.mode')),
    'memory.enabled': asBool(getPath(c, 'memory.enabled')),
    'memory.consolidate.enabled': asBool(getPath(c, 'memory.consolidate.enabled')),
    'memory.consolidate.schedule': asString(getPath(c, 'memory.consolidate.schedule')),
    'media.enabled': asBool(getPath(c, 'media.enabled')),
    'tts.enabled': asBool(getPath(c, 'tts.enabled')),
    'tts.provider': asString(getPath(c, 'tts.provider')),
    'tts.model': asString(getPath(c, 'tts.model')),
    'tts.voice': asString(getPath(c, 'tts.voice')),
    'tts.format': asString(getPath(c, 'tts.format')),
    'tts.speed': asNumber(getPath(c, 'tts.speed')),
    'tts.max_chars': asNumber(getPath(c, 'tts.max_chars')),
    'schedule.enabled': asBool(getPath(c, 'schedule.enabled')),
    'schedule.threshold': asNumber(getPath(c, 'schedule.threshold')),
    'schedule.cooldown_minutes': asNumber(getPath(c, 'schedule.cooldown_minutes')),
    'schedule.hourly_cap': asNumber(getPath(c, 'schedule.hourly_cap')),
    'schedule.quiet_start': asNumber(getPath(c, 'schedule.quiet_start')),
    'schedule.quiet_end': asNumber(getPath(c, 'schedule.quiet_end')),
    'schedule.goodnight_minutes': asNumber(getPath(c, 'schedule.goodnight_minutes')),
  }
}

function applyView(next: ConfigView) {
  view.value = next
  const fresh = draftFrom(next)
  draft.value = { ...fresh }
  orig.value = { ...fresh }
}

function currentValue(key: SettingKey): unknown {
  const v = draft.value[key]
  return TRIMMED_KEYS.has(key) ? String(v ?? '').trim() : v
}

const dirty = computed(() => KEYS.some((key) => !sameValue(currentValue(key), orig.value[key])))

const providerOptions = computed(() => {
  const providers = getPath(view.value?.config, 'llm.providers')
  if (!providers || typeof providers !== 'object') return []
  return Object.keys(providers as Record<string, unknown>)
    .sort()
    .map((name) => ({ label: name, value: name }))
})

const modelOptions = computed(() => {
  const provName = String(draft.value['llm.default_provider'] ?? '')
  const providers = getPath(view.value?.config, 'llm.providers') as Record<string, any> | undefined
  const models = providers?.[provName]?.models
  const opts: { label: string; value: string }[] = Array.isArray(models)
    ? models.filter((m): m is string => typeof m === 'string' && m !== '').map((m) => ({ label: m, value: m }))
    : []
  const cur = String(draft.value['llm.default_model'] ?? '')
  if (cur && !opts.some((o) => o.value === cur)) opts.unshift({ label: cur, value: cur })
  return opts
})

function source(key: string): string {
  return view.value?.sources[key] ?? 'default'
}

function lockedBy(key: string): string {
  return view.value?.locked[key] ?? ''
}

function locked(key: string): boolean {
  return Boolean(lockedBy(key))
}

function canReset(key: string): boolean {
  return source(key) === 'db' && !locked(key)
}

async function reload() {
  loading.value = true
  error.value = ''
  try {
    applyView(await apiFetch<ConfigView>('/api/v1/config'))
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  void reload()
})

function discard() {
  if (!dirty.value) return
  if (!window.confirm('放弃未保存的修改？')) return
  const fresh = draftFrom(view.value as ConfigView)
  draft.value = { ...fresh }
}

async function save() {
  if (!view.value || saving.value) return
  for (const key of NUMERIC_KEYS) {
    const v = draft.value[key]
    if (v === null || v === undefined || typeof v !== 'number' || !Number.isFinite(v)) {
      message.warning(`请填写有效的数字：${key}`)
      return
    }
  }
  const payload: Record<string, SettingValue> = {}
  for (const key of KEYS) {
    const val = currentValue(key)
    if (!sameValue(val, orig.value[key])) {
      payload[key] = val as SettingValue
    }
  }
  if (Object.keys(payload).length === 0) {
    message.info('没有需要保存的修改')
    return
  }
  saving.value = true
  error.value = ''
  try {
    const next = await apiFetch<ConfigView>('/api/v1/settings', {
      method: 'PATCH',
      body: JSON.stringify({ set: payload }),
    })
    applyView(next)
    message.success('已保存并即时生效')
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    saving.value = false
  }
}

async function resetKey(key: string) {
  if (!view.value || resettingKey.value) return
  resettingKey.value = key
  error.value = ''
  try {
    const next = await apiFetch<ConfigView>('/api/v1/settings', {
      method: 'PATCH',
      body: JSON.stringify({ unset: [key] }),
    })
    view.value = next
    const fresh = draftFrom(next)
    orig.value = { ...orig.value, [key]: fresh[key] }
    draft.value = { ...draft.value, [key]: fresh[key] }
    message.success('已恢复默认值')
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    resettingKey.value = ''
  }
}
</script>

<template>
  <div class="page settings-page">
    <div v-if="error" class="warning-item">{{ error }}</div>

    <div v-if="!view && loading" class="card center-box">
      <n-spin size="small" />
    </div>

    <template v-if="view">
      <div v-if="view.warnings?.length" class="card">
        <div class="card-title">配置警告</div>
        <div class="warning-list">
          <div v-for="(w, i) in view.warnings" :key="i" class="warning-item">{{ w }}</div>
        </div>
      </div>

      <div class="card">
        <div class="card-title">模型（LLM）</div>
        <SettingField
          label="默认提供方"
          hint="默认使用的模型提供方，需已存在于 llm.providers 中。"
          :source="source('llm.default_provider')"
          :locked-by="lockedBy('llm.default_provider')"
          :resettable="canReset('llm.default_provider')"
          :resetting="resettingKey === 'llm.default_provider'"
          @reset="resetKey('llm.default_provider')"
        >
          <n-select
            v-model:value="draft['llm.default_provider']"
            :options="providerOptions"
            :disabled="locked('llm.default_provider')"
            placeholder="选择提供方"
          />
        </SettingField>
        <SettingField
          label="默认模型"
          hint="默认模型名；会话级模型覆盖优先于该设置。"
          :source="source('llm.default_model')"
          :locked-by="lockedBy('llm.default_model')"
          :resettable="canReset('llm.default_model')"
          :resetting="resettingKey === 'llm.default_model'"
          @reset="resetKey('llm.default_model')"
        >
          <n-select
            v-model:value="draft['llm.default_model']"
            :options="modelOptions"
            :disabled="locked('llm.default_model')"
            filterable
            tag
            placeholder="选择或输入模型名"
          />
        </SettingField>
      </div>

      <div class="card">
        <div class="card-title">智能体与上下文</div>
        <SettingField
          label="最大工具轮数"
          hint="单轮回复内工具调用的最大轮数（≥ 1）。"
          :source="source('agent.max_tool_iterations')"
          :locked-by="lockedBy('agent.max_tool_iterations')"
          :resettable="canReset('agent.max_tool_iterations')"
          :resetting="resettingKey === 'agent.max_tool_iterations'"
          @reset="resetKey('agent.max_tool_iterations')"
        >
          <n-input-number
            v-model:value="draft['agent.max_tool_iterations']"
            :min="1"
            :show-button="false"
            :disabled="locked('agent.max_tool_iterations')"
          />
        </SettingField>
        <SettingField
          label="处理超时"
          hint="单轮回复的处理超时，Go duration 格式，例如 30m、90s。"
          :source="source('agent.processing_timeout')"
          :locked-by="lockedBy('agent.processing_timeout')"
          :resettable="canReset('agent.processing_timeout')"
          :resetting="resettingKey === 'agent.processing_timeout'"
          @reset="resetKey('agent.processing_timeout')"
        >
          <n-input
            v-model:value="draft['agent.processing_timeout']"
            placeholder="例如 30m"
            :disabled="locked('agent.processing_timeout')"
          />
        </SettingField>
        <SettingField
          label="会话排队上限"
          hint="每个会话最多排队的任务数（≥ 1）；对新建的会话队列生效。"
          :source="source('agent.max_queue')"
          :locked-by="lockedBy('agent.max_queue')"
          :resettable="canReset('agent.max_queue')"
          :resetting="resettingKey === 'agent.max_queue'"
          @reset="resetKey('agent.max_queue')"
        >
          <n-input-number
            v-model:value="draft['agent.max_queue']"
            :min="1"
            :show-button="false"
            :disabled="locked('agent.max_queue')"
          />
        </SettingField>
        <SettingField
          label="历史消息条数"
          hint="每次请求加载的历史消息条数；0 表示关闭群聊上下文缓冲（≥ 0）。"
          :source="source('agent.history_limit')"
          :locked-by="lockedBy('agent.history_limit')"
          :resettable="canReset('agent.history_limit')"
          :resetting="resettingKey === 'agent.history_limit'"
          @reset="resetKey('agent.history_limit')"
        >
          <n-input-number
            v-model:value="draft['agent.history_limit']"
            :min="0"
            :show-button="false"
            :disabled="locked('agent.history_limit')"
          />
        </SettingField>
        <SettingField
          label="流式节流（毫秒）"
          hint="流式输出节流间隔（≥ 0）。"
          :source="source('agent.stream_throttle_ms')"
          :locked-by="lockedBy('agent.stream_throttle_ms')"
          :resettable="canReset('agent.stream_throttle_ms')"
          :resetting="resettingKey === 'agent.stream_throttle_ms'"
          @reset="resetKey('agent.stream_throttle_ms')"
        >
          <n-input-number
            v-model:value="draft['agent.stream_throttle_ms']"
            :min="0"
            :show-button="false"
            :disabled="locked('agent.stream_throttle_ms')"
          />
        </SettingField>
        <SettingField
          label="展示思考过程"
          hint="开启后，推理模型返回的思考内容会以可折叠的「思考过程」区块显示在回复前；默认关闭。"
          :source="source('agent.show_reasoning')"
          :locked-by="lockedBy('agent.show_reasoning')"
          :resettable="canReset('agent.show_reasoning')"
          :resetting="resettingKey === 'agent.show_reasoning'"
          @reset="resetKey('agent.show_reasoning')"
        >
          <n-switch v-model:value="draft['agent.show_reasoning']" :disabled="locked('agent.show_reasoning')" />
        </SettingField>
        <SettingField
          label="发言模式"
          hint="auto：模型最终输出的纯文本自动发送，qq_send 仍用于引用/卡片/分段；tool：必须调用 qq_send 发言，直接输出的纯文本不发送（工具模式下不流式输出）。"
          :source="source('tools.qq_send.mode')"
          :locked-by="lockedBy('tools.qq_send.mode')"
          :resettable="canReset('tools.qq_send.mode')"
          :resetting="resettingKey === 'tools.qq_send.mode'"
          @reset="resetKey('tools.qq_send.mode')"
        >
          <n-select
            v-model:value="draft['tools.qq_send.mode']"
            :options="qqSendOptions"
            :disabled="locked('tools.qq_send.mode')"
          />
        </SettingField>
        <SettingField
          label="压缩触发比例"
          hint="上下文占用达到窗口比例时自动压缩，取值 (0, 1]。"
          :source="source('agent.context.compress_at_ratio')"
          :locked-by="lockedBy('agent.context.compress_at_ratio')"
          :resettable="canReset('agent.context.compress_at_ratio')"
          :resetting="resettingKey === 'agent.context.compress_at_ratio'"
          @reset="resetKey('agent.context.compress_at_ratio')"
        >
          <n-input-number
            v-model:value="draft['agent.context.compress_at_ratio']"
            :min="0.05"
            :max="1"
            :step="0.05"
            :show-button="false"
            :disabled="locked('agent.context.compress_at_ratio')"
          />
        </SettingField>
        <SettingField
          label="压缩保留条数"
          hint="自动压缩时保留的最近消息条数（≥ 1）。"
          :source="source('agent.context.keep_recent')"
          :locked-by="lockedBy('agent.context.keep_recent')"
          :resettable="canReset('agent.context.keep_recent')"
          :resetting="resettingKey === 'agent.context.keep_recent'"
          @reset="resetKey('agent.context.keep_recent')"
        >
          <n-input-number
            v-model:value="draft['agent.context.keep_recent']"
            :min="1"
            :show-button="false"
            :disabled="locked('agent.context.keep_recent')"
          />
        </SettingField>
        <SettingField
          label="上下文窗口 tokens"
          hint="上下文预算窗口大小（≥ 1）。"
          :source="source('agent.context.window_tokens')"
          :locked-by="lockedBy('agent.context.window_tokens')"
          :resettable="canReset('agent.context.window_tokens')"
          :resetting="resettingKey === 'agent.context.window_tokens'"
          @reset="resetKey('agent.context.window_tokens')"
        >
          <n-input-number
            v-model:value="draft['agent.context.window_tokens']"
            :min="1"
            :show-button="false"
            :disabled="locked('agent.context.window_tokens')"
          />
        </SettingField>
      </div>

      <div class="card">
        <div class="card-title">功能开关</div>
        <SettingField
          label="记忆功能"
          hint="关闭后不再提取与召回记忆数据（recall 工具保留但不可用）。"
          :source="source('memory.enabled')"
          :locked-by="lockedBy('memory.enabled')"
          :resettable="canReset('memory.enabled')"
          :resetting="resettingKey === 'memory.enabled'"
          @reset="resetKey('memory.enabled')"
        >
          <n-switch v-model:value="draft['memory.enabled']" :disabled="locked('memory.enabled')" />
        </SettingField>
        <SettingField
          label="夜间记忆巩固"
          hint="每天按计划把当日对话与笔记整理成日记和关系图谱，开启后立即补跑昨日。"
          :source="source('memory.consolidate.enabled')"
          :locked-by="lockedBy('memory.consolidate.enabled')"
          :resettable="canReset('memory.consolidate.enabled')"
          :resetting="resettingKey === 'memory.consolidate.enabled'"
          @reset="resetKey('memory.consolidate.enabled')"
        >
          <n-switch v-model:value="draft['memory.consolidate.enabled']" :disabled="locked('memory.consolidate.enabled')" />
        </SettingField>
        <SettingField
          label="巩固计划（cron）"
          hint="5 段 cron 表达式（分 时 日 月 周），例如 0 4 * * * 表示每天凌晨 4 点；开启巩固时必填。"
          :source="source('memory.consolidate.schedule')"
          :locked-by="lockedBy('memory.consolidate.schedule')"
          :resettable="canReset('memory.consolidate.schedule')"
          :resetting="resettingKey === 'memory.consolidate.schedule'"
          @reset="resetKey('memory.consolidate.schedule')"
        >
          <n-input
            v-model:value="draft['memory.consolidate.schedule']"
            placeholder="例如 0 4 * * *"
            :disabled="locked('memory.consolidate.schedule')"
          />
        </SettingField>
        <SettingField
          label="媒体解析"
          hint="关闭后不再下载和解析 QQ 附件（图片、语音、文件等）。"
          :source="source('media.enabled')"
          :locked-by="lockedBy('media.enabled')"
          :resettable="canReset('media.enabled')"
          :resetting="resettingKey === 'media.enabled'"
          @reset="resetKey('media.enabled')"
        >
          <n-switch v-model:value="draft['media.enabled']" :disabled="locked('media.enabled')" />
        </SettingField>
      </div>

      <div class="card">
        <div class="card-title">语音合成（TTS）</div>
        <SettingField
          label="开启语音合成"
          hint="默认关闭。开启后注册 tts_send 语音工具，模型可把文字合成为语音发送；提供方需在 config.yaml 的 llm.providers 中配置并兼容 /audio/speech。"
          :source="source('tts.enabled')"
          :locked-by="lockedBy('tts.enabled')"
          :resettable="canReset('tts.enabled')"
          :resetting="resettingKey === 'tts.enabled'"
          @reset="resetKey('tts.enabled')"
        >
          <n-switch v-model:value="draft['tts.enabled']" :disabled="locked('tts.enabled')" />
        </SettingField>
        <SettingField
          label="提供方"
          hint="引用 llm.providers 中的服务名（需兼容 OpenAI /audio/speech 接口）；关闭语音合成时可留空。"
          :source="source('tts.provider')"
          :locked-by="lockedBy('tts.provider')"
          :resettable="canReset('tts.provider')"
          :resetting="resettingKey === 'tts.provider'"
          @reset="resetKey('tts.provider')"
        >
          <n-select
            v-model:value="draft['tts.provider']"
            :options="providerOptions"
            :disabled="locked('tts.provider')"
            clearable
            placeholder="选择提供方（不启用可留空）"
          />
        </SettingField>
        <SettingField
          label="模型"
          hint="语音合成模型名，例如 tts-1、gpt-4o-mini-tts。"
          :source="source('tts.model')"
          :locked-by="lockedBy('tts.model')"
          :resettable="canReset('tts.model')"
          :resetting="resettingKey === 'tts.model'"
          @reset="resetKey('tts.model')"
        >
          <n-input v-model:value="draft['tts.model']" placeholder="例如 tts-1" :disabled="locked('tts.model')" />
        </SettingField>
        <SettingField
          label="音色"
          hint="语音提供方的音色名，例如 alloy、nova、shimmer。"
          :source="source('tts.voice')"
          :locked-by="lockedBy('tts.voice')"
          :resettable="canReset('tts.voice')"
          :resetting="resettingKey === 'tts.voice'"
          @reset="resetKey('tts.voice')"
        >
          <n-input v-model:value="draft['tts.voice']" placeholder="例如 alloy" :disabled="locked('tts.voice')" />
        </SettingField>
        <SettingField
          label="音频格式"
          hint="合成音频的输出格式与文件扩展名。"
          :source="source('tts.format')"
          :locked-by="lockedBy('tts.format')"
          :resettable="canReset('tts.format')"
          :resetting="resettingKey === 'tts.format'"
          @reset="resetKey('tts.format')"
        >
          <n-select v-model:value="draft['tts.format']" :options="formatOptions" :disabled="locked('tts.format')" />
        </SettingField>
        <SettingField
          label="语速"
          hint="语速倍率，范围 0.25–4.0，默认 1.0。"
          :source="source('tts.speed')"
          :locked-by="lockedBy('tts.speed')"
          :resettable="canReset('tts.speed')"
          :resetting="resettingKey === 'tts.speed'"
          @reset="resetKey('tts.speed')"
        >
          <n-input-number
            v-model:value="draft['tts.speed']"
            :min="0.25"
            :max="4"
            :step="0.05"
            :show-button="false"
            :disabled="locked('tts.speed')"
          />
        </SettingField>
        <SettingField
          label="最大字符数"
          hint="单次合成文本的最大字符数（1–2000，默认 500）。"
          :source="source('tts.max_chars')"
          :locked-by="lockedBy('tts.max_chars')"
          :resettable="canReset('tts.max_chars')"
          :resetting="resettingKey === 'tts.max_chars'"
          @reset="resetKey('tts.max_chars')"
        >
          <n-input-number
            v-model:value="draft['tts.max_chars']"
            :min="1"
            :max="2000"
            :show-button="false"
            :disabled="locked('tts.max_chars')"
          />
        </SettingField>
      </div>

      <div class="card">
        <div class="card-title">主动搭话（排期）</div>
        <SettingField
          label="开启主动搭话"
          hint="开启后，排期里的主动搭话任务才会真正询问模型是否开口；仍需通过冷却、静默时段等约束。"
          :source="source('schedule.enabled')"
          :locked-by="lockedBy('schedule.enabled')"
          :resettable="canReset('schedule.enabled')"
          :resetting="resettingKey === 'schedule.enabled'"
          @reset="resetKey('schedule.enabled')"
        >
          <n-switch v-model:value="draft['schedule.enabled']" :disabled="locked('schedule.enabled')" />
        </SettingField>
        <SettingField
          label="触发阈值"
          hint="机会评分达到该阈值（1–100）才会询问模型是否开口；约定默认 85 分。"
          :source="source('schedule.threshold')"
          :locked-by="lockedBy('schedule.threshold')"
          :resettable="canReset('schedule.threshold')"
          :resetting="resettingKey === 'schedule.threshold'"
          @reset="resetKey('schedule.threshold')"
        >
          <n-input-number
            v-model:value="draft['schedule.threshold']"
            :min="1"
            :max="100"
            :show-button="false"
            :disabled="locked('schedule.threshold')"
          />
        </SettingField>
        <SettingField
          label="冷却时间（分钟）"
          hint="两次主动搭话之间的最小间隔（≥ 0，0 表示不限制）。"
          :source="source('schedule.cooldown_minutes')"
          :locked-by="lockedBy('schedule.cooldown_minutes')"
          :resettable="canReset('schedule.cooldown_minutes')"
          :resetting="resettingKey === 'schedule.cooldown_minutes'"
          @reset="resetKey('schedule.cooldown_minutes')"
        >
          <n-input-number
            v-model:value="draft['schedule.cooldown_minutes']"
            :min="0"
            :show-button="false"
            :disabled="locked('schedule.cooldown_minutes')"
          />
        </SettingField>
        <SettingField
          label="每小时上限"
          hint="同一会话每小时最多主动开口次数（≥ 0，0 表示不限制）。"
          :source="source('schedule.hourly_cap')"
          :locked-by="lockedBy('schedule.hourly_cap')"
          :resettable="canReset('schedule.hourly_cap')"
          :resetting="resettingKey === 'schedule.hourly_cap'"
          @reset="resetKey('schedule.hourly_cap')"
        >
          <n-input-number
            v-model:value="draft['schedule.hourly_cap']"
            :min="0"
            :show-button="false"
            :disabled="locked('schedule.hourly_cap')"
          />
        </SettingField>
        <SettingField
          label="静默开始（小时）"
          hint="静默时段起始小时（0–23）；与结束小时相同表示关闭静默时段（默认 1 到 8 点）。"
          :source="source('schedule.quiet_start')"
          :locked-by="lockedBy('schedule.quiet_start')"
          :resettable="canReset('schedule.quiet_start')"
          :resetting="resettingKey === 'schedule.quiet_start'"
          @reset="resetKey('schedule.quiet_start')"
        >
          <n-input-number
            v-model:value="draft['schedule.quiet_start']"
            :min="0"
            :max="23"
            :show-button="false"
            :disabled="locked('schedule.quiet_start')"
          />
        </SettingField>
        <SettingField
          label="静默结束（小时）"
          hint="静默时段结束小时（0–23）；跨零点时表示从开始小时到次日结束小时。"
          :source="source('schedule.quiet_end')"
          :locked-by="lockedBy('schedule.quiet_end')"
          :resettable="canReset('schedule.quiet_end')"
          :resetting="resettingKey === 'schedule.quiet_end'"
          @reset="resetKey('schedule.quiet_end')"
        >
          <n-input-number
            v-model:value="draft['schedule.quiet_end']"
            :min="0"
            :max="23"
            :show-button="false"
            :disabled="locked('schedule.quiet_end')"
          />
        </SettingField>
        <SettingField
          label="晚安保护（分钟）"
          hint="说完晚安后的保护时长（≥ 0），期间不再主动搭话。"
          :source="source('schedule.goodnight_minutes')"
          :locked-by="lockedBy('schedule.goodnight_minutes')"
          :resettable="canReset('schedule.goodnight_minutes')"
          :resetting="resettingKey === 'schedule.goodnight_minutes'"
          @reset="resetKey('schedule.goodnight_minutes')"
        >
          <n-input-number
            v-model:value="draft['schedule.goodnight_minutes']"
            :min="0"
            :show-button="false"
            :disabled="locked('schedule.goodnight_minutes')"
          />
        </SettingField>
      </div>

      <div class="save-bar">
        <span class="muted">{{ dirty ? '有未保存的修改' : '所有修改已保存' }}</span>
        <span class="toolbar-spacer" />
        <n-button size="small" quaternary :disabled="!dirty || saving" @click="discard">放弃修改</n-button>
        <n-button size="small" type="primary" :loading="saving" :disabled="!dirty || saving" @click="save">
          保存更改
        </n-button>
      </div>
    </template>
  </div>
</template>
