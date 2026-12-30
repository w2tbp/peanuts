<script setup lang="ts">
import { computed } from 'vue'
import { NButton, NTag } from 'naive-ui'
import { isLockedBy, sourceLabel } from '../utils/config'

const props = defineProps<{
  label: string
  hint?: string
  source?: string
  lockedBy?: string
  resettable?: boolean
  resetting?: boolean
}>()

const emit = defineEmits<{ (e: 'reset'): void }>()

const locked = computed(() => isLockedBy(props.lockedBy))
const badgeType = computed<'default' | 'info' | 'warning'>(() => {
  if (locked.value) return 'warning'
  return props.source === 'db' ? 'info' : 'default'
})
const badgeText = computed(() => {
  if (locked.value) return `只读 · ${sourceLabel(props.lockedBy)}`
  return sourceLabel(props.source)
})
</script>

<template>
  <div class="field">
    <div class="field-label">
      <span class="field-name">{{ label }}</span>
      <n-tag size="tiny" :bordered="false" :type="badgeType">{{ badgeText }}</n-tag>
      <n-button
        v-if="resettable && !locked"
        size="tiny"
        quaternary
        :loading="resetting"
        @click="emit('reset')"
      >
        恢复默认
      </n-button>
    </div>
    <div class="field-control">
      <slot />
      <div v-if="hint" class="field-hint">{{ hint }}</div>
    </div>
  </div>
</template>
