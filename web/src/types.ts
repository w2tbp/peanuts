export interface ChannelStatus {
  id: string
  bound: boolean
  state: string
  since?: string
  last_error?: string
  last_event_at?: string
}

export interface BindState {
  channel_id?: string
  phase: string
  bound: boolean
  url?: string
  issued_at?: string
  app_id?: string
  reason?: string
  locked_by?: string
}

export interface MemoryStats {
  alloc_bytes: number
  heap_alloc_bytes: number
  sys_bytes: number
  num_gc: number
  goroutines: number
}

export interface StatusResponse {
  version: string
  started_at: string
  now: string
  uptime_ms: number
  memory: MemoryStats
  channels: ChannelStatus[]
  config_warnings?: string[]
}

export interface LogEntry {
  time: string
  level: string
  message: string
  attrs?: Record<string, unknown>
}

export interface LogsResponse {
  entries: LogEntry[]
}

export interface TicketResponse {
  ticket: string
  expires_in: number
}

export interface DebugUsage {
  input_tokens: number
  output_tokens: number
  cached_tokens: number
}

export interface DebugResult {
  reply: string
  model: string
  provider: string
  usage: DebugUsage
  iterations: number
}
