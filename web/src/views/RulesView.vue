<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { NButton, NInputNumber, NSelect, NSpin, NSwitch, useMessage } from 'naive-ui'
import { ApiError, apiFetch } from '../api'
import ListInput from '../components/ListInput.vue'
import SettingField from '../components/SettingField.vue'
import type { ConfigView, RulesChannelView, RulesView, SettingValue } from '../types'
import { asBool, asList, asNumber, asString, errorText, getPath, sameValue } from '../utils/config'

interface ChannelField {
  field: string
  label: string
  hint: string
  kind: 'mode' | 'list'
  placeholder?: string
}

const GLOBAL_KEYS = [
  'rules.wake.enabled',
  'rules.wake.strong',
  'rules.wake.weak',
  'rules.wake.excludes',
  'rules.quiet_window.idle_ms',
  'rules.quiet_window.empty_shell_ms',
  'rules.quiet_window.max_wait_ms',
  'rules.quiet_window.max_fragments',
  'rules.sticker_level',
] as const

const NUMERIC_KEYS = new Set<string>([
  'rules.quiet_window.idle_ms',
  'rules.quiet_window.empty_shell_ms',
  'rules.quiet_window.max_wait_ms',
  'rules.quiet_window.max_fragments',
])

const modeOptions = [
  { label: 'open · 公开', value: 'open' },
  { label: 'allowlist · 白名单', value: 'allowlist' },
  { label: 'disabled · 禁用', value: 'disabled' },
]

const stickerOptions = [
  { label: 'off · 关闭', value: 'off' },
  { label: 'quiet · 低', value: 'quiet' },
  { label: 'normal · 普通', value: 'normal' },
  { label: 'active · 活跃', value: 'active' },
]

interface RuleOverrideField {
  field: string
  global: string
  label: string
  hint: string
  kind: 'bool' | 'list' | 'number' | 'sticker'
}

// Per-bot rule overrides: an unset key inherits the global rules value.
const ruleOverrideFields: RuleOverrideField[] = [
  { field: 'rules.wake.enabled', global: 'wake.enabled', label: '启用唤醒词（专属）', hint: '覆盖全局唤醒开关；未设置时继承全局。', kind: 'bool' },
  { field: 'rules.wake.strong', global: 'wake.strong', label: '强唤醒词（专属）', hint: '每行一个；覆盖全局强唤醒词。', kind: 'list' },
  { field: 'rules.wake.weak', global: 'wake.weak', label: '弱唤醒词（专属）', hint: '每行一个；覆盖全局弱唤醒词。', kind: 'list' },
  { field: 'rules.wake.excludes', global: 'wake.excludes', label: '排除词（专属）', hint: '每行一个；覆盖全局排除词。', kind: 'list' },
  { field: 'rules.quiet_window.idle_ms', global: 'quiet_window.idle_ms', label: '空闲等待（专属）', hint: '单位毫秒；覆盖全局安静窗口。', kind: 'number' },
  { field: 'rules.quiet_window.empty_shell_ms', global: 'quiet_window.empty_shell_ms', label: '空壳等待（专属）', hint: '单位毫秒；覆盖全局安静窗口。', kind: 'number' },
  { field: 'rules.quiet_window.max_wait_ms', global: 'quiet_window.max_wait_ms', label: '最长等待（专属）', hint: '单位毫秒；覆盖全局安静窗口。', kind: 'number' },
  { field: 'rules.quiet_window.max_fragments', global: 'quiet_window.max_fragments', label: '最多合并片段（专属）', hint: '覆盖全局消息合并片段数。', kind: 'number' },
  { field: 'rules.sticker_level', global: 'sticker_level', label: '梗图档位（专属）', hint: '覆盖全局梗图积极度。', kind: 'sticker' },
]

const channelFields: ChannelField[] = [
  { field: 'owners', label: '主人（owners）', hint: '每行一个 openid；为空时不会有人拥有 owner 档位。', kind: 'list', placeholder: '每行一个 openid' },
  { field: 'access.c2c_mode', label: '私聊访问模式', hint: 'open 公开 / allowlist 白名单 / disabled 禁用。', kind: 'mode' },
  { field: 'access.c2c_allow', label: '私聊白名单', hint: '每行一个用户 openid。', kind: 'list', placeholder: '每行一个用户 openid' },
  { field: 'access.c2c_deny', label: '私聊黑名单', hint: '每行一个用户 openid；黑名单优先。', kind: 'list', placeholder: '每行一个用户 openid' },
  { field: 'access.group_mode', label: '群聊访问模式', hint: 'open 公开 / allowlist 白名单 / disabled 禁用。', kind: 'mode' },
  { field: 'access.group_allow', label: '群聊白名单', hint: '每行一个群 group_openid。', kind: 'list', placeholder: '每行一个群 openid' },
  { field: 'access.group_deny', label: '群聊黑名单', hint: '每行一个群 group_openid；黑名单优先。', kind: 'list', placeholder: '每行一个群 openid' },
]

const message = useMessage()
const view = ref<RulesView | null>(null)
const draft = ref<Record<string, any>>({})
const orig = ref<Record<string, any>>({})
const loading = ref(false)
const saving = ref(false)
const resettingKey = ref('')
const error = ref('')

function chKey(ch: RulesChannelView, field: string): string {
  return `channels.${ch.id}.${field}`
}

function overrideValue(ch: RulesChannelView, f: RuleOverrideField, globals: Record<string, any>): any {
  const raw = getPath(ch.rules, f.global)
  if (raw === undefined) return globals['rules.' + f.global]
  switch (f.kind) {
    case 'bool': return asBool(raw)
    case 'list': return asList(raw)
    case 'number': return asNumber(raw)
    default: return asString(raw)
  }
}

function isNumericKey(key: string): boolean {
  return NUMERIC_KEYS.has(key) || ruleOverrideFields.some((f) => f.kind === 'number' && key.endsWith('.' + f.field))
}

function draftFrom(v: RulesView): Record<string, any> {
  const d: Record<string, any> = {
    'rules.wake.enabled': asBool(getPath(v.rules, 'wake.enabled')),
    'rules.wake.strong': asList(getPath(v.rules, 'wake.strong')),
    'rules.wake.weak': asList(getPath(v.rules, 'wake.weak')),
    'rules.wake.excludes': asList(getPath(v.rules, 'wake.excludes')),
    'rules.quiet_window.idle_ms': asNumber(getPath(v.rules, 'quiet_window.idle_ms')),
    'rules.quiet_window.empty_shell_ms': asNumber(getPath(v.rules, 'quiet_window.empty_shell_ms')),
    'rules.quiet_window.max_wait_ms': asNumber(getPath(v.rules, 'quiet_window.max_wait_ms')),
    'rules.quiet_window.max_fragments': asNumber(getPath(v.rules, 'quiet_window.max_fragments')),
    'rules.sticker_level': asString(getPath(v.rules, 'sticker_level')),
  }
  for (const ch of v.channels ?? []) {
    const prefix = `channels.${ch.id}.`
    d[prefix + 'owners'] = asList(ch.owners)
    const access = ch.access ?? {}
    d[prefix + 'access.c2c_mode'] = asString(access.c2c_mode)
    d[prefix + 'access.c2c_allow'] = asList(access.c2c_allow)
    d[prefix + 'access.c2c_deny'] = asList(access.c2c_deny)
    d[prefix + 'access.group_mode'] = asString(access.group_mode)
    d[prefix + 'access.group_allow'] = asList(access.group_allow)
    d[prefix + 'access.group_deny'] = asList(access.group_deny)
    for (const f of ruleOverrideFields) d[chKey(ch, f.field)] = overrideValue(ch, f, d)
  }
  return d
}

function cloneDraft(d: Record<string, any>): Record<string, any> {
  const out: Record<string, any> = {}
  for (const [k, v] of Object.entries(d)) out[k] = Array.isArray(v) ? [...v] : v
  return out
}

function applyView(next: RulesView) {
  view.value = next
  const fresh = draftFrom(next)
  draft.value = fresh
  orig.value = cloneDraft(fresh)
}

const allKeys = computed<string[]>(() => {
  const keys: string[] = [...GLOBAL_KEYS]
  for (const ch of view.value?.channels ?? []) {
    for (const f of channelFields) keys.push(chKey(ch, f.field))
    for (const f of ruleOverrideFields) keys.push(chKey(ch, f.field))
  }
  return keys
})

const dirty = computed(() => allKeys.value.some((key) => !sameValue(draft.value[key], orig.value[key])))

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
    applyView(await apiFetch<RulesView>('/api/v1/rules'))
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
  const fresh = draftFrom(view.value as RulesView)
  draft.value = fresh
}

async function save() {
  if (!view.value || saving.value) return
  for (const key of allKeys.value) {
    if (!isNumericKey(key)) continue
    const v = draft.value[key]
    if (v === null || v === undefined || typeof v !== 'number' || !Number.isFinite(v)) {
      message.warning(`请填写有效的数字：${key}`)
      return
    }
  }
  const payload: Record<string, SettingValue> = {}
  for (const key of allKeys.value) {
    const val = draft.value[key]
    if (!sameValue(val, orig.value[key])) payload[key] = val as SettingValue
  }
  if (Object.keys(payload).length === 0) {
    message.info('没有需要保存的修改')
    return
  }
  saving.value = true
  error.value = ''
  try {
    await apiFetch<ConfigView>('/api/v1/settings', {
      method: 'PATCH',
      body: JSON.stringify({ set: payload }),
    })
    applyView(await apiFetch<RulesView>('/api/v1/rules'))
    message.success('规则已保存并即时生效')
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
    await apiFetch<ConfigView>('/api/v1/settings', {
      method: 'PATCH',
      body: JSON.stringify({ unset: [key] }),
    })
    const next = await apiFetch<RulesView>('/api/v1/rules')
    const fresh = draftFrom(next)
    view.value = next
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
  <div class="page rules-page">
    <div v-if="error" class="warning-item">{{ error }}</div>

    <div v-if="!view && loading" class="card center-box">
      <n-spin size="small" />
    </div>

    <template v-if="view">
      <div class="card">
        <div class="card-title">唤醒</div>
        <SettingField
          label="启用唤醒词"
          hint="关闭后只有 @机器人 与命令会触发回复，唤醒词不再触发。"
          :source="source('rules.wake.enabled')"
          :locked-by="lockedBy('rules.wake.enabled')"
          :resettable="canReset('rules.wake.enabled')"
          :resetting="resettingKey === 'rules.wake.enabled'"
          @reset="resetKey('rules.wake.enabled')"
        >
          <n-switch v-model:value="draft['rules.wake.enabled']" :disabled="locked('rules.wake.enabled')" />
        </SettingField>
        <SettingField
          label="强唤醒词"
          hint="每行一个；命中即触发回复。"
          :source="source('rules.wake.strong')"
          :locked-by="lockedBy('rules.wake.strong')"
          :resettable="canReset('rules.wake.strong')"
          :resetting="resettingKey === 'rules.wake.strong'"
          @reset="resetKey('rules.wake.strong')"
        >
          <ListInput
            v-model="draft['rules.wake.strong']"
            :rows="2"
            placeholder="每行一个强唤醒词"
            :disabled="locked('rules.wake.strong')"
          />
        </SettingField>
        <SettingField
          label="弱唤醒词"
          hint="每行一个；命中后会结合上下文决定是否回复。"
          :source="source('rules.wake.weak')"
          :locked-by="lockedBy('rules.wake.weak')"
          :resettable="canReset('rules.wake.weak')"
          :resetting="resettingKey === 'rules.wake.weak'"
          @reset="resetKey('rules.wake.weak')"
        >
          <ListInput
            v-model="draft['rules.wake.weak']"
            :rows="2"
            placeholder="每行一个弱唤醒词"
            :disabled="locked('rules.wake.weak')"
          />
        </SettingField>
        <SettingField
          label="排除词"
          hint="每行一个；消息包含排除词时不触发唤醒。"
          :source="source('rules.wake.excludes')"
          :locked-by="lockedBy('rules.wake.excludes')"
          :resettable="canReset('rules.wake.excludes')"
          :resetting="resettingKey === 'rules.wake.excludes'"
          @reset="resetKey('rules.wake.excludes')"
        >
          <ListInput
            v-model="draft['rules.wake.excludes']"
            :rows="2"
            placeholder="每行一个排除词"
            :disabled="locked('rules.wake.excludes')"
          />
        </SettingField>
      </div>

      <div class="card">
        <div class="card-title">安静窗口与消息合并</div>
        <SettingField
          label="空闲等待（毫秒）"
          hint="收到消息后等待用户继续发送的静默时间。"
          :source="source('rules.quiet_window.idle_ms')"
          :locked-by="lockedBy('rules.quiet_window.idle_ms')"
          :resettable="canReset('rules.quiet_window.idle_ms')"
          :resetting="resettingKey === 'rules.quiet_window.idle_ms'"
          @reset="resetKey('rules.quiet_window.idle_ms')"
        >
          <n-input-number
            v-model:value="draft['rules.quiet_window.idle_ms']"
            :min="0"
            :show-button="false"
            :disabled="locked('rules.quiet_window.idle_ms')"
          />
        </SettingField>
        <SettingField
          label="空壳等待（毫秒）"
          hint="消息只有 @ 或唤醒词等空壳时的等待时间。"
          :source="source('rules.quiet_window.empty_shell_ms')"
          :locked-by="lockedBy('rules.quiet_window.empty_shell_ms')"
          :resettable="canReset('rules.quiet_window.empty_shell_ms')"
          :resetting="resettingKey === 'rules.quiet_window.empty_shell_ms'"
          @reset="resetKey('rules.quiet_window.empty_shell_ms')"
        >
          <n-input-number
            v-model:value="draft['rules.quiet_window.empty_shell_ms']"
            :min="0"
            :show-button="false"
            :disabled="locked('rules.quiet_window.empty_shell_ms')"
          />
        </SettingField>
        <SettingField
          label="最长等待（毫秒）"
          hint="持续刷屏时的最长等待上限；空闲等待启用时必须大于 0。"
          :source="source('rules.quiet_window.max_wait_ms')"
          :locked-by="lockedBy('rules.quiet_window.max_wait_ms')"
          :resettable="canReset('rules.quiet_window.max_wait_ms')"
          :resetting="resettingKey === 'rules.quiet_window.max_wait_ms'"
          @reset="resetKey('rules.quiet_window.max_wait_ms')"
        >
          <n-input-number
            v-model:value="draft['rules.quiet_window.max_wait_ms']"
            :min="0"
            :show-button="false"
            :disabled="locked('rules.quiet_window.max_wait_ms')"
          />
        </SettingField>
        <SettingField
          label="最多合并片段"
          hint="一个批次最多合并的消息条数（≥ 1）。"
          :source="source('rules.quiet_window.max_fragments')"
          :locked-by="lockedBy('rules.quiet_window.max_fragments')"
          :resettable="canReset('rules.quiet_window.max_fragments')"
          :resetting="resettingKey === 'rules.quiet_window.max_fragments'"
          @reset="resetKey('rules.quiet_window.max_fragments')"
        >
          <n-input-number
            v-model:value="draft['rules.quiet_window.max_fragments']"
            :min="1"
            :show-button="false"
            :disabled="locked('rules.quiet_window.max_fragments')"
          />
        </SettingField>
      </div>

      <div class="card">
        <div class="card-title">梗图档位</div>
        <SettingField
          label="梗图积极度"
          hint="off 关闭 / quiet 低 / normal 普通 / active 活跃；立即生效。"
          :source="source('rules.sticker_level')"
          :locked-by="lockedBy('rules.sticker_level')"
          :resettable="canReset('rules.sticker_level')"
          :resetting="resettingKey === 'rules.sticker_level'"
          @reset="resetKey('rules.sticker_level')"
        >
          <n-select
            v-model:value="draft['rules.sticker_level']"
            :options="stickerOptions"
            :disabled="locked('rules.sticker_level')"
          />
        </SettingField>
      </div>

      <div v-for="ch in view.channels" :key="ch.index" class="card">
        <div class="card-title rules-channel-head">
          <span>通道 {{ ch.id }}</span>
          <n-tag size="small" :type="ch.enabled ? 'success' : 'default'" :bordered="false">
            {{ ch.enabled ? '已启用' : '已停用' }}
          </n-tag>
          <span class="muted">channels.{{ ch.id }}</span>
        </div>
        <div v-if="!ch.owners?.length" class="warning-item" style="margin-bottom: 8px">
          当前通道尚未配置主人（owners），不会有人获得 owner 档位。
        </div>
        <SettingField
          v-for="f in channelFields"
          :key="f.field"
          :label="f.label"
          :hint="f.hint"
          :source="source(chKey(ch, f.field))"
          :locked-by="lockedBy(chKey(ch, f.field))"
          :resettable="canReset(chKey(ch, f.field))"
          :resetting="resettingKey === chKey(ch, f.field)"
          @reset="resetKey(chKey(ch, f.field))"
        >
          <n-select
            v-if="f.kind === 'mode'"
            v-model:value="draft[chKey(ch, f.field)]"
            :options="modeOptions"
            :disabled="locked(chKey(ch, f.field))"
          />
          <ListInput
            v-else
            v-model="draft[chKey(ch, f.field)]"
            :rows="2"
            :placeholder="f.placeholder"
            :disabled="locked(chKey(ch, f.field))"
          />
        </SettingField>

        <div class="card-title" style="margin-top: 14px">该机器人专属规则</div>
        <div class="muted" style="margin-bottom: 8px">
          未设置时继承上方全局规则；修改后才写入 <span class="mono">channels.{{ ch.id }}.rules.*</span>，可用每项右侧的「恢复默认」清除覆盖。
        </div>
        <SettingField
          v-for="f in ruleOverrideFields"
          :key="f.field"
          :label="f.label"
          :hint="f.hint"
          :source="source(chKey(ch, f.field))"
          :locked-by="lockedBy(chKey(ch, f.field))"
          :resettable="canReset(chKey(ch, f.field))"
          :resetting="resettingKey === chKey(ch, f.field)"
          @reset="resetKey(chKey(ch, f.field))"
        >
          <n-switch
            v-if="f.kind === 'bool'"
            v-model:value="draft[chKey(ch, f.field)]"
            :disabled="locked(chKey(ch, f.field))"
          />
          <n-select
            v-else-if="f.kind === 'sticker'"
            v-model:value="draft[chKey(ch, f.field)]"
            :options="stickerOptions"
            :disabled="locked(chKey(ch, f.field))"
          />
          <n-input-number
            v-else-if="f.kind === 'number'"
            v-model:value="draft[chKey(ch, f.field)]"
            :min="0"
            :show-button="false"
            :disabled="locked(chKey(ch, f.field))"
          />
          <ListInput
            v-else
            v-model="draft[chKey(ch, f.field)]"
            :rows="2"
            placeholder="每行一个"
            :disabled="locked(chKey(ch, f.field))"
          />
        </SettingField>
      </div>

      <div v-if="!view.channels?.length" class="card muted">当前没有配置任何通道。</div>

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
