export const MODEL_CATEGORIES = [
  'checkpoints',
  'diffusion_models',
  'text_encoders',
  'clip_vision',
  'vae',
  'loras',
  'controlnet',
  'upscale_models',
  'embeddings',
]

export async function api(path, opts = {}) {
  const res = await fetch(path, {
    credentials: 'include',
    headers: { 'Content-Type': 'application/json', ...(opts.headers || {}) },
    ...opts,
  })
  const data = await res.json().catch(() => ({}))
  if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
  return data
}

export function fmtBytes(b) {
  if (!b) return '0 B'
  const u = ['B', 'KB', 'MB', 'GB', 'TB']
  let i = 0
  let v = b
  while (v >= 1024 && i < u.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(i >= 2 ? 2 : 0)} ${u[i]}`
}

export function fmtTime(iso) {
  if (!iso) return ''
  try {
    return new Date(iso).toLocaleString('zh-CN', { hour12: false })
  } catch {
    return iso
  }
}

export function inferFilenameFromUrl(raw) {
  try {
    const u = new URL(raw.trim())
    const seg = decodeURIComponent(u.pathname.split('/').filter(Boolean).pop() || '')
    if (seg && seg.includes('.')) return seg
  } catch {}
  return ''
}
