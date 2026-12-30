<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { NInput } from 'naive-ui'

const props = withDefaults(
  defineProps<{
    modelValue: string[]
    placeholder?: string
    disabled?: boolean
    rows?: number
  }>(),
  { rows: 2 },
)

const emit = defineEmits<{ (e: 'update:modelValue', v: string[]): void }>()

const raw = ref(props.modelValue.join('\n'))
let lastEmitted = ''

watch(
  () => props.modelValue,
  (v) => {
    const joined = v.join('\n')
    if (joined !== lastEmitted) {
      raw.value = joined
      lastEmitted = joined
    }
  },
)

function parse(text: string): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const line of text.split(/\r?\n/)) {
    const item = line.trim()
    if (item && !seen.has(item)) {
      seen.add(item)
      out.push(item)
    }
  }
  return out
}

const value = computed({
  get: () => raw.value,
  set: (v: string) => {
    raw.value = v
    const list = parse(v)
    lastEmitted = list.join('\n')
    emit('update:modelValue', list)
  },
})
</script>

<template>
  <n-input
    v-model:value="value"
    type="textarea"
    :autosize="{ minRows: rows, maxRows: 8 }"
    :placeholder="placeholder"
    :disabled="disabled"
  />
</template>
