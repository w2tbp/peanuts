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

export type SettingValue = string | number | boolean | string[]

export interface ConfigView {
  config: Record<string, any>
  sources: Record<string, string>
  dynamic: string[]
  locked: Record<string, string>
  warnings: string[]
}

export interface SettingsUpdate {
  set?: Record<string, SettingValue>
  unset?: string[]
}

export interface RulesChannelView {
  index: number
  id: string
  enabled: boolean
  owners: string[]
  access: Record<string, any>
  rules: Record<string, any>
  sources: Record<string, string>
  locked: Record<string, string>
}

export interface RulesView {
  rules: Record<string, any>
  channels: RulesChannelView[]
  sources: Record<string, string>
  dynamic: string[]
  locked: Record<string, string>
}

export interface ChannelView {
  index: number
  id: string
  kind: string
  enabled: boolean
  bound: boolean
  state: string
  runtime: boolean
  since?: string
  last_error?: string
  last_event_at?: string
  config: Record<string, any>
  sources: Record<string, string>
  locked: Record<string, string>
  deletable: boolean
}

export interface ChannelsView {
  channels: ChannelView[]
}

export interface AccessPatch {
  c2c_mode?: string
  c2c_allow?: string[]
  c2c_deny?: string[]
  group_mode?: string
  group_allow?: string[]
  group_deny?: string[]
}

export interface ChannelPatch {
  enabled?: boolean
  app_id?: string
  app_secret?: string
  streaming?: boolean
  text_chunk_limit?: number
  owners?: string[]
  access?: AccessPatch
}

export interface SessionView {
  id: string
  channel_id: string
  scope: string
  peer_id: string
  title?: string
  model?: string
  preset?: string
  epoch: number
  created_at: string
  updated_at: string
  pending: number
  running: number
  busy: boolean
}

export interface MessageView {
  id: number
  epoch: number
  role: string
  sender_id?: string
  sender_name?: string
  content: string
  compacted: boolean
  created_at: string
}

export interface PersonaFileInfo {
  path: string
  kind: string
  exists: boolean
  size: number
  updated_at?: string
}

export interface PersonaPreview {
  direct: string
  group: string
}

export interface PersonaView {
  enabled: boolean
  sticker_level: string
  files: PersonaFileInfo[]
  preview: PersonaPreview
}

export interface PersonaFile {
  path: string
  content: string
  exists: boolean
  size: number
  updated_at?: string
}

export interface MemoryChunkView {
  id: number
  channel_id: string
  scope: string
  peer_id: string
  session_id: string
  seq_start: number
  seq_end: number
  kind: string
  text: string
  status: string
  embed_model?: string
  dims?: number
  has_vector: boolean
  created_at: string
}

export interface MemoryPeerStat {
  channel_id: string
  scope: string
  peer_id: string
  chunks: number
  active: number
  embedded: number
  last_at?: string
}

export interface MemoryEmbedderView {
  type: string
  model?: string
  dims?: number
}

export interface MemoryStatsResponse {
  enabled: boolean
  total: number
  active: number
  archived: number
  unattributed: number
  embedded: number
  pending_vectors: number
  facts: number
  facts_active: number
  diaries: number
  diaries_active: number
  edges: number
  edges_active: number
  latest_at?: string
  embedder: MemoryEmbedderView
  retrieval: Record<string, number>
  peers: MemoryPeerStat[]
}

export interface MemoryConsolidateResponse {
  day: string
  peers: number
  diaries: number
  edges: number
}

export interface ToolView {
  name: string
  description: string
  min_tier: string
  scopes: string[]
  source?: string
  extension?: string
}

export interface ExtensionToolView {
  name: string
  tool: string
  description: string
  input_schema?: unknown
  min_tier: string
  scopes: string[]
  enabled: boolean
  configured: boolean
  default_min_tier: string
  default_scopes: string[]
}

export interface ExtensionView {
  name: string
  description?: string
  transport: string
  command?: string
  args?: string[]
  env?: Record<string, string>
  url?: string
  config_schema?: Record<string, any>
  config?: Record<string, any>
  enabled: boolean
  status: string
  last_error?: string
  tools: ExtensionToolView[]
  created_at: string
  updated_at: string
}

export interface ExtensionRequest {
  name: string
  description?: string
  transport: string
  command?: string
  args?: string[]
  env?: Record<string, string>
  url?: string
  config_schema?: Record<string, any>
  config?: Record<string, any>
  enabled?: boolean
}

export interface ExtensionToolPatch {
  min_tier?: string
  scopes?: string[]
  enabled?: boolean
}

export interface ExtensionsResponse {
  extensions: ExtensionView[]
}


export interface StickerItemView {
  index: number
  category: string
  name: string
  file: string
  tags: string[]
  explicit_tags: string[]
  size: number
  updated_at?: string
}

export interface StickerCategoryView {
  name: string
  count: number
}

export interface StickerView {
  level: string
  level_source: string
  level_locked?: string
  levels: string[]
  total: number
  categories: StickerCategoryView[]
  stickers: StickerItemView[]
}

export interface MediaUsageView {
  total_files: number
  total_bytes: number
  expired_files: number
  expired_bytes: number
}

export interface MediaChannelUsageView {
  channel_id: string
  files: number
  bytes: number
}

export interface MediaEntryView {
  id: number
  channel_id: string
  file: string
  size: number
  mime: string
  created_at: string
  expires_at?: string
  expired: boolean
}

export interface MediaView {
  enabled: boolean
  max_mb: number
  ttl_hours: number
  daily_limit: number
  usage: MediaUsageView
  channels: MediaChannelUsageView[]
  entries: MediaEntryView[]
}

export interface MediaCleanupView {
  removed: number
  freed_bytes: number
}


export interface UsageTotalsView {
  turns: number
  errors: number
  input_tokens: number
  output_tokens: number
  cached_tokens: number
  duration_ms: number
}

export interface UsageDayView extends UsageTotalsView {
  day: string
}

export interface UsageView {
  days: number
  from: string
  to: string
  totals: UsageTotalsView
  series: UsageDayView[]
}

export interface JobTargetView {
  channel_id: string
  scope: string
  peer_id: string
}

export interface JobSpecView {
  trigger: string
  cron?: string
  every?: string
  at?: string
  target?: JobTargetView
  occasion?: string
  note?: string
}

export interface JobView {
  id: string
  kind: string
  spec: JobSpecView
  enabled: boolean
  last_run_at?: string
  next_run_at?: string
  created_at: string
  updated_at: string
}

export interface JobInput {
  kind: string
  spec: JobSpecView
  enabled?: boolean
}

export interface JobRunView {
  job_id: string
  kind: string
  summary: string
  error?: string
  ran_at: string
}

export interface JobsResponse {
  jobs: JobView[]
}

export interface BackupInfo {
  name: string
  size: number
  created_at: string
  app_version?: string
  database_bytes?: number
  files?: number
}

export interface BackupsResponse {
  backups: BackupInfo[]
}

export interface BackupRestoreResult {
  restored_at: string
  source: string
  pre_restore_backup: string
  files: number
  database_bytes: number
  restart_required: boolean
  message: string
}

export type ProviderType =
  | 'openai-compatible'
  | 'anthropic-compatible'

export interface ProviderView {
  name: string
  type: ProviderType | string
  base_url: string
  configured_base_url?: string
  api_key: string
  has_api_key: boolean
  models: string[]
  is_default: boolean
  sources: Record<string, string>
  locked: Record<string, string>
}

export interface ProvidersResponse {
  providers: ProviderView[]
}

export interface ProviderUpdate {
  type?: string
  base_url?: string
  api_key?: string
  models?: string[]
}

export interface ProviderProbeResult {
  ok: boolean
  models?: number
  message?: string
}


export interface KBDocView {
  id: number
  kb_id: string
  title: string
  source_path?: string
  content_hash?: string
  total_chapters: number
  total_chunks: number
  indexed_chunks: number
  status: 'indexing' | 'ready' | 'failed' | string
  error?: string
  created_at: string
  updated_at: string
}

export interface KBDocsResponse {
  enabled: boolean
  embedder: {
    type: string
    model: string
    dims: number
  }
  reranker: {
    type: string
    model: string
    top_n: number
  }
  docs: KBDocView[]
}

export interface KBImportResponse {
  doc: KBDocView
  skipped: boolean
}

export interface KBHitView {
  chunk_id: number
  doc_id: number
  kb_id: string
  doc_title: string
  chapter_num: number
  chapter_title: string
  chunk_index: number
  source: string
  text: string
  score: number
  rrf_score: number
  vector_score?: number
  rerank_score?: number
  reranked: boolean
}

export interface KBSearchResponse {
  hits: KBHitView[]
  degraded: boolean
  reranked: boolean
  rerank_skipped: boolean
}
