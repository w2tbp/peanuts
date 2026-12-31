<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import {
  NButton,
  NInput,
  NModal,
  NSelect,
  NSpin,
  NTag,
  useMessage,
} from 'naive-ui'
import { ApiError, apiFetch } from '../api'
import ListInput from '../components/ListInput.vue'
import SettingField from '../components/SettingField.vue'
import type {
  ConfigView,
  ProviderProbeResult,
  ProviderType,
  ProviderUpdate,
  ProviderView,
  ProvidersResponse,
  SettingValue,
} from '../types'
import { asString, errorText, isLockedBy, sameValue, sourceLabel } from '../utils/config'

interface FormState {
  editing: string
  name: string
  type: ProviderType
  base_url: string
  api_key: string
  models: string[]
  locked: Record<string, string>
  initial: { type: string; base_url: string; models: string[] }
}

const typeOptions: { label: string; value: ProviderType }[] = [
  { label: 'OpenAI 兼容（DeepSeek / OpenAI / vLLM / Ollama）', value: 'openai-compatible' },
  { label: 'Anthropic Messages 兼容', value: 'anthropic-compatible' },
]

const typeLabels: Record<string, string> = {
  'openai-compatible': 'OpenAI 兼容',
  'anthropic-compatible': 'Anthropic 兼容',
}

const message = useMessage()
const providers = ref<ProviderView[]>([])
const config = ref<ConfigView | null>(null)
const loading = ref(false)
const error = ref('')
const busy = ref('')
const probeResults = ref<Record<string, ProviderProbeResult>>({})
const defaultProvider = ref('')
const defaultModel = ref('')
const origProvider = ref('')
const origModel = ref('')
const showForm = ref(false)
const savingForm = ref(false)
const savingDefaults = ref(false)
const formError = ref('')
const form = ref<FormState>(emptyForm())

function emptyForm(): FormState {
  return {
    editing: '',
    name: '',
    type: 'openai-compatible',
    base_url: '',
    api_key: '',
    models: [],
    locked: {},
    initial: { type: 'openai-compatible', base_url: '', models: [] },
  }
}

const defaultDirty = computed(
  () =>
    defaultProvider.value !== origProvider.value ||
    defaultModel.value !== origModel.value,
)

const canSaveDefaults = computed(
  () =>
    (defaultProvider.value !== origProvider.value && !locked('llm.default_provider')) ||
    (defaultModel.value !== origModel.value && !locked('llm.default_model')),
)

const baseURLPlaceholder = computed(() =>
  form.value.type === 'anthropic-compatible'
    ? '例如 https://api.anthropic.com'
    : '例如 https://api.deepseek.com/v1',
)

const providerOptions = computed(() =>
  providers.value
    .slice()
    .sort((a, b) => a.name.localeCompare(b.name))
    .map((p) => ({ label: `${p.name}（${typeLabels[p.type] ?? p.type}）`, value: p.name })),
)

const modelOptions = computed(() => {
  const p = providers.value.find((item) => item.name === defaultProvider.value)
  const models = p?.models ?? []
  const opts = models.map((m) => ({ label: m, value: m }))
  if (defaultModel.value && !opts.some((o) => o.value === defaultModel.value)) {
    opts.unshift({ label: defaultModel.value, value: defaultModel.value })
  }
  return opts
})

function applyConfig(next: ConfigView) {
  config.value = next
  defaultProvider.value = asString(next.config?.llm?.default_provider)
  defaultModel.value = asString(next.config?.llm?.default_model)
  origProvider.value = defaultProvider.value
  origModel.value = defaultModel.value
}

async function reload() {
  loading.value = true
  error.value = ''
  try {
    const [p, c] = await Promise.all([
      apiFetch<ProvidersResponse>('/api/v1/providers'),
      apiFetch<ConfigView>('/api/v1/config'),
    ])
    providers.value = p.providers
    applyConfig(c)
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

function source(key: string): string {
  return config.value?.sources[key] ?? 'default'
}

function lockedBy(key: string): string {
  return config.value?.locked[key] ?? ''
}

function locked(key: string): boolean {
  return isLockedBy(lockedBy(key))
}

function hasLockedField(p: ProviderView): boolean {
  return Object.values(p.locked ?? {}).some((v) => isLockedBy(v))
}

function openCreate() {
  form.value = emptyForm()
  formError.value = ''
  showForm.value = true
}

function openEdit(p: ProviderView) {
  const type = (p.type as ProviderType) || 'openai-compatible'
  const baseURL = p.configured_base_url ?? ''
  const models = [...(p.models ?? [])]
  form.value = {
    editing: p.name,
    name: p.name,
    type,
    base_url: baseURL,
    api_key: '',
    models,
    locked: { ...(p.locked ?? {}) },
    initial: { type, base_url: baseURL, models },
  }
  formError.value = ''
  showForm.value = true
}

async function submitForm() {
  if (savingForm.value) return
  const f = form.value
  const name = f.name.trim()
  if (!f.editing && !name) {
    formError.value = '请填写提供方名称'
    return
  }
  const models = f.models.map((m) => m.trim()).filter(Boolean)
  const payload: ProviderUpdate = {}
  const isLocked = (field: string) => isLockedBy(f.locked[field])

  if (!f.editing || !isLocked('type')) {
    if (!f.editing || f.type !== f.initial.type) payload.type = f.type
  }
  if (!f.editing || !isLocked('base_url')) {
    if (!f.base_url.trim()) {
      formError.value = '请填写 Base URL'
      return
    }
    if (!f.editing || f.base_url.trim() !== f.initial.base_url) payload.base_url = f.base_url.trim()
  }
  if (!f.editing || !isLocked('models')) {
    if (!f.editing || !sameValue(models, f.initial.models)) payload.models = models
  }
  if (!isLocked('api_key') && f.api_key.trim()) payload.api_key = f.api_key.trim()

  if (f.editing && Object.keys(payload).length === 0) {
    message.info('没有需要保存的修改')
    showForm.value = false
    return
  }

  savingForm.value = true
  formError.value = ''
  try {
    const url = f.editing
      ? `/api/v1/providers/${encodeURIComponent(f.editing)}`
      : '/api/v1/providers'
    const method = f.editing ? 'PATCH' : 'POST'
    const body = f.editing ? payload : { name, ...payload }
    await apiFetch<ProviderView>(url, { method, body: JSON.stringify(body) })
    showForm.value = false
    message.success(f.editing ? '提供方已更新并即时生效' : '提供方已添加')
    await reload()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    formError.value = errorText(e)
  } finally {
    savingForm.value = false
  }
}

async function saveDefaults() {
  if (!config.value || savingDefaults.value) return
  const set: Record<string, SettingValue> = {}
  if (defaultProvider.value !== origProvider.value && !locked('llm.default_provider')) {
    set['llm.default_provider'] = defaultProvider.value
  }
  if (defaultModel.value !== origModel.value && !locked('llm.default_model')) {
    set['llm.default_model'] = defaultModel.value
  }
  if (Object.keys(set).length === 0) return
  savingDefaults.value = true
  error.value = ''
  try {
    const next = await apiFetch<ConfigView>('/api/v1/settings', {
      method: 'PATCH',
      body: JSON.stringify({ set }),
    })
    applyConfig(next)
    message.success('默认提供方/模型已保存并即时生效')
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    savingDefaults.value = false
  }
}

async function setDefault(p: ProviderView) {
  if (busy.value) return
  busy.value = p.name
  error.value = ''
  try {
    const set: Record<string, SettingValue> = { 'llm.default_provider': p.name }
    const models = p.models ?? []
    if (models.length && !models.includes(defaultModel.value)) {
      set['llm.default_model'] = models[0]
    }
    const next = await apiFetch<ConfigView>('/api/v1/settings', {
      method: 'PATCH',
      body: JSON.stringify({ set }),
    })
    applyConfig(next)
    message.success(`已切换默认提供方为 ${p.name}`)
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    busy.value = ''
  }
}

async function testProvider(p: ProviderView) {
  if (busy.value) return
  busy.value = 'test:' + p.name
  delete probeResults.value[p.name]
  try {
    const res = await apiFetch<ProviderProbeResult>(
      `/api/v1/providers/${encodeURIComponent(p.name)}/test`,
      { method: 'POST' },
    )
    probeResults.value[p.name] = res
    message.success(res.message || '连接正常')
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    probeResults.value[p.name] = { ok: false, message: errorText(e) }
  } finally {
    busy.value = ''
  }
}

async function removeProvider(p: ProviderView) {
  if (busy.value) return
  if (!window.confirm(`确定删除提供方「${p.name}」？该操作会移除其保存在数据库中的配置。`)) return
  busy.value = 'del:' + p.name
  error.value = ''
  try {
    await apiFetch(`/api/v1/providers/${encodeURIComponent(p.name)}`, { method: 'DELETE' })
    message.success('提供方已删除')
    await reload()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    busy.value = ''
  }
}
</script>

<template>
  <div class="page providers-page">
    <div v-if="error" class="warning-item">{{ error }}</div>

    <div v-if="!providers.length && loading" class="card center-box">
      <n-spin size="small" />
    </div>

    <template v-else>
      <div class="card">
        <div class="card-title">模型提供方</div>
        <p class="muted">
          支持 OpenAI 兼容及 Anthropic Messages 兼容接口。新增或修改后即时生效，无需重启服务；由 config.yaml 或环境变量定义的提供方为只读。
        </p>
        <div class="toolbar">
          <span class="toolbar-spacer" />
          <n-button size="small" type="primary" @click="openCreate">新增提供方</n-button>
        </div>

        <div v-if="!providers.length" class="empty-box muted">暂无模型提供方</div>

        <div v-for="p in providers" :key="p.name" class="provider-card">
          <div class="provider-head">
            <div class="provider-title">
              <strong>{{ p.name }}</strong>
              <n-tag size="tiny" :bordered="false" type="info">{{ typeLabels[p.type] ?? p.type }}</n-tag>
              <n-tag v-if="p.is_default" size="tiny" :bordered="false" type="success">默认</n-tag>
              <n-tag v-if="p.has_api_key" size="tiny" :bordered="false">已配置密钥</n-tag>
              <n-tag v-else size="tiny" :bordered="false" type="warning">未配置密钥</n-tag>
            </div>
            <div class="provider-actions">
              <n-button
                size="tiny"
                secondary
                :disabled="p.is_default"
                :loading="busy === p.name"
                @click="setDefault(p)"
              >
                设为默认
              </n-button>
              <n-button
                size="tiny"
                quaternary
                :loading="busy === 'test:' + p.name"
                @click="testProvider(p)"
              >
                测试连接
              </n-button>
              <n-button size="tiny" quaternary @click="openEdit(p)">编辑</n-button>
              <n-button
                size="tiny"
                quaternary
                type="error"
                :disabled="p.is_default || hasLockedField(p)"
                :loading="busy === 'del:' + p.name"
                @click="removeProvider(p)"
              >
                删除
              </n-button>
            </div>
          </div>
          <div class="provider-meta">
            <div>接口地址：<code>{{ p.base_url || '未配置' }}</code></div>
            <div>模型：{{ p.models?.length ? p.models.join('、') : '未列出' }}</div>
            <div class="muted">
              配置来源：type {{ sourceLabel(p.sources?.type) }} ·
              api_key {{ sourceLabel(p.sources?.api_key) }} ·
              models {{ sourceLabel(p.sources?.models) }}
              <span v-if="hasLockedField(p)">（含只读字段，需修改 config.yaml 或环境变量）</span>
            </div>
            <div
              v-if="probeResults[p.name]"
              :class="probeResults[p.name].ok ? 'probe-ok' : 'warning-item'"
            >
              {{ probeResults[p.name].message }}
            </div>
          </div>
        </div>
      </div>

      <div v-if="config" class="card">
        <div class="card-title">默认模型</div>
        <SettingField
          label="默认提供方"
          hint="会话与调试对话默认使用的提供方。"
          :source="source('llm.default_provider')"
          :locked-by="lockedBy('llm.default_provider')"
        >
          <n-select
            v-model:value="defaultProvider"
            :options="providerOptions"
            :disabled="locked('llm.default_provider')"
            placeholder="选择提供方"
            @update:value="defaultModel = providers.find((p) => p.name === $event)?.models?.[0] ?? defaultModel"
          />
        </SettingField>
        <SettingField
          label="默认模型"
          hint="默认模型名；会话级模型覆盖优先于该设置。"
          :source="source('llm.default_model')"
          :locked-by="lockedBy('llm.default_model')"
        >
          <n-select
            v-model:value="defaultModel"
            :options="modelOptions"
            :disabled="locked('llm.default_model')"
            filterable
            tag
            placeholder="选择或输入模型名"
          />
        </SettingField>
        <div class="toolbar">
          <span class="muted">{{ defaultDirty ? '有未保存的修改' : '已与当前配置一致' }}</span>
          <span class="toolbar-spacer" />
          <n-button
            size="small"
            type="primary"
            :loading="savingDefaults"
            :disabled="!canSaveDefaults"
            @click="saveDefaults"
          >
            保存默认模型
          </n-button>
        </div>
      </div>
    </template>

    <n-modal
      v-model:show="showForm"
      preset="card"
      :title="form.editing ? `编辑提供方：${form.editing}` : '新增模型提供方'"
      style="width: min(680px, 94vw)"
    >
      <div v-if="formError" class="warning-item">{{ formError }}</div>
      <div class="field">
        <div class="field-label"><span class="field-name">名称</span></div>
        <div class="field-control">
          <n-input
            v-model:value="form.name"
            :disabled="Boolean(form.editing)"
            placeholder="例如 openai"
          />
          <div class="field-hint">仅支持字母、数字、下划线和连字符；创建后不可改名。</div>
        </div>
      </div>
      <div class="field">
        <div class="field-label"><span class="field-name">平台 / 协议</span></div>
        <div class="field-control">
          <n-select
            v-model:value="form.type"
            :options="typeOptions"
            :disabled="isLockedBy(form.locked.type)"
          />
        </div>
      </div>
      <div class="field">
        <div class="field-label"><span class="field-name">Base URL</span></div>
        <div class="field-control">
          <n-input
            v-model:value="form.base_url"
            :placeholder="baseURLPlaceholder"
            :disabled="isLockedBy(form.locked.base_url)"
          />
        </div>
      </div>
      <div class="field">
        <div class="field-label"><span class="field-name">API Key</span></div>
        <div class="field-control">
          <n-input
            v-model:value="form.api_key"
            type="password"
            show-password-on="click"
            placeholder="编辑时留空表示保持不变"
            :disabled="isLockedBy(form.locked.api_key)"
          />
        </div>
      </div>
      <div class="field">
        <div class="field-label"><span class="field-name">可用模型</span></div>
        <div class="field-control">
          <ListInput
            v-model="form.models"
            :rows="3"
            placeholder="每行一个模型名，例如 deepseek-chat"
            :disabled="isLockedBy(form.locked.models)"
          />
          <div class="field-hint">例如 DeepSeek：deepseek-chat、deepseek-reasoner。</div>
        </div>
      </div>
      <template #footer>
        <div class="toolbar">
          <span class="toolbar-spacer" />
          <n-button size="small" quaternary @click="showForm = false">取消</n-button>
          <n-button size="small" type="primary" :loading="savingForm" @click="submitForm">
            保存提供方
          </n-button>
        </div>
      </template>
    </n-modal>
  </div>
</template>

<style scoped>
.provider-card {
  border: 1px solid var(--border-color, rgba(127, 127, 127, 0.25));
  border-radius: 10px;
  padding: 12px 14px;
  margin-top: 12px;
}
.provider-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}
.provider-title {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}
.provider-actions {
  display: flex;
  align-items: center;
  gap: 4px;
  flex-wrap: wrap;
}
.provider-meta {
  margin-top: 8px;
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 12px;
}
.provider-meta code {
  word-break: break-all;
}
.probe-ok {
  color: #2a9d5b;
}
.empty-box {
  padding: 24px 0;
  text-align: center;
}
.field {
  margin-bottom: 14px;
}
</style>
