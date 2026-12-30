<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { NButton, NSpin, NTag } from 'naive-ui'
import { ApiError, apiFetch } from '../api'
import type { ToolView } from '../types'
import { errorText } from '../utils/config'

const tools = ref<ToolView[]>([])
const loading = ref(false)
const error = ref('')

function tierLabel(tier: string): string {
  switch (tier) {
    case 'owner':
      return '主人'
    case 'admin':
      return '管理员'
    case 'member':
      return '成员'
    case 'stranger':
      return '访客'
    default:
      return tier || '—'
  }
}

function tierType(tier: string): 'error' | 'warning' | 'info' | 'default' {
  switch (tier) {
    case 'owner':
      return 'error'
    case 'admin':
      return 'warning'
    case 'member':
      return 'info'
    default:
      return 'default'
  }
}

function scopeLabel(scope: string): string {
  switch (scope) {
    case 'c2c':
      return '私聊'
    case 'group':
      return '群聊'
    case 'both':
      return '私聊+群聊'
    default:
      return scope
  }
}

async function load() {
  loading.value = true
  error.value = ''
  try {
    const res = await apiFetch<{ tools: ToolView[] }>('/api/v1/tools')
    tools.value = res.tools ?? []
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  void load()
})
</script>

<template>
  <div class="page tools-page">
    <div v-if="error" class="warning-item">{{ error }}</div>

    <div class="card">
      <div class="card-title flex-head">
        <span>已注册工具（{{ tools.length }}）</span>
        <span class="toolbar-spacer" />
        <router-link :to="{ name: 'extensions' }">
          <n-button size="tiny" quaternary>管理扩展</n-button>
        </router-link>
        <n-button size="tiny" quaternary :loading="loading" @click="load">刷新</n-button>
      </div>
      <div class="muted" style="margin-bottom: 10px">
        工具由后端按模块与 MCP 扩展注册，此处只读展示名称、来源、说明、最低权限档位与适用场景；扩展工具的权限策略可在「扩展」页调整。
      </div>

      <div v-if="!tools.length && loading" class="center-box">
        <n-spin size="small" />
      </div>
      <div v-else-if="!tools.length" class="muted">当前没有已注册的工具。</div>
      <div v-else class="tool-list">
        <div v-for="t in tools" :key="t.name" class="tool-row">
          <div class="tool-head">
            <span class="tool-name mono">{{ t.name }}</span>
            <n-tag size="tiny" :type="tierType(t.min_tier)" :bordered="false">
              最低档位：{{ tierLabel(t.min_tier) }}
            </n-tag>
            <n-tag v-for="s in t.scopes" :key="s" size="tiny" :bordered="false">{{ scopeLabel(s) }}</n-tag>
            <router-link
              v-if="t.source === 'extension'"
              :to="{ name: 'extensions' }"
              class="tool-source-link"
            >
              <n-tag size="tiny" type="info" :bordered="false">
                扩展{{ t.extension ? ` · ${t.extension}` : '' }}
              </n-tag>
            </router-link>
          </div>
          <div class="tool-desc">{{ t.description || '（无说明）' }}</div>
        </div>
      </div>
    </div>
  </div>
</template>
