export type ModelCategory =
  | 'checkpoints'
  | 'diffusion_models'
  | 'text_encoders'
  | 'clip_vision'
  | 'vae'
  | 'loras'
  | 'controlnet'
  | 'upscale_models'
  | 'embeddings'
  | 'whisper'

export interface AgentTelemetry {
  comfy_running: boolean
  comfy_installed: boolean
  gpu_name: string
  vram_used_mb: number
  vram_total_mb: number
  disk_free_gb: number
  disk_total_gb: number
  synced_outputs?: number
  updated_at?: string
}

export interface SessionInfo {
  name: string
  hardware: string
  status?: string
  orphan?: boolean
  agent_online?: boolean
  proxy_enabled?: boolean
  auto_sync_outputs?: boolean
  keepalive_enabled?: boolean
  keepalive_count?: number
  keepalive_last_at?: string
  keepalive_error?: string
  proxy_path?: string
  telemetry?: AgentTelemetry
}

export interface AccountInfo {
  name: string
  email?: string
  has_token?: boolean
  balance?: string
  active?: boolean
  sessions?: SessionInfo[]
  error?: string
}

export interface DriveQuota {
  used_bytes: number
  limit_bytes: number
}

export interface DriveModel {
  id: string
  name: string
  category: ModelCategory | string
  size_bytes: number
  modified_time?: string
  web_view_link?: string
}

export interface LocalModel {
  name: string
  category?: string
  size_bytes: number
}

export interface WorkflowFile {
  id?: string
  rel_path: string
  size_bytes: number
  modified_time?: string
}

export interface SyncTask {
  id: string
  direction?: 'pull' | 'push' | string
  account: string
  sid: string
  session_key: string
  category: string
  filename: string
  file_id?: string
  total_bytes: number
  bytes_done: number
  speed_mbps: number
  percent: number
  status: 'pending' | 'running' | 'succeeded' | 'failed' | 'canceled' | string
  error?: string
  created_at: string
  finished_at?: string
}

export interface JobItem {
  id: string
  type: 'generate' | 'download' | string
  account: string
  hardware?: string
  status: 'running' | 'succeeded' | 'failed' | string
  summary?: string
  output_path?: string
  error?: string
  created_at: string
  finished_at?: string
  logs?: string
}

export interface OutputFile {
  id: string
  name: string
  path?: string
  size_bytes: number
  modified_time?: string
  web_view_link?: string
}
