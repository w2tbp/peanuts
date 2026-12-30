<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { NButton, NSpin, NTag, useMessage } from 'naive-ui'
import { ApiError, apiFetch, apiFetchBlob } from '../api'
import type { BackupInfo, BackupsResponse, BackupRestoreResult } from '../types'
import { errorText } from '../utils/config'
import { formatBytes, formatTime } from '../utils/format'

const message = useMessage()

const backups = ref<BackupInfo[]>([])
const loading = ref(false)
const creating = ref(false)
const uploading = ref(false)
const acting = ref('')
const error = ref('')
const restoreResult = ref<BackupRestoreResult | null>(null)
const uploadInput = ref<HTMLInputElement | null>(null)
const uploadFile = ref<File | null>(null)

async function loadBackups() {
  loading.value = true
  error.value = ''
  try {
    const res = await apiFetch<BackupsResponse>('/api/v1/backups')
    backups.value = res.backups ?? []
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
  } finally {
    loading.value = false
  }
}

async function createBackup() {
  if (creating.value || acting.value) return
  creating.value = true
  error.value = ''
  try {
    const info = await apiFetch<BackupInfo>('/api/v1/backups', { method: 'POST' })
    message.success(`已创建备份 ${info.name}`)
    await loadBackups()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    creating.value = false
  }
}

async function downloadBackup(b: BackupInfo) {
  if (acting.value) return
  acting.value = `${b.name}:download`
  error.value = ''
  try {
    const blob = await apiFetchBlob(`/api/v1/backups/${encodeURIComponent(b.name)}/download`)
    const url = URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.href = url
    link.download = b.name
    document.body.appendChild(link)
    link.click()
    link.remove()
    window.setTimeout(() => URL.revokeObjectURL(url), 1000)
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    acting.value = ''
  }
}

function applyRestoreResult(res: BackupRestoreResult, successText: string) {
  restoreResult.value = res
  message.success(successText)
  void loadBackups()
}

async function restoreFromList(b: BackupInfo) {
  if (acting.value || uploading.value) return
  const ok = window.confirm(
    `确定恢复到备份 ${b.name}？\n\n当前数据库、配置、人格与梗图将被覆盖（会先自动创建一份恢复前备份）。恢复完成后需要重启 peanuts 服务才能完全生效。`,
  )
  if (!ok) return
  acting.value = `${b.name}:restore`
  error.value = ''
  try {
    const res = await apiFetch<BackupRestoreResult>(`/api/v1/backups/${encodeURIComponent(b.name)}/restore`, {
      method: 'POST',
    })
    applyRestoreResult(res, '恢复完成，请重启 peanuts 服务')
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    acting.value = ''
  }
}

function onUploadChange(e: Event) {
  const input = e.target as HTMLInputElement
  uploadFile.value = input.files && input.files[0] ? input.files[0] : null
}

async function restoreUpload() {
  if (uploading.value || acting.value) return
  const file = uploadFile.value
  if (!file) {
    message.warning('请先选择备份 zip 文件')
    return
  }
  const ok = window.confirm(
    `确定用上传文件 ${file.name} 恢复？\n\n当前数据库、配置、人格与梗图将被覆盖（会先自动创建一份恢复前备份）。恢复完成后需要重启 peanuts 服务才能完全生效。`,
  )
  if (!ok) return
  uploading.value = true
  error.value = ''
  try {
    const res = await apiFetch<BackupRestoreResult>('/api/v1/backups/restore', {
      method: 'POST',
      body: file,
    })
    uploadFile.value = null
    if (uploadInput.value) uploadInput.value.value = ''
    applyRestoreResult(res, '上传恢复完成，请重启 peanuts 服务')
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    uploading.value = false
  }
}

async function deleteBackup(b: BackupInfo) {
  if (acting.value) return
  if (!window.confirm(`确定删除备份 ${b.name}？删除后无法恢复。`)) return
  acting.value = `${b.name}:delete`
  error.value = ''
  try {
    await apiFetch<{ ok: boolean }>(`/api/v1/backups/${encodeURIComponent(b.name)}`, { method: 'DELETE' })
    message.success('备份已删除')
    await loadBackups()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return
    error.value = errorText(e)
    message.error(error.value)
  } finally {
    acting.value = ''
  }
}

onMounted(() => {
  void loadBackups()
})
</script>

<template>
  <div class="page backups-page">
    <div v-if="error" class="warning-item">{{ error }}</div>

    <div class="card">
      <div class="card-head">
        <div class="card-title">一键备份</div>
        <div class="media-actions">
          <n-button size="small" secondary :loading="loading" @click="loadBackups">刷新</n-button>
          <n-button
            size="small"
            type="primary"
            :loading="creating"
            :disabled="Boolean(acting) || uploading"
            @click="createBackup"
          >
            立即备份
          </n-button>
        </div>
      </div>
      <div class="muted backups-intro">
        备份包含 SQLite 数据库一致性快照（VACUUM INTO）、config.yaml、人格目录（persona/）与梗图库（stickers/），打包为 zip 存放在 data/backups。
        媒体缓存、日志与 admin token 不会进入备份。
      </div>
      <div class="muted backups-intro">
        备份 zip 内含完整对话记录与人格设定，请妥善保管下载的文件。恢复会覆盖当前数据库、配置、人格与梗图，并自动先创建一份恢复前（pre-restore）备份。
      </div>
    </div>

    <div class="card">
      <div class="card-title">从备份恢复</div>
      <div class="backups-upload-row">
        <div class="upload-field">
          <div class="field-label">选择本地备份 zip</div>
          <input
            ref="uploadInput"
            class="file-input"
            type="file"
            accept=".zip,application/zip"
            @change="onUploadChange"
          />
        </div>
        <div class="upload-field backups-upload-submit">
          <n-button
            type="primary"
            size="small"
            :loading="uploading"
            :disabled="!uploadFile || Boolean(acting) || creating"
            @click="restoreUpload"
          >
            上传并恢复
          </n-button>
        </div>
      </div>
      <div class="muted upload-hint">
        上传后会先校验备份清单、数据库可打开性与归档路径安全性，并在覆盖前自动备份当前数据；校验失败不会改动任何现有数据。
      </div>

      <div v-if="restoreResult" class="backups-result">
        <div class="backups-result-title">
          最近一次恢复（{{ formatTime(restoreResult.restored_at) }}）
          <n-tag v-if="restoreResult.restart_required" size="tiny" type="warning" :bordered="false">需重启服务</n-tag>
        </div>
        <div>{{ restoreResult.message }}</div>
        <div class="muted backups-result-meta">
          来源：{{ restoreResult.source }} · 文件 {{ restoreResult.files }} 个 · 数据库 {{ formatBytes(restoreResult.database_bytes) }}
          <template v-if="restoreResult.pre_restore_backup"> · 恢复前备份：{{ restoreResult.pre_restore_backup }}</template>
        </div>
      </div>
    </div>

    <div class="card">
      <div class="card-head">
        <div class="card-title">已有备份（{{ backups.length }}）</div>
        <n-button size="small" secondary :loading="loading" @click="loadBackups">刷新</n-button>
      </div>
      <div v-if="!backups.length && loading" class="center-box">
        <n-spin size="small" />
      </div>
      <div v-else-if="!backups.length" class="muted empty-hint">
        还没有备份，点击上方「立即备份」创建第一份。
      </div>
      <div v-else class="backups-list">
        <div v-for="b in backups" :key="b.name" class="backups-item">
          <div class="backups-item-top">
            <div class="backups-info">
              <div class="backups-name">
                <span>{{ b.name }}</span>
                <n-tag
                  v-if="restoreResult && b.name === restoreResult.pre_restore_backup"
                  size="tiny"
                  type="warning"
                  :bordered="false"
                >
                  恢复前自动备份
                </n-tag>
              </div>
              <div class="backups-meta muted">
                {{ formatTime(b.created_at) }} · {{ formatBytes(b.size) }}
                <template v-if="b.database_bytes"> · 数据库 {{ formatBytes(b.database_bytes) }}</template>
                <template v-if="b.files"> · {{ b.files }} 个文件</template>
                <template v-if="b.app_version"> · v{{ b.app_version }}</template>
              </div>
            </div>
            <div class="backups-actions">
              <n-button
                size="tiny"
                secondary
                :loading="acting === `${b.name}:download`"
                :disabled="Boolean(acting) || uploading"
                @click="downloadBackup(b)"
              >
                下载
              </n-button>
              <n-button
                size="tiny"
                type="primary"
                :loading="acting === `${b.name}:restore`"
                :disabled="Boolean(acting) || uploading || creating"
                @click="restoreFromList(b)"
              >
                恢复
              </n-button>
              <n-button
                size="tiny"
                secondary
                type="error"
                :loading="acting === `${b.name}:delete`"
                :disabled="Boolean(acting) || uploading"
                @click="deleteBackup(b)"
              >
                删除
              </n-button>
            </div>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
