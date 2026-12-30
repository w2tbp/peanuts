<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { NButton, NInput, NInputNumber, NSelect, NSpin, NSwitch, NTag, useMessage } from 'naive-ui'
import { ApiError, apiFetch } from '../api'
import type {
  ExtensionRequest,
  ExtensionToolPatch,
  ExtensionToolView,
  ExtensionView,
  ExtensionsResponse,
} from '../types'
import { errorText } from '../utils/config'
import { formatTime } from '../utils/format'

interface EnvRow {
  key: string
  value: string
}

interface SchemaProp {
  name: string
  type: string
  title: string
  description: string
  default?: any
  enum?: any[]
  minimum?: number
  maximum?: number
  minLength?: number
  maxLength?: number
  secret: boolean
  required: boolean
}

interface SchemaInfo {
  props: SchemaProp[]
  error: string
}

interface FormState {
  editing: boolean
  originalName: string
  name: string
  description: string
  transport: string
  command: string
  argsText: string
  url: string
  env: EnvRow[]
  schemaText: string
  configValues: Record<string, any>
  enabled: boolean
}

const transportOptions = [
  { label: '本地进程（stdio）', value: 'stdio' },
  { label: 'HTTP（Streamable HTTP）', value: 'http' },
]

const tierOptions = [
  { label: '主人（owner）', value: 'owner' },
  { label: '管理员（admin）', value: 'admin' },
  { label: '成员（member）', value: 'member' },
  { label: '访客（stranger）', value: 'stranger' },
]

const scopeOptions = [
  { label: '私聊+群聊', value: 'both' },
  { label: '仅私聊', value: 'c2c' },
  { label: '仅群聊', value: 'group' },
]

const message = useMessage()

const extensions = ref<ExtensionView[]>([])
const loading = ref(false)
const error = ref('')
const acting = ref('')
const formOpen = ref(false)
const formError = ref('')
const saving = ref(false)

const form = reactive<FormState>(blankFormState())

function blankFormState(): FormState {
  return {
    editing: false,
    originalName: '',
    name: '',
    description: '',
    transport: 'stdio',
    command: '',
    argsText: '',
    url: '',
    env: [],
    schemaText: '',
    configValues: {},
    enabled: true,
  }
}

function parseSchemaText(text: string): SchemaInfo {
  const trimmed = text.trim()
  if (!trimmed) return { props: [], error: '' }
  let raw: any
  try {
    raw = JSON.parse(trimmed)
  } catch (e) {
    return { props: [], error: `配置 schema 不是合法的 JSON：${errorText(e)}` }
  }
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    return { props: [], error: '配置 schema 必须是 JSON 对象' }
  }
  const propsRaw = raw.properties
  if (propsRaw === undefined || propsRaw === null) return { props: [], error: '' }
  if (typeof propsRaw !== 'object' || Array.isArray(propsRaw)) {
    return { props: [], error: '配置 schema 的 properties 必须是对象' }
  }
  const required = Array.isArray(raw.required)
    ? raw.required.filter((item: unknown): item is string => typeof item === 'string')
    : []
  const props: SchemaProp[] = []
  for (const [name, def] of Object.entries(propsRaw as Record<string, any>)) {
    const d = def && typeof def === 'object' ? def : {}
    props.push({
      name,
      type: typeof d.type === 'string' ? d.type : 'string',
      title: typeof d.title === 'string' && d.title ? d.title : name,
      description: typeof d.description === 'string' ? d.description : '',
      default: d.default,
      enum: Array.isArray(d.enum) ? d.enum : undefined,
      minimum: typeof d.minimum === 'number' ? d.minimum : undefined,
      maximum: typeof d.maximum === 'number' ? d.maximum : undefined,
      minLength: typeof d.minLength === 'number' ? d.minLength : undefined,
      maxLength: typeof d.maxLength === 'number' ? d.maxLength : undefined,
      secret: d.secret === true || d.format === 'password' || d.writeOnly === true,
      required: required.includes(name),
    })
  }
  return { props, error: '' }
}

const schemaInfo = computed<SchemaInfo>(() => parseSchemaText(form.schemaText))

watch(schemaInfo, (info) => {
  if (info.error) return
  for (const prop of info.props) {
    if (form.configValues[prop.name] === undefined && prop.default !== undefined && prop.default !== null) {
      form.configValues[prop.name] = prop.default
    }
  }
})

function statusLabel(status: string): string {
  switch (status) {
    case 'ready':
      return '已连接'
    case 'error':
      return '连接失败'
    case 'disabled':
      return '未启用'
    case 'stopped':
      return '已停止'
    case 'connecting':
      return '连接中'
    default:
      return status || '—'
  }
}

function statusType(status: string): 'success' | 'error' | 'default' | 'warning' | 'info' {
  switch (status) {
    case 'ready':
      return 'success'
    case 'error':
      return 'error'
    case 'stopped':
      return 'warning'
    case 'connecting':
      return 'info'
    default:
      return 'default'
  }
}

function transportLabel(transport: string): string {
  if (transport === 'http') return 'HTTP'
  if (transport === 'stdio') return 'stdio'
  return transport || '—'
}

function endpointText(ext: ExtensionView): string {
  if (ext.transport === 'http') return ext.url ?? ''
  const parts = [ext.command ?? '', ...(ext.args ?? [])].filter((s) => s !== '')
  return parts.join(' ')
}

function enumOptions(prop: SchemaProp) {
  return (prop.enum ?? []).map((v) => ({
    label: typeof v === 'string' ? v : JSON.stringify(v),
    value: v,
  }))
}

function toolScopeValue(tool: ExtensionToolView): string {
  const scopes = tool.scopes ?? []
  if (scopes.includes('both') || scopes.length !== 1) return 'both'
  return scopes[0]
}

function toolActingKey(extName: string, toolName: string): string {
  return `${extName}:tool:${toolName}`
}

function replaceExtension(view: ExtensionView) {
  const idx = extensions.value.findIndex((e) => e.name === view.name)
  if (idx >= 0) {
    extensions.value[idx] = view
  } else {
    extensions.value.push(view)
  }
}

async function loadExtensions() {
  loading.value = true
  error.value = ''
  try {
    const res = await apiFetch<ExtensionsResponse>('/api/v1/extensions')
    extensions.value = res.extensions ?? []
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
  } finally {
    loading.value = false
  }
}

function startCreate() {
  Object.assign(form, blankFormState())
  formError.value = ''
  formOpen.value = true
}

function startEdit(ext: ExtensionView) {
  Object.assign(form, {
    editing: true,
    originalName: ext.name,
    name: ext.name,
    description: ext.description ?? '',
    transport: ext.transport === 'http' ? 'http' : 'stdio',
    command: ext.command ?? '',
    argsText: (ext.args ?? []).join('\n'),
    url: ext.url ?? '',
    env: Object.entries(ext.env ?? {}).map(([key, value]) => ({ key, value })),
    schemaText: ext.config_schema ? JSON.stringify(ext.config_schema, null, 2) : '',
    configValues: { ...(ext.config ?? {}) },
    enabled: ext.enabled,
  } satisfies FormState)
  formError.value = ''
  formOpen.value = true
}

function cancelForm() {
  formOpen.value = false
  formError.value = ''
}

function addEnvRow() {
  form.env.push({ key: '', value: '' })
}

function removeEnvRow(index: number) {
  form.env.splice(index, 1)
}

function buildConfigPayload(): Record<string, any> | undefined {
  const byName = new Map(schemaInfo.value.props.map((p) => [p.name, p]))
  const out: Record<string, any> = {}
  for (const [key, val] of Object.entries(form.configValues)) {
    if (val === undefined || val === null) continue
    const prop = byName.get(key)
    if (!prop) {
      if (!form.editing) continue
      if (typeof val === 'string' && val === '') continue
      out[key] = val
      continue
    }
    if (prop.type === 'integer' || prop.type === 'number') {
      const n = typeof val === 'number' ? val : Number(val)
      if (!Number.isFinite(n)) continue
      out[key] = n
    } else if (prop.type === 'boolean') {
      if (typeof val !== 'boolean') continue
      out[key] = val
    } else {
      const s = typeof val === 'string' ? val : String(val)
      if (s === '') continue
      out[key] = s
    }
  }
  return Object.keys(out).length ? out : undefined
}

async function save() {
  if (saving.value) return
  formError.value = ''
  const name = form.name.trim()
  if (!form.editing && !/^[a-z0-9][a-z0-9_-]{0,31}$/.test(name)) {
    formError.value = '扩展名称只能包含小写字母、数字、-、_，以字母或数字开头，长度 1-32'
    return
  }
  if (form.transport === 'stdio' && !form.command.trim()) {
    formError.value = 'stdio 扩展必须填写启动命令'
    return
  }
  if (form.transport === 'http' && !form.url.trim()) {
    formError.value = 'HTTP 扩展必须填写 URL'
    return
  }
  if (schemaInfo.value.error) {
    formError.value = schemaInfo.value.error
    return
  }
  const req: ExtensionRequest = {
    name,
    description: form.description.trim(),
    transport: form.transport,
    enabled: form.enabled,
  }
  if (form.transport === 'stdio') {
    req.command = form.command.trim()
    const args = form.argsText
      .split(/\r?\n/)
      .map((s) => s.trim())
      .filter((s) => s.length > 0)
    if (args.length) req.args = args
    const env: Record<string, string> = {}
    for (const row of form.env) {
      const key = row.key.trim()
      if (!key) continue
      env[key] = row.value
    }
    if (Object.keys(env).length) req.env = env
  } else {
    req.url = form.url.trim()
  }
  if (form.schemaText.trim()) {
    req.config_schema = JSON.parse(form.schemaText) as Record<string, any>
  }
  const cfg = buildConfigPayload()
  if (cfg) req.config = cfg
  saving.value = true
  try {
    const path = form.editing ? `/api/v1/extensions/${encodeURIComponent(form.originalName)}` : '/api/v1/extensions'
    const view = await apiFetch<ExtensionView>(path, {
      method: form.editing ? 'PUT' : 'POST',
      body: JSON.stringify(req),
    })
    replaceExtension(view)
    message.success(form.editing ? '扩展已保存' : '扩展已安装')
    if (view.status === 'error' && view.last_error) {
      message.warning(`已保存，但连接失败：${view.last_error}`)
    }
    formOpen.value = false
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    formError.value = errorText(e)
    message.error(formError.value)
  } finally {
    saving.value = false
  }
}

async function runAction(ext: ExtensionView, action: 'enable' | 'disable' | 'reload') {
  if (acting.value) return
  acting.value = `${ext.name}:${action}`
  error.value = ''
  try {
    const view = await apiFetch<ExtensionView>(
      `/api/v1/extensions/${encodeURIComponent(ext.name)}/${action}`,
      { method: 'POST' },
    )
    replaceExtension(view)
    if (action === 'enable') message.success('扩展已启用')
    else if (action === 'disable') message.success('扩展已停用')
    else message.success('扩展已重载')
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
    await loadExtensions()
  } finally {
    acting.value = ''
  }
}

async function removeExtension(ext: ExtensionView) {
  if (acting.value) return
  if (!window.confirm(`确定卸载扩展「${ext.name}」？其工具会立即从注册表中移除。`)) return
  acting.value = `${ext.name}:uninstall`
  error.value = ''
  try {
    await apiFetch<{ ok: boolean; name: string }>(`/api/v1/extensions/${encodeURIComponent(ext.name)}`, {
      method: 'DELETE',
    })
    extensions.value = extensions.value.filter((e) => e.name !== ext.name)
    if (formOpen.value && form.originalName === ext.name) cancelForm()
    message.success('扩展已卸载')
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
    await loadExtensions()
  } finally {
    acting.value = ''
  }
}

async function patchTool(ext: ExtensionView, tool: ExtensionToolView, patch: ExtensionToolPatch) {
  if (acting.value) return
  acting.value = toolActingKey(ext.name, tool.name)
  error.value = ''
  try {
    const view = await apiFetch<ExtensionView>(`/api/v1/tools/${encodeURIComponent(tool.name)}`, {
      method: 'PUT',
      body: JSON.stringify(patch),
    })
    replaceExtension(view)
    message.success(`已更新工具 ${tool.name} 的策略`)
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
    await loadExtensions()
  } finally {
    acting.value = ''
  }
}

function setToolEnabled(ext: ExtensionView, tool: ExtensionToolView, value: boolean) {
  void patchTool(ext, tool, { enabled: value })
}

function setToolTier(ext: ExtensionView, tool: ExtensionToolView, value: string) {
  if (value) void patchTool(ext, tool, { min_tier: value })
}

function setToolScope(ext: ExtensionView, tool: ExtensionToolView, value: string) {
  if (value) void patchTool(ext, tool, { scopes: [value] })
}

onMounted(() => {
  void loadExtensions()
})
</script>

<template>
  <div class="page extensions-page">
    <div v-if="error" class="warning-item">{{ error }}</div>

    <div class="card">
      <div class="card-head">
        <div class="card-title">MCP 扩展（{{ extensions.length }}）</div>
        <div class="media-actions">
          <n-button size="small" secondary :loading="loading" @click="loadExtensions">刷新</n-button>
          <n-button v-if="!formOpen" size="small" type="primary" @click="startCreate">安装扩展</n-button>
        </div>
      </div>
      <div class="muted ext-intro">
        通过 MCP（Model Context Protocol）接入外部工具：支持本地 stdio 子进程与 Streamable HTTP 服务。扩展工具统一以
        mcp_&lt;扩展&gt;_&lt;工具&gt; 命名，默认仅主人可用，可在下方逐个调整最低档位与适用场景。
      </div>

      <div v-if="formOpen" class="ext-form">
        <div class="ext-form-title">{{ form.editing ? `编辑扩展：${form.originalName}` : '安装扩展' }}</div>
        <div class="upload-grid">
          <div class="upload-field">
            <div class="field-label">名称</div>
            <n-input
              v-model:value="form.name"
              size="small"
              :disabled="form.editing"
              placeholder="小写字母、数字、-、_，例如 weather"
            />
          </div>
          <div class="upload-field">
            <div class="field-label">传输方式</div>
            <n-select v-model:value="form.transport" size="small" :options="transportOptions" />
          </div>
          <div class="upload-field">
            <div class="field-label">启用</div>
            <div class="ext-switch-row">
              <n-switch v-model:value="form.enabled" />
              <span class="muted">{{ form.enabled ? '保存后立即连接并发现工具' : '仅保存，稍后手动启用' }}</span>
            </div>
          </div>
        </div>

        <div class="upload-grid ext-form-row">
          <div class="upload-field ext-span-all">
            <div class="field-label">说明（可选）</div>
            <n-input v-model:value="form.description" size="small" placeholder="这个扩展能做什么" />
          </div>
        </div>

        <template v-if="form.transport === 'stdio'">
          <div class="upload-grid ext-form-row">
            <div class="upload-field">
              <div class="field-label">启动命令</div>
              <n-input v-model:value="form.command" size="small" placeholder="例如 npx" />
            </div>
            <div class="upload-field">
              <div class="field-label">启动参数（每行一个）</div>
              <n-input
                v-model:value="form.argsText"
                size="small"
                type="textarea"
                :autosize="{ minRows: 2, maxRows: 6 }"
                placeholder="每行一个参数，例如&#10;-y&#10;@modelcontextprotocol/server-filesystem"
              />
            </div>
          </div>

          <div class="ext-form-row">
            <div class="field-label">环境变量（可选）</div>
            <div class="muted ext-hint">
              值支持 ${配置项名} 占位符引用下方配置。已保存的非空值会显示为 ****，保持不变即可；新增或修改时直接填写明文。
            </div>
            <div v-if="form.env.length" class="ext-env-list">
              <div v-for="(row, idx) in form.env" :key="idx" class="ext-env-row">
                <n-input v-model:value="row.key" size="small" placeholder="变量名，例如 API_KEY" class="ext-env-key" />
                <n-input v-model:value="row.value" size="small" placeholder="变量值" class="ext-env-val" />
                <n-button size="tiny" secondary type="error" @click="removeEnvRow(idx)">移除</n-button>
              </div>
            </div>
            <div class="ext-env-add">
              <n-button size="tiny" secondary @click="addEnvRow">添加环境变量</n-button>
            </div>
          </div>
        </template>

        <div v-else class="upload-grid ext-form-row">
          <div class="upload-field ext-span-all">
            <div class="field-label">服务地址（URL）</div>
            <n-input
              v-model:value="form.url"
              size="small"
              placeholder="https://example.com/mcp"
            />
          </div>
        </div>

        <div class="ext-form-row">
          <div class="field-label">配置 Schema（JSON Schema 子集，可选）</div>
          <div class="muted ext-hint">
            定义扩展需要的配置项，支持 properties 下的 string / integer / number / boolean，可带 title、description、default、enum、minimum、maximum、secret、format=password、writeOnly。
          </div>
          <n-input
            v-model:value="form.schemaText"
            size="small"
            type="textarea"
            class="mono ext-schema-input"
            :autosize="{ minRows: 3, maxRows: 10 }"
            placeholder='{"type":"object","properties":{"api_key":{"type":"string","title":"API 密钥","secret":true}}}'
          />
          <div v-if="schemaInfo.error" class="warning-item ext-schema-error">{{ schemaInfo.error }}</div>
        </div>

        <div v-if="schemaInfo.props.length" class="ext-form-row">
          <div class="field-label">扩展配置项</div>
          <div class="upload-grid">
            <div v-for="prop in schemaInfo.props" :key="prop.name" class="upload-field">
              <div class="field-label">
                {{ prop.title }}
                <span v-if="prop.required" class="ext-required">*</span>
                <span v-if="prop.secret" class="ext-secret-tag">密钥</span>
              </div>
              <n-select
                v-if="prop.enum && prop.enum.length"
                v-model:value="form.configValues[prop.name]"
                size="small"
                :options="enumOptions(prop)"
                :placeholder="prop.required ? '请选择' : '可选'"
                clearable
              />
              <n-switch
                v-else-if="prop.type === 'boolean'"
                :value="form.configValues[prop.name] === true"
                @update:value="(v: boolean) => (form.configValues[prop.name] = v)"
              />
              <n-input-number
                v-else-if="prop.type === 'integer' || prop.type === 'number'"
                v-model:value="form.configValues[prop.name]"
                size="small"
                :precision="prop.type === 'integer' ? 0 : undefined"
                :min="prop.minimum"
                :max="prop.maximum"
                :show-button="false"
                clearable
                style="width: 100%"
                :placeholder="prop.required ? '必填' : '可选'"
              />
              <n-input
                v-else-if="prop.secret"
                v-model:value="form.configValues[prop.name]"
                size="small"
                type="password"
                show-password-on="click"
                :placeholder="form.editing ? '留空或保持 **** 则沿用已保存的值' : '请输入'"
                clearable
              />
              <n-input
                v-else
                v-model:value="form.configValues[prop.name]"
                size="small"
                :maxlength="prop.maxLength"
                :placeholder="prop.required ? '必填' : '可选'"
                clearable
              />
              <div v-if="prop.description" class="muted ext-field-desc">{{ prop.description }}</div>
            </div>
          </div>
        </div>

        <div class="muted ext-hint ext-form-row">
          提示：stdio 扩展的启动参数、环境变量值以及 HTTP 地址中都可以使用 ${配置项名} 引用上方配置项。
        </div>

        <div v-if="formError" class="warning-item ext-form-error">{{ formError }}</div>
        <div class="ext-form-actions">
          <n-button size="small" type="primary" :loading="saving" @click="save">
            {{ form.editing ? '保存扩展' : '安装扩展' }}
          </n-button>
          <n-button size="small" secondary :disabled="saving" @click="cancelForm">取消</n-button>
        </div>
      </div>

      <div v-if="!extensions.length && loading" class="center-box">
        <n-spin size="small" />
      </div>
      <div v-else-if="!extensions.length" class="muted empty-hint">
        还没有安装扩展。点击右上角「安装扩展」，可接入本地 stdio MCP 服务或远程 Streamable HTTP MCP 服务。
      </div>
      <div v-else class="ext-list">
        <div v-for="ext in extensions" :key="ext.name" class="ext-item">
          <div class="ext-item-top">
            <div class="ext-item-title">
              <span class="ext-name">{{ ext.name }}</span>
              <n-tag size="tiny" :type="statusType(ext.status)" :bordered="false">
                {{ statusLabel(ext.status) }}
              </n-tag>
              <n-tag size="tiny" :bordered="false">{{ transportLabel(ext.transport) }}</n-tag>
              <n-tag v-if="!ext.enabled" size="tiny" :bordered="false">已停用</n-tag>
            </div>
            <div class="ext-actions">
              <n-button
                v-if="ext.enabled"
                size="tiny"
                secondary
                :loading="acting === `${ext.name}:disable`"
                :disabled="Boolean(acting) && acting !== `${ext.name}:disable`"
                @click="runAction(ext, 'disable')"
              >
                停用
              </n-button>
              <n-button
                v-else
                size="tiny"
                type="primary"
                :loading="acting === `${ext.name}:enable`"
                :disabled="Boolean(acting) && acting !== `${ext.name}:enable`"
                @click="runAction(ext, 'enable')"
              >
                启用
              </n-button>
              <n-button
                v-if="ext.enabled"
                size="tiny"
                secondary
                :loading="acting === `${ext.name}:reload`"
                :disabled="Boolean(acting) && acting !== `${ext.name}:reload`"
                @click="runAction(ext, 'reload')"
              >
                重载
              </n-button>
              <n-button size="tiny" secondary :disabled="Boolean(acting)" @click="startEdit(ext)">编辑</n-button>
              <n-button
                size="tiny"
                secondary
                type="error"
                :loading="acting === `${ext.name}:uninstall`"
                :disabled="Boolean(acting) && acting !== `${ext.name}:uninstall`"
                @click="removeExtension(ext)"
              >
                卸载
              </n-button>
            </div>
          </div>

          <div v-if="ext.description" class="ext-desc">{{ ext.description }}</div>
          <div v-if="endpointText(ext)" class="ext-endpoint mono">{{ endpointText(ext) }}</div>
          <div v-if="ext.last_error" class="ext-error">最近错误：{{ ext.last_error }}</div>

          <div class="ext-tools">
            <div class="ext-tools-title">扩展工具（{{ ext.tools.length }}）</div>
            <div v-if="ext.tools.length" class="ext-tools-list">
              <div v-for="t in ext.tools" :key="t.name" class="ext-tool">
                <div class="ext-tool-head">
                  <span class="tool-name mono">{{ t.name }}</span>
                  <n-tag v-if="t.configured" size="tiny" type="warning" :bordered="false">已自定义</n-tag>
                </div>
                <div v-if="t.description" class="tool-desc">{{ t.description }}</div>
                <div class="ext-tool-controls">
                  <label class="ext-tool-control">
                    <span>最低档位</span>
                    <n-select
                      class="ext-select"
                      size="tiny"
                      :value="t.min_tier"
                      :options="tierOptions"
                      :disabled="Boolean(acting)"
                      @update:value="(v: string) => setToolTier(ext, t, v)"
                    />
                  </label>
                  <label class="ext-tool-control">
                    <span>适用场景</span>
                    <n-select
                      class="ext-select"
                      size="tiny"
                      :value="toolScopeValue(t)"
                      :options="scopeOptions"
                      :disabled="Boolean(acting)"
                      @update:value="(v: string) => setToolScope(ext, t, v)"
                    />
                  </label>
                  <label class="ext-tool-control">
                    <span>启用</span>
                    <n-switch
                      size="small"
                      :value="t.enabled"
                      :loading="acting === toolActingKey(ext.name, t.name)"
                      :disabled="Boolean(acting) && acting !== toolActingKey(ext.name, t.name)"
                      @update:value="(v: boolean) => setToolEnabled(ext, t, v)"
                    />
                  </label>
                </div>
              </div>
            </div>
            <div v-else class="muted ext-tools-empty">
              <template v-if="!ext.enabled || ext.status === 'disabled'">启用并连接后才会发现工具。</template>
              <template v-else-if="ext.status === 'stopped'">服务尚未启动连接，启动后会恢复工具。</template>
              <template v-else-if="ext.status === 'error'">连接失败，暂无可用工具。</template>
              <template v-else-if="ext.status === 'connecting'">正在连接并发现工具…</template>
              <template v-else>该扩展未提供工具。</template>
            </div>
          </div>

          <div class="muted ext-times">
            更新于 {{ formatTime(ext.updated_at) }} · 创建于 {{ formatTime(ext.created_at) }}
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
