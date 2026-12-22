import React, { useEffect, useMemo, useRef, useState } from 'react'
import { api, fmtBytes, fmtTime } from '../api'

interface OnlineSession {
  key: string
  account: string
  sid: string
  hardware: string
}

interface WhisperTask {
  id: string
  title: string
  source_type: 'upload' | 'url' | 'setup'
  source_value: string
  filename?: string
  file_size?: number
  account: string
  sid: string
  model: string
  compute_type: string
  language: string
  vad_filter: boolean
  initial_prompt?: string
  status: 'queued' | 'running' | 'completed' | 'failed' | 'canceled'
  stage?: string
  pct: number
  error?: string
  logs?: string
  duration?: number
  segments?: number
  detected_lang?: string
  created_at: string
  updated_at: string
}

interface TranscriptMeta {
  id: string
  title: string
  source_type: string
  source_value: string
  account: string
  sid: string
  model: string
  language: string
  detected_lang?: string
  duration?: number
  segments?: number
  txt_bytes: number
  srt_bytes: number
  created_at: string
}

function fmtDur(sec?: number): string {
  if (!sec || sec <= 0) return '0s'
  const s = Math.floor(sec)
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const r = s % 60
  if (h > 0) return `${h}:${String(m).padStart(2, '0')}:${String(r).padStart(2, '0')}`
  return `${m}:${String(r).padStart(2, '0')}`
}

export default function WhisperTab({ accounts }: { accounts: any[] }) {
  const onlineSessions = useMemo<OnlineSession[]>(() => {
    const out: OnlineSession[] = []
    for (const a of accounts || []) {
      for (const s of a.sessions || []) {
        if (!s.orphan && s.agent_online) {
          out.push({
            key: `${a.name}/${s.name}`,
            account: a.name,
            sid: s.name,
            hardware: s.hardware || 'Unknown',
          })
        }
      }
    }
    return out
  }, [accounts])

  const [selectedKey, setSelectedKey] = useState('')
  const [sourceMode, setSourceMode] = useState<'url' | 'upload'>('url')
  const [videoUrl, setVideoUrl] = useState('')
  const [file, setFile] = useState<File | null>(null)
  const fileRef = useRef<HTMLInputElement | null>(null)

  const [model, setModel] = useState('large-v3-turbo')
  const [computeType, setComputeType] = useState('float16')
  const [language, setLanguage] = useState('zh')
  const [vadFilter, setVadFilter] = useState(true)
  const [initialPrompt, setInitialPrompt] = useState('以下是技术教学视频，包含中文和英文专业术语，请使用简体中文和准确标点。')

  const [submitting, setSubmitting] = useState(false)
  const [msg, setMsg] = useState('')
  const [tasks, setTasks] = useState<WhisperTask[]>([])
  const [transcripts, setTranscripts] = useState<TranscriptMeta[]>([])
  const [driveAssets, setDriveAssets] = useState<{ models: { id: string; name: string; size_bytes: number }[]; wheels: { id: string; name: string; size_bytes: number }[] }>({ models: [], wheels: [] })
  const [setupBusy, setSetupBusy] = useState(false)
  const [expandedLogId, setExpandedLogId] = useState<string | null>(null)

  const [preview, setPreview] = useState<{ id: string; title: string; format: 'txt' | 'srt'; content: string } | null>(null)

  useEffect(() => {
    if (!selectedKey && onlineSessions.length > 0) {
      setSelectedKey(onlineSessions[0].key)
    } else if (selectedKey && !onlineSessions.some((s) => s.key === selectedKey)) {
      setSelectedKey(onlineSessions[0]?.key || '')
    }
  }, [onlineSessions, selectedKey])

  async function refreshDriveAssets() {
    try {
      const res = await api<{ models: any[]; wheels: any[] }>('/api/whisper/drive-assets')
      setDriveAssets({ models: res.models || [], wheels: res.wheels || [] })
    } catch {
      // ignore
    }
  }

  async function refresh() {
    try {
      const [tRes, trRes] = await Promise.all([
        api<{ tasks: WhisperTask[] }>('/api/whisper/tasks'),
        api<{ transcripts: TranscriptMeta[] }>('/api/whisper/transcripts'),
      ])
      setTasks(tRes.tasks || [])
      setTranscripts(trRes.transcripts || [])
    } catch {
      // ignore transient poll errors
    }
  }

  async function handleSetup(installDeps: boolean, targetModel: string) {
    if (!selectedKey) {
      setMsg('请先启动一个 Go Agent 在线的 Colab 会话')
      return
    }
    const [account, sid] = selectedKey.split('/')
    setSetupBusy(true)
    setMsg('')
    try {
      await api(`/api/whisper/session/${encodeURIComponent(account)}/${encodeURIComponent(sid)}/setup`, {
        method: 'POST',
        body: JSON.stringify({ install_deps: installDeps, model: targetModel }),
      })
      setMsg(`已下发初始化任务到 ${selectedKey}（如主 Drive 暂无缓存，完成后会自动上传至 AI_Studio/whisper/）`)
      await refresh()
    } catch (err: any) {
      setMsg(`初始化失败：${err.message}`)
    } finally {
      setSetupBusy(false)
    }
  }

  useEffect(() => {
    refresh()
    refreshDriveAssets()
    const timer = setInterval(refresh, 3000)
    return () => clearInterval(timer)
  }, [])

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    if (!selectedKey) {
      setMsg('请先启动一个 Go Agent 在线的 Colab 会话')
      return
    }
    const [account, sid] = selectedKey.split('/')
    setSubmitting(true)
    setMsg('')
    try {
      if (sourceMode === 'url') {
        const u = videoUrl.trim()
        if (!u.startsWith('http://') && !u.startsWith('https://')) {
          throw new Error('请输入有效的 http/https B 站视频链接')
        }
        await api('/api/whisper/url', {
          method: 'POST',
          body: JSON.stringify({
            url: u,
            account,
            sid,
            model,
            compute_type: computeType,
            language,
            vad_filter: vadFilter,
            initial_prompt: initialPrompt.trim(),
          }),
        })
        setVideoUrl('')
        setMsg('已提交 B 站音频转写任务（Colab 将用 yt-dlp 下载音频）')
      } else {
        if (!file) {
          throw new Error('请先选择要上传的音视频文件')
        }
        const fd = new FormData()
        fd.append('file', file)
        fd.append('account', account)
        fd.append('sid', sid)
        fd.append('model', model)
        fd.append('compute_type', computeType)
        fd.append('language', language)
        fd.append('vad_filter', String(vadFilter))
        fd.append('initial_prompt', initialPrompt.trim())

        const res = await fetch('/api/whisper/upload', {
          method: 'POST',
          credentials: 'include',
          body: fd,
        })
        const data = await res.json().catch(() => ({}))
        if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
        setFile(null)
        if (fileRef.current) fileRef.current.value = ''
        setMsg('文件已上传，转写任务已派发到 Colab')
      }
      await refresh()
    } catch (err: any) {
      setMsg(`失败：${err.message}`)
    } finally {
      setSubmitting(false)
    }
  }

  async function handleCancel(id: string) {
    try {
      await api(`/api/whisper/tasks/${encodeURIComponent(id)}/cancel`, { method: 'POST' })
      await refresh()
    } catch (err: any) {
      alert(err.message)
    }
  }

  async function openPreview(id: string, format: 'txt' | 'srt' = 'txt') {
    try {
      const res = await api<{ title: string; format: 'txt' | 'srt'; content: string }>(
        `/api/whisper/transcripts/${encodeURIComponent(id)}?format=${format}`,
      )
      setPreview({ id, title: res.title, format: res.format, content: res.content })
    } catch (err: any) {
      alert(err.message)
    }
  }

  async function handleDeleteTranscript(item: TranscriptMeta) {
    if (!confirm(`确定删除转写结果「${item.title}」吗？`)) return
    try {
      await api(`/api/whisper/transcripts/${encodeURIComponent(item.id)}`, { method: 'DELETE' })
      if (preview?.id === item.id) setPreview(null)
      await refresh()
    } catch (err: any) {
      alert(err.message)
    }
  }

  async function handleCopy() {
    if (!preview) return
    try {
      await navigator.clipboard.writeText(preview.content)
      setMsg('已复制转写文本到剪贴板')
    } catch {
      setMsg('复制失败，请手动全选复制')
    }
  }

  const statusBadge = (status: WhisperTask['status']) => {
    switch (status) {
      case 'completed':
        return <span className="badge badge-green">已完成</span>
      case 'running':
        return <span className="badge badge-blue">转写中</span>
      case 'queued':
        return <span className="badge badge-amber">排队中</span>
      case 'canceled':
        return <span className="badge badge-amber">已取消</span>
      default:
        return <span className="badge badge-red">失败</span>
    }
  }

  return (
    <div>
      <div className="panel">
        <div className="flex-between" style={{ marginBottom: 14 }}>
          <div>
            <h2 style={{ margin: 0, fontSize: 17 }}>Faster-Whisper 语音转文本</h2>
            <div className="hint" style={{ marginTop: 4 }}>
              模型与依赖库缓存于主 Drive（<code>AI_Studio/whisper/</code>），转写文本保存到服务器本地。
            </div>
          </div>
          <div className="toolbar">
            <select
              className="select"
              style={{ minWidth: 200 }}
              value={selectedKey}
              onChange={(e) => setSelectedKey(e.target.value)}
            >
              {onlineSessions.length === 0 ? (
                <option value="">暂无在线会话</option>
              ) : (
                onlineSessions.map((s) => (
                  <option key={s.key} value={s.key}>
                    {s.key} ({s.hardware})
                  </option>
                ))
              )}
            </select>
            <button className="btn btn-sm" onClick={refresh}>刷新</button>
          </div>
        </div>

        <form onSubmit={handleSubmit}>
          <div className="flex-between" style={{ marginBottom: 12 }}>
            <div className="seg-group">
              <button
                type="button"
                className={`seg-btn ${sourceMode === 'url' ? 'active' : ''}`}
                onClick={() => setSourceMode('url')}
              >
                B 站链接 (yt-dlp)
              </button>
              <button
                type="button"
                className={`seg-btn ${sourceMode === 'upload' ? 'active' : ''}`}
                onClick={() => setSourceMode('upload')}
              >
                上传媒体文件
              </button>
            </div>
          </div>

          {sourceMode === 'url' ? (
            <div style={{ marginBottom: 12 }}>
              <input
                className="input"
                type="url"
                placeholder="粘贴 B 站视频链接，例如 https://www.bilibili.com/video/BV..."
                value={videoUrl}
                onChange={(e) => setVideoUrl(e.target.value)}
                required
              />
              <div className="hint" style={{ marginTop: 6 }}>
                推荐方式：由 Colab 直接通过 <code>yt-dlp</code> 下载音频，绕过代理 100 MB 上传限制。
              </div>
            </div>
          ) : (
            <div style={{ marginBottom: 12 }}>
              <input
                ref={fileRef}
                className="input"
                type="file"
                accept="audio/*,video/*,.mp4,.mkv,.webm,.mov,.mp3,.m4a,.wav,.flac"
                onChange={(e) => setFile(e.target.files?.[0] || null)}
                required
              />
              <div className="hint" style={{ marginTop: 6 }}>
                {file ? `已选：${file.name}（${fmtBytes(file.size)}）` : '支持常见音视频格式；若走公网代理建议优先上传音频或改用 B 站链接。'}
              </div>
            </div>
          )}

          <div className="toolbar" style={{ marginBottom: 12, gap: 10 }}>
            <select className="select" value={model} onChange={(e) => setModel(e.target.value)} title="模型">
              <option value="large-v3-turbo">large-v3-turbo（推荐）</option>
              <option value="large-v3">large-v3（最高精度）</option>
              <option value="medium">medium</option>
              <option value="small">small（极速）</option>
            </select>
            <select className="select" value={computeType} onChange={(e) => setComputeType(e.target.value)} title="计算精度">
              <option value="float16">float16（T4 推荐）</option>
              <option value="int8_float16">int8_float16（省显存）</option>
              <option value="int8">int8</option>
            </select>
            <select className="select" value={language} onChange={(e) => setLanguage(e.target.value)} title="语言">
              <option value="zh">中文（zh）</option>
              <option value="auto">自动检测</option>
              <option value="en">英文（en）</option>
              <option value="ja">日文（ja）</option>
            </select>
            <label className="hint" style={{ display: 'inline-flex', alignItems: 'center', gap: 6, cursor: 'pointer' }}>
              <input type="checkbox" checked={vadFilter} onChange={(e) => setVadFilter(e.target.checked)} />
              VAD 过滤静音
            </label>
          </div>

          <div className="flex-between" style={{ gap: 10 }}>
            <input
              className="input"
              style={{ flex: 1 }}
              placeholder="初始提示词（可选，如课程专有名词、中英术语提示）"
              value={initialPrompt}
              onChange={(e) => setInitialPrompt(e.target.value)}
            />
            <button className="btn btn-primary" type="submit" disabled={submitting || !selectedKey}>
              {submitting ? '提交中...' : '开始转写'}
            </button>
          </div>

          {msg && <div className="hint" style={{ marginTop: 10 }}>{msg}</div>}
        </form>
      </div>

      <div className="panel">
        <div className="flex-between" style={{ marginBottom: 10 }}>
          <div>
            <h3 style={{ margin: 0, fontSize: 15 }}>环境与主 Drive 缓存</h3>
            <div className="hint" style={{ marginTop: 3 }}>
              新建 Session 后，可直接从主 Drive（<code>AI_Studio/whisper/</code>）安装 <code>faster-whisper + yt-dlp</code> 并拉取模型；若主 Drive 暂无，首次执行后会自动上传缓存。
            </div>
          </div>
          <div className="toolbar">
            <button className="btn btn-sm" onClick={refreshDriveAssets}>刷新缓存</button>
            <button
              className="btn btn-sm"
              disabled={setupBusy || !selectedKey}
              onClick={() => handleSetup(true, '')}
            >
              安装 Whisper 环境
            </button>
            <button
              className="btn btn-sm"
              disabled={setupBusy || !selectedKey}
              onClick={() => handleSetup(false, model)}
            >
              拉取模型 ({model})
            </button>
            <button
              className="btn btn-sm btn-primary"
              disabled={setupBusy || !selectedKey}
              onClick={() => handleSetup(true, model)}
            >
              一键初始化
            </button>
          </div>
        </div>
        <div className="session-meta">
          <span>
            依赖库（<code>wheels</code>）：
            {driveAssets.wheels.length > 0
              ? driveAssets.wheels.map((w) => `${w.name} (${fmtBytes(w.size_bytes)})`).join('、')
              : '主 Drive 暂未缓存'}
          </span>
          <span>
            模型（<code>models</code>）：
            {driveAssets.models.length > 0
              ? driveAssets.models.map((m) => `${m.name} (${fmtBytes(m.size_bytes)})`).join('、')
              : '主 Drive 暂未缓存'}
          </span>
        </div>
      </div>

      {tasks.length > 0 && (
        <div className="panel">
          <h3 style={{ margin: '0 0 12px 0', fontSize: 15 }}>转写任务</h3>
          <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
            {tasks.map((t) => (
              <div key={t.id} className="session-card">
                <div className="session-head">
                  <div className="session-title">
                    <span style={{ fontWeight: 600, wordBreak: 'break-all' }}>{t.title}</span>
                    {statusBadge(t.status)}
                    <span className="badge">{t.source_type === 'url' ? 'yt-dlp' : t.source_type === 'setup' ? '环境/模型' : '上传'}</span>
                  </div>
                  <div className="toolbar">
                    <button
                      className="btn btn-sm btn-ghost"
                      onClick={() => setExpandedLogId(expandedLogId === t.id ? null : t.id)}
                    >
                      {expandedLogId === t.id ? '收起日志' : '查看日志'}
                    </button>
                    {(t.status === 'running' || t.status === 'queued') && (
                      <button className="btn btn-sm btn-danger" onClick={() => handleCancel(t.id)}>
                        取消
                      </button>
                    )}
                    {t.status === 'completed' && (
                      <button className="btn btn-sm btn-primary" onClick={() => openPreview(t.id, 'txt')}>
                        查看文本
                      </button>
                    )}
                  </div>
                </div>
                <div className="session-meta">
                  <span>{t.account}/{t.sid}</span>
                  <span>{t.model} · {t.compute_type} · {t.language}</span>
                  {t.stage && <span>{t.stage}</span>}
                  {t.duration ? <span>时长 {fmtDur(t.duration)}</span> : null}
                  <span>{fmtTime(t.created_at)}</span>
                </div>
                {(t.status === 'running' || t.status === 'queued') && (
                  <div className="progress-bar" style={{ marginTop: 8 }}>
                    <div className="progress-fill" style={{ width: `${Math.max(3, Math.min(100, t.pct || 0))}%` }} />
                  </div>
                )}
                {t.error && (
                  <div style={{ marginTop: 8, color: 'var(--danger, #e5484d)', fontSize: 12.5, whiteSpace: 'pre-wrap' }}>
                    {t.error}
                  </div>
                )}
                {expandedLogId === t.id && (
                  <pre className="whisper-log">{t.logs || '暂无日志'}</pre>
                )}
              </div>
            ))}
          </div>
        </div>
      )}

      <div className="panel">
        <div className="flex-between" style={{ marginBottom: 12 }}>
          <h3 style={{ margin: 0, fontSize: 15 }}>已保存文本（服务器本地）</h3>
          <span className="hint">{transcripts.length} 条</span>
        </div>
        {transcripts.length === 0 ? (
          <div className="hint">暂无转写结果，完成后会自动保存到服务器并显示在这里。</div>
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
            {transcripts.map((item) => (
              <div key={item.id} className="session-card">
                <div className="session-head">
                  <div className="session-title">
                    <span style={{ fontWeight: 600, wordBreak: 'break-all' }}>{item.title}</span>
                    {item.detected_lang && <span className="badge">{item.detected_lang}</span>}
                  </div>
                  <div className="toolbar">
                    <button className="btn btn-sm" onClick={() => openPreview(item.id, 'txt')}>预览 TXT</button>
                    <button className="btn btn-sm" onClick={() => openPreview(item.id, 'srt')}>预览 SRT</button>
                    <a
                      className="btn btn-sm"
                      href={`/api/whisper/transcripts/${encodeURIComponent(item.id)}?format=txt&download=1`}
                      style={{ textDecoration: 'none' }}
                    >
                      下载 TXT
                    </a>
                    <a
                      className="btn btn-sm"
                      href={`/api/whisper/transcripts/${encodeURIComponent(item.id)}?format=srt&download=1`}
                      style={{ textDecoration: 'none' }}
                    >
                      下载 SRT
                    </a>
                    <button className="btn btn-sm btn-danger" onClick={() => handleDeleteTranscript(item)}>
                      删除
                    </button>
                  </div>
                </div>
                <div className="session-meta">
                  <span>{item.model}</span>
                  <span>时长 {fmtDur(item.duration)}</span>
                  <span>{item.segments || 0} 段</span>
                  <span>TXT {fmtBytes(item.txt_bytes)} / SRT {fmtBytes(item.srt_bytes)}</span>
                  <span>{fmtTime(item.created_at)}</span>
                </div>
              </div>
            ))}
          </div>
        )}
      </div>

      {preview && (
        <div className="modal-backdrop" onClick={() => setPreview(null)}>
          <div className="modal" style={{ maxWidth: 880, width: '92vw' }} onClick={(e) => e.stopPropagation()}>
            <div className="modal-head">
              <div style={{ fontWeight: 600, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                {preview.title}
              </div>
              <div className="toolbar">
                <div className="seg-group">
                  <button
                    className={`seg-btn ${preview.format === 'txt' ? 'active' : ''}`}
                    onClick={() => openPreview(preview.id, 'txt')}
                  >
                    TXT
                  </button>
                  <button
                    className={`seg-btn ${preview.format === 'srt' ? 'active' : ''}`}
                    onClick={() => openPreview(preview.id, 'srt')}
                  >
                    SRT
                  </button>
                </div>
                <button className="btn btn-sm" onClick={handleCopy}>复制</button>
                <a
                  className="btn btn-sm"
                  href={`/api/whisper/transcripts/${encodeURIComponent(preview.id)}?format=${preview.format}&download=1`}
                  style={{ textDecoration: 'none' }}
                >
                  下载
                </a>
                <button className="btn btn-sm btn-ghost" onClick={() => setPreview(null)}>关闭</button>
              </div>
            </div>
            <pre className="whisper-preview">{preview.content || '（空内容）'}</pre>
          </div>
        </div>
      )}
    </div>
  )
}
