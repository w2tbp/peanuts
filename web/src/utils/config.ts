export function getPath(obj: unknown, path: string): any {
  let cur: any = obj
  for (const seg of path.split('.')) {
    if (cur == null) return undefined
    cur = Array.isArray(cur) ? cur[Number(seg)] : cur[seg]
  }
  return cur
}

export function asString(v: unknown, fallback = ''): string {
  return typeof v === 'string' ? v : fallback
}

export function asNumber(v: unknown, fallback = 0): number {
  return typeof v === 'number' && Number.isFinite(v) ? v : fallback
}

export function asBool(v: unknown): boolean {
  return v === true
}

export function asList(v: unknown): string[] {
  if (!Array.isArray(v)) return []
  return v.filter((item): item is string => typeof item === 'string')
}

export function sourceLabel(source?: string): string {
  switch (source) {
    case 'db':
      return '数据库'
    case 'file':
      return 'config.yaml'
    case 'env':
      return '环境变量'
    default:
      return '默认'
  }
}

export function isLockedBy(by?: string): boolean {
  return by === 'file' || by === 'env'
}

export function sameValue(a: unknown, b: unknown): boolean {
  if (Array.isArray(a) || Array.isArray(b)) {
    const la = Array.isArray(a) ? a : []
    const lb = Array.isArray(b) ? b : []
    return la.length === lb.length && la.every((item, i) => item === lb[i])
  }
  return a === b
}

export function errorText(e: unknown): string {
  return e instanceof Error ? e.message : '请求失败'
}

export function scopeLabel(scope: string): string {
  switch (scope) {
    case 'c2c':
      return '私聊'
    case 'group':
      return '群聊'
    default:
      return scope || '未知'
  }
}

export function accessModeLabel(mode: string): string {
  switch (mode) {
    case 'open':
      return '公开'
    case 'allowlist':
      return '白名单'
    case 'disabled':
      return '禁用'
    default:
      return mode
  }
}
