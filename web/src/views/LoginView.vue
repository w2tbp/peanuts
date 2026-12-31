<script setup lang="ts">
import { ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NButton, NInput, useMessage } from 'naive-ui'
import { apiFetch } from '../api'
import type { StatusResponse } from '../types'
import { useAuthStore } from '../stores/auth'
import { useThemeStore } from '../stores/theme'

const route = useRoute()
const router = useRouter()
const message = useMessage()
const auth = useAuthStore()
const theme = useThemeStore()

const token = ref(auth.token)
const loading = ref(false)
const error = ref('')

async function submit() {
  const value = token.value.trim()
  if (!value) {
    error.value = '请输入 admin token'
    return
  }
  loading.value = true
  error.value = ''
  auth.login(value)
  try {
    await apiFetch<StatusResponse>('/api/v1/status')
    message.success('登录成功')
    const redirect =
      typeof route.query.redirect === 'string' && route.query.redirect !== '/login'
        ? route.query.redirect
        : '/'
    await router.replace(redirect)
  } catch (e) {
    auth.logout()
    error.value = e instanceof Error ? e.message : '登录失败'
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <div class="login-wrap">
    <div class="login-theme">
      <n-button size="small" quaternary @click="theme.toggle()">
        {{ theme.isDark ? '浅色模式' : '深色模式' }}
      </n-button>
    </div>
    <div class="login-card">
      <div class="brand" style="padding: 0 0 18px">
        <div class="brand-mark">p</div>
        <div>
          <div class="brand-name">peanuts</div>
          <div class="brand-sub">QQ Bot Console</div>
        </div>
      </div>
      <div class="login-title">管理台登录</div>
      <div class="login-sub">输入管理令牌（admin token）以访问概览、知识库、实时日志与调试对话。</div>
      <n-input
        v-model:value="token"
        type="password"
        show-password-on="click"
        size="large"
        placeholder="admin token"
        :disabled="loading"
        @keyup.enter="submit"
      />
      <div style="margin-top: 14px">
        <n-button type="primary" size="large" block :loading="loading" @click="submit">登录</n-button>
      </div>
      <div v-if="error" class="login-error">{{ error }}</div>
      <div class="login-hint">
        令牌位于数据目录的 <span class="mono">admin.token</span> 文件（首次启动自动生成，权限 0600），也可在配置中通过
        <span class="mono">server.admin_token</span> 指定。令牌仅保存在本机浏览器 localStorage。
      </div>
    </div>
  </div>
</template>
