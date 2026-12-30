import { computed, ref } from 'vue'
import { defineStore } from 'pinia'
import { clearToken, getToken, setToken } from '../api'

export const useAuthStore = defineStore('auth', () => {
  const token = ref(getToken())
  const isAuthenticated = computed(() => token.value !== '')

  function login(value: string) {
    token.value = value
    setToken(value)
  }

  function logout() {
    token.value = ''
    clearToken()
  }

  return { token, isAuthenticated, login, logout }
})
