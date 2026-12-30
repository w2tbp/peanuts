export const TOKEN_KEY = 'peanuts.admin_token'
export const UNAUTHORIZED_EVENT = 'peanuts:unauthorized'

export class ApiError extends Error {
  status: number
  lockedBy: string
  key: string

  constructor(status: number, message: string, lockedBy = '', key = '') {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.lockedBy = lockedBy
    this.key = key
  }
}

export function getToken(): string {
  return localStorage.getItem(TOKEN_KEY) ?? ''
}

export function setToken(token: string) {
  localStorage.setItem(TOKEN_KEY, token)
}

export function clearToken() {
  localStorage.removeItem(TOKEN_KEY)
}

export async function apiFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers)
  const token = getToken()
  if (token) headers.set('Authorization', `Bearer ${token}`)
  if (init.body !== undefined && !(init.body instanceof FormData) && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json')
  }
  let res: Response
  try {
    res = await fetch(path, { ...init, headers })
  } catch {
    throw new ApiError(0, '无法连接到服务端')
  }
  if (res.status === 401) {
    clearToken()
    window.dispatchEvent(new Event(UNAUTHORIZED_EVENT))
    throw new ApiError(401, '登录已失效，请重新输入 admin token')
  }
  const text = await res.text()
  let data: unknown = null
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      data = text
    }
  }
  if (!res.ok) {
    let message = `请求失败（HTTP ${res.status}）`
    let lockedBy = ''
    let key = ''
    if (data && typeof data === 'object') {
      if ('error' in data) message = String((data as { error: unknown }).error)
      if ('locked_by' in data && (data as { locked_by: unknown }).locked_by) {
        lockedBy = String((data as { locked_by: unknown }).locked_by)
      }
      if ('key' in data && (data as { key: unknown }).key) {
        key = String((data as { key: unknown }).key)
      }
    } else if (typeof data === 'string' && data.trim()) {
      message = data.trim()
    }
    throw new ApiError(res.status, message, lockedBy, key)
  }
  return data as T
}


export async function apiFetchBlob(path: string): Promise<Blob> {
  const headers = new Headers()
  const token = getToken()
  if (token) headers.set('Authorization', `Bearer ${token}`)
  let res: Response
  try {
    res = await fetch(path, { headers })
  } catch {
    throw new ApiError(0, '无法连接到服务端')
  }
  if (res.status === 401) {
    clearToken()
    window.dispatchEvent(new Event(UNAUTHORIZED_EVENT))
    throw new ApiError(401, '登录已失效，请重新输入 admin token')
  }
  if (!res.ok) {
    let message = `请求失败（HTTP ${res.status}）`
    try {
      const text = await res.text()
      if (text) {
        const data = JSON.parse(text) as { error?: unknown }
        if (data && typeof data === 'object' && data.error) message = String(data.error)
      }
    } catch {
      // keep generic message
    }
    throw new ApiError(res.status, message)
  }
  return res.blob()
}
