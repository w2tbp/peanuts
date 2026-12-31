import { computed, ref } from 'vue'
import { defineStore } from 'pinia'
import { apiFetch } from '../api'
import type { ChannelView, ChannelsView } from '../types'

const SELECTED_KEY = 'peanuts.selected_bot'

// Shared bot context: multiple views (接入/人格) operate on the same selected
// bot, so switching a bot once applies everywhere.
export const useBotsStore = defineStore('bots', () => {
  const bots = ref<ChannelView[]>([])
  const loading = ref(false)
  const error = ref('')
  const selectedId = ref(localStorage.getItem(SELECTED_KEY) ?? '')

  const selected = computed(() => bots.value.find((b) => b.id === selectedId.value) ?? bots.value[0] ?? null)
  const options = computed(() =>
    bots.value.map((b) => ({ label: `${b.id} · ${b.bound ? '已绑定' : '未绑定'}`, value: b.id })),
  )

  function normalizeSelection() {
    if (!bots.value.some((b) => b.id === selectedId.value)) {
      selectedId.value = bots.value[0]?.id ?? ''
      if (selectedId.value) localStorage.setItem(SELECTED_KEY, selectedId.value)
      else localStorage.removeItem(SELECTED_KEY)
    }
  }

  async function load() {
    loading.value = true
    error.value = ''
    try {
      const res = await apiFetch<ChannelsView>('/api/v1/channels')
      bots.value = res.channels ?? []
      normalizeSelection()
    } finally {
      loading.value = false
    }
  }

  function select(id: string) {
    selectedId.value = id
    if (id) localStorage.setItem(SELECTED_KEY, id)
    else localStorage.removeItem(SELECTED_KEY)
  }

  async function create(id: string): Promise<ChannelView> {
    const view = await apiFetch<ChannelView>('/api/v1/channels', {
      method: 'POST',
      body: JSON.stringify({ id }),
    })
    await load()
    select(id)
    return view
  }

  async function remove(id: string) {
    await apiFetch<{ ok: boolean }>(`/api/v1/channels/${encodeURIComponent(id)}`, { method: 'DELETE' })
    await load()
  }

  return { bots, loading, error, selectedId, selected, options, load, select, create, remove }
})
