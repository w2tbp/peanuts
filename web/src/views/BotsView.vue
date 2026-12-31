<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { NButton, NInput, NSpin, NTag, useMessage } from 'naive-ui'
import { ApiError } from '../api'
import { useBotsStore } from '../stores/bots'
import { errorText } from '../utils/config'
import { formatTime } from '../utils/format'

const message = useMessage()
const router = useRouter()
const bots = useBotsStore()
const newID = ref('')
const creating = ref(false)
const deleting = ref('')
const pageError = ref('')

function stateLabel(state: string): string {
  const labels: Record<string, string> = {
    connected: '已连接', connecting: '连接中', reconnecting: '重连中',
    disconnected: '已断开', unbound: '未绑定', disabled: '未启用', stopped: '未启动',
  }
  return labels[state] ?? state
}

function stateType(state: string): 'success' | 'warning' | 'error' | 'default' {
  if (state === 'connected') return 'success'
  if (['disconnected'].includes(state)) return 'error'
  if (['connecting', 'reconnecting', 'unbound', 'stopped'].includes(state)) return 'warning'
  return 'default'
}

async function reload() {
  pageError.value = ''
  try {
    await bots.load()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    pageError.value = errorText(e)
  }
}

async function create() {
  const id = newID.value.trim()
  if (!id) {
    message.warning('请输入机器人 ID')
    return
  }
  if (!/^[A-Za-z0-9_-]+$/.test(id) || /^\d+$/.test(id)) {
    message.warning('机器人 ID 只能包含字母、数字、- 或 _，且不能为纯数字')
    return
  }
  creating.value = true
  pageError.value = ''
  try {
    await bots.create(id)
    newID.value = ''
    message.success(`机器人 ${id} 已创建，请到接入页扫码绑定`)
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    pageError.value = errorText(e)
    message.error(pageError.value)
  } finally {
    creating.value = false
  }
}

async function remove(id: string) {
  if (!window.confirm(`删除机器人 ${id} 会移除其凭据和动态配置、停止通道；人格文件与记忆数据会保留，重新添加同名 ID 可恢复。确定继续？`)) return
  deleting.value = id
  pageError.value = ''
  try {
    await bots.remove(id)
    message.success(`机器人 ${id} 已删除`)
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    pageError.value = errorText(e)
    message.error(pageError.value)
  } finally {
    deleting.value = ''
  }
}

function open(id: string, name: 'bind' | 'persona' | 'rules') {
  bots.select(id)
  void router.push({ name })
}

onMounted(() => { void reload() })
</script>

<template>
  <div class="page">
    <div v-if="pageError" class="warning-item">{{ pageError }}</div>

    <div class="card">
      <div class="card-title flex-head">
        <span>机器人管理</span>
        <span class="toolbar-spacer" />
        <n-button size="tiny" quaternary :loading="bots.loading" @click="reload">刷新</n-button>
      </div>
      <div class="muted" style="margin-bottom: 12px">
        每个机器人有独立的凭据、主人/访问控制、人格文件（<span class="mono">data/bots/&lt;id&gt;/persona</span>）、会话与记忆数据。
        由 <span class="mono">config.yaml</span> 定义的通道只读，不能在这里删除。
      </div>
      <div class="toolbar">
        <n-input v-model:value="newID" placeholder="新机器人 ID，如 qq-second" style="max-width: 260px" @keyup.enter="create" />
        <n-button size="small" type="primary" :loading="creating" @click="create">新增机器人</n-button>
      </div>

      <div v-if="!bots.bots.length && bots.loading" class="center-box"><n-spin size="small" /></div>
      <div v-else-if="!bots.bots.length" class="muted">暂无机器人，请先新增。</div>
      <div v-else class="channel-admin-list" style="margin-top: 12px">
        <div v-for="ch in bots.bots" :key="ch.id" class="channel-admin">
          <div class="rules-channel-head">
            <span class="channel-id">{{ ch.id }}</span>
            <n-tag size="tiny" :type="stateType(ch.state)" :bordered="false">{{ stateLabel(ch.state) }}</n-tag>
            <n-tag v-if="ch.bound" size="tiny" type="success" :bordered="false">已绑定</n-tag>
            <n-tag v-else size="tiny" type="warning" :bordered="false">未绑定</n-tag>
            <n-tag v-if="ch.deletable" size="tiny" :bordered="false">管理台创建</n-tag>
            <n-tag v-else size="tiny" :bordered="false">config.yaml</n-tag>
            <span v-if="bots.selectedId === ch.id" class="muted">当前选中</span>
          </div>
          <div v-if="ch.last_error" class="channel-error">{{ ch.last_error }}</div>
          <div class="muted channel-admin-times">
            动态配置键 <span class="mono">channels.{{ ch.id }}.*</span>
            <template v-if="ch.since"> · 状态始于 {{ formatTime(ch.since) }}</template>
          </div>
          <div class="channel-admin-actions">
            <n-button size="tiny" quaternary @click="open(ch.id, 'bind')">扫码绑定/通道配置</n-button>
            <n-button size="tiny" quaternary @click="open(ch.id, 'persona')">人格文件</n-button>
            <n-button size="tiny" quaternary @click="open(ch.id, 'rules')">规则与白名单</n-button>
            <span class="toolbar-spacer" />
            <n-button
              v-if="ch.deletable"
              size="tiny"
              type="error"
              ghost
              :loading="deleting === ch.id"
              @click="remove(ch.id)"
            >
              删除
            </n-button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
