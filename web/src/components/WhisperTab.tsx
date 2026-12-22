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

type WhisperSection = 'env' | 'create' | 'tasks' | 'models'

const SECTION_TITLE: Record<WhisperSection, string> = {
  env: '环境配置',
  create: '新建任务',
  tasks: '任务列表',
  models: '模型导入',
}

const PRESET_MODELS = [
  { name: 'large-v3-turbo', desc: '首选通用模型，速度极快、中英术语准确，T4 仅占 ~2.5 GB 显存' },
  { name: 'large-v3', desc: '最高多语言精度与标点稳定度，适合长教学视频精转' },
  { name: 'medium', desc: '轻量均衡模型，资源占用更低' },
  { name: 'small', desc: '极速转写模型，适合快速草稿' },
]

function fmtDur(sec?: number): string {
  if (!sec || sec <= 0) return '0s'
  const s = Math.floor(sec)
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const r = s % 60
  if (h > 0) return `${h}:${String(m).padStart(2, '0')}:${String(r).padStart(2, '0')}`
  return `${m}:${String(r).padStart(2, '0')}`
}

export default function WhisperTab({
  accounts,
  section,
  onSwitchSection,
}: {
  accounts: any[]
  section: WhisperSection
  onSwitchSection?: (sec: WhisperSection) => void
}) {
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
  const [customModel, setCustomModel] = useState('')
  const [computeType, setComputeType] = useState('float16')
  const [language, setLanguage] = useState('zh')
  const [vadFilter, setVadFilter] = useState(true)
  const [initialPrompt, setInitialPrompt] = useState('以下是技术教学视频，包含中文和英文专业术语，请使用简体中文和准确标点。')

  const [submitting, setSubmitting] = useState(false)
  const [setupBusy, setSetupBusy] = useState(false)
  const [setupBusyKey, setSetupBusyKey] = useState('')
  const [biliCookieInput, setBiliCookieInput] = useState('')
  const [biliCookieStatus, setBiliCookieStatus] = useState<{ configured: boolean; updated_at?: string }>({ configured: false })
  const [biliCookieBusy, setBiliCookieBusy] = useState(false)
  const [msg, setMsg] = useState('')
  const [tasks, setTasks] = useState<WhisperTask[]>([])
  const [transcripts, setTranscripts] = useState<TranscriptMeta[]>([])
  const [driveAssets, setDriveAssets] = useState<{
    models: { id: string; name: string; size_bytes: number }[]
    wheels: { id: string; name: string; size_bytes: number }[]
  }>({ models: [], wheels: [] })
  const [expandedLogId, setExpandedLogId] = useState<string | null>(null)
  const [errorModal, setErrorModal] = useState<{ title: string; error: string } | null>(null)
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
      const [res, ck] = await Promise.all([
        api<{ models: any[]; wheels: any[] }>('/api/whisper/drive-assets'),
        api<{ configured: boolean; updated_at?: string }>('/api/whisper/bili-cookie'),
      ])
      setDriveAssets({ models: res.models || [], wheels: res.wheels || [] })
      setBiliCookieStatus(ck || { configured: false })
    } catch {
      // ignore
    }
  }

  async function saveBiliCookie(clear = false) {
    setBiliCookieBusy(true)
    setMsg('')
    try {
      const res = await api<{ ok: boolean; configured: boolean }>('/api/whisper/bili-cookie', {
        method: 'POST',
        body: JSON.stringify({ cookie: clear ? '' : biliCookieInput.trim() }),
      })
      setBiliCookieStatus({ configured: !!res.configured, updated_at: new Date().toISOString() })
      setBiliCookieInput('')
      setMsg(clear ? '已清除 B 站 Cookie' : '已保存 B 站 Cookie（yt-dlp 下载将自动携带）')
    } catch (err: any) {
      setMsg(`保存失败：${err.message}`)
    } finally {
      setBiliCookieBusy(false)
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

  useEffect(() => {
    refresh()
    refreshDriveAssets()
    const timer = setInterval(refresh, 3000)
    return () => clearInterval(timer)
  }, [])

  const cachedModelNames = useMemo(
    () => new Set(driveAssets.models.map((m) => m.name.replace(/\.tar\.gz$/, ''))),
    [driveAssets.models],
  )

  async function handleSetupForSession(account: string, sid: string, installDeps: boolean, targetModel: string) {
    const key = `${account}/${sid}`
    setSetupBusy(true)
    setSetupBusyKey(key)
    setMsg('')
    try {
      await api(`/api/whisper/session/${encodeURIComponent(account)}/${encodeURIComponent(sid)}/setup`, {
        method: 'POST',
        body: JSON.stringify({ install_deps: installDeps, model: targetModel.trim() }),
      })
      setMsg(`已下发安装任务到 ${key}，可在「任务列表」查看实时进度`)
      await refresh()
      onSwitchSection?.('tasks')
    } catch (err: any) {
      setMsg(`操作失败：${err.message}`)
    } finally {
      setSetupBusy(false)
      setSetupBusyKey('')
    }
  }

  async function handleSetup(installDeps: boolean, targetModel: string) {
    if (!selectedKey) {
      setMsg('请先启动一个 Go Agent 在线的 Colab 会话')
      return
    }
    const [account, sid] = selectedKey.split('/')
    return handleSetupForSession(account, sid, installDeps, targetModel)
  }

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
        setMsg('已提交 B 站音频转写任务')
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
      onSwitchSection?.('tasks')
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

  async function copyText(text: string) {
    try {
      await navigator.clipboard.writeText(text)
      setMsg('已复制到剪贴板')
    } catch {
      setMsg('复制失败，请手动全选复制')
    }
  }

  const statusBadge = (status: WhisperTask['status']) => {
    switch (status) {
      case 'completed':
        return <span className="badge badge-green">已完成</span>
      case 'running':
        return <span className="badge badge-blue">运行中</span>
      case 'queued':
        return <span className="badge badge-amber">排队中</span>
      case 'canceled':
        return <span className="badge badge-amber">已取消</span>
      default:
        return <span className="badge badge-red">失败</span>
    }
  }

  return (
    <div className="whisper-stack">
      {/* 公共顶栏：当前板块标题 + 目标在线会话 */}
      <div className="card" style={{ padding: '14px 20px' }}>
        <div className="flex-between">
          <div style={{ display: 'flex', alignItems: 'center', gap: 10 }}>
            <h2 style={{ margin: 0, fontSize: 16 }}>Faster-Whisper · {SECTION_TITLE[section]}</h2>
            <span className="badge">
              {onlineSessions.length > 0 ? `${onlineSessions.length} 个在线会话` : '无在线会话'}
            </span>
          </div>
          <div className="toolbar">
            <select
              className="select-inline"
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
            <button
              className="btn btn-sm"
              onClick={() => {
                refresh()
                refreshDriveAssets()
              }}
            >
              刷新
            </button>
          </div>
        </div>
        {msg && <div className="hint" style={{ marginTop: 10 }}>{msg}</div>}
      </div>

      {/* 1. 环境配置 */}
      {section === 'env' && (() => {
        const allSessions = (accounts || []).flatMap((a: any) =>
          (a.sessions || [])
            .filter((s: any) => !s.orphan)
            .map((s: any) => ({
              key: `${a.name}/${s.name}`,
              account: a.name,
              sid: s.name,
              hardware: s.hardware || 'Unknown',
              agentOnline: !!s.agent_online,
              telemetry: s.telemetry || null,
            })),
        )
        return (
          <div className="card">
            <div className="flex-between" style={{ marginBottom: 14 }}>
              <div>
                <h3 style={{ margin: 0 }}>会话环境安装（仅安装环境，不下载模型）</h3>
                <div className="hint" style={{ marginTop: 4 }}>
                  依赖包（<code>faster-whisper + yt-dlp + nvidia-cublas-cu12</code>）缓存于主 Drive 的{' '}
                  <code>AI_Studio/whisper/wheels/</code>，每个会话可独立安装恢复。
                </div>
              </div>
              <button className="btn btn-sm btn-ghost" onClick={refreshDriveAssets}>
                检查缓存
              </button>
            </div>

            {allSessions.length === 0 ? (
              <div style={{ color: 'var(--muted)', fontSize: 13.5, padding: '20px 0', textAlign: 'center' }}>
                当前暂无活跃 Colab 会话，请先在「账号与会话」中新建会话。
              </div>
            ) : (
              <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(290px, 1fr))', gap: 12, marginBottom: 14 }}>
                {allSessions.map((s) => (
                  <div className="session-card" key={s.key}>
                    <div className="session-head">
                      <div className="session-title">
                        <span style={{ fontWeight: 600 }}>{s.key}</span>
                        <span className="badge">{s.hardware}</span>
                        {s.agentOnline ? (
                          <span className="badge badge-green">Agent 在线</span>
                        ) : (
                          <span className="badge badge-amber">Agent 离线</span>
                        )}
                      </div>
                    </div>
                    <div className="session-meta" style={{ marginBottom: 10 }}>
                      {s.telemetry && s.telemetry.disk_total_gb > 0 ? (
                        <span>
                          磁盘剩余 {s.telemetry.disk_free_gb.toFixed(1)} / {s.telemetry.disk_total_gb.toFixed(1)} GB
                        </span>
                      ) : (
                        <span>{s.agentOnline ? '已连接，可下发环境安装任务' : '等待 Agent 上线'}</span>
                      )}
                    </div>
                    <button
                      className="btn btn-sm btn-primary"
                      style={{ width: '100%' }}
                      disabled={!s.agentOnline || (setupBusy && setupBusyKey === s.key)}
                      onClick={() => handleSetupForSession(s.account, s.sid, true, '')}
                    >
                      {setupBusy && setupBusyKey === s.key ? '下发中...' : '安装环境（不安装模型）'}
                    </button>
                  </div>
                ))}
              </div>
            )}

            <div className="session-card">
              <div className="session-head">
                <div className="session-title">
                  <span style={{ fontWeight: 600 }}>主 Drive 依赖库缓存</span>
                  {driveAssets.wheels.length > 0 ? (
                    <span className="badge badge-green">已缓存</span>
                  ) : (
                    <span className="badge badge-amber">未缓存（首次安装后自动上传）</span>
                  )}
                </div>
              </div>
              <div className="session-meta">
                {driveAssets.wheels.length > 0 ? (
                  driveAssets.wheels.map((w) => (
                    <span key={w.id}>
                      {w.name} ({fmtBytes(w.size_bytes)})
                    </span>
                  ))
                ) : (
                  <span>路径：AI_Studio/whisper/wheels/whisper_wheels.tar.gz</span>
                )}
              </div>
            </div>

            <div className="hint" style={{ marginTop: 12 }}>
              提示：Colab CUDA 13 镜像会自动补装 <code>nvidia-cublas-cu12</code> 并注入 <code>LD_LIBRARY_PATH</code>，同时使用 <code>ffmpeg</code> 解码音频以兼容 Python 3.13。
            </div>
          </div>
        )
      })()}

      {section === 'env' && (
        <div className="card">
          <div className="flex-between" style={{ marginBottom: 12 }}>
            <div>
              <h3 style={{ margin: 0 }}>B 站 Cookie（解决 412 风控）</h3>
              <div className="hint" style={{ marginTop: 4 }}>
                Colab 机房 IP 请求 B 站常触发 <code>HTTP 412</code>。填入浏览器复制的 Cookie 字符串（如 <code>SESSDATA=...; buvid3=...</code>）或 Netscape <code>cookies.txt</code>，保存后自动供 <code>yt-dlp</code> 使用（不回显明文）。
              </div>
            </div>
            <div className="toolbar">
              {biliCookieStatus.configured ? (
                <span className="badge badge-green">已配置</span>
              ) : (
                <span className="badge">未配置</span>
              )}
              {biliCookieStatus.configured && (
                <button className="btn btn-sm btn-danger" disabled={biliCookieBusy} onClick={() => saveBiliCookie(true)}>
                  清除
                </button>
              )}
            </div>
          </div>

          <div className="flex-between" style={{ gap: 10 }}>
            <input
              type="password"
              style={{ flex: 1 }}
              placeholder="粘贴浏览器 Cookie（至少包含 SESSDATA 与 buvid3）或 Netscape cookies.txt 内容"
              value={biliCookieInput}
              onChange={(e) => setBiliCookieInput(e.target.value)}
            />
            <button
              className="btn btn-primary"
              disabled={biliCookieBusy || !biliCookieInput.trim()}
              onClick={() => saveBiliCookie(false)}
            >
              {biliCookieBusy ? '保存中...' : '保存 Cookie'}
            </button>
          </div>
        </div>
      )}

      {/* 2. 新建任务 */}
      {section === 'create' && (
        <div className="card">
          <div className="flex-between" style={{ marginBottom: 16 }}>
            <div>
              <h3 style={{ margin: 0 }}>新建转写任务</h3>
              <div className="hint" style={{ marginTop: 4 }}>
                支持粘贴 B 站链接（Colab 端 <code>yt-dlp</code> 直接下载音频）或上传本地音视频，结果自动保存到服务器。
              </div>
            </div>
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

          <form onSubmit={handleSubmit}>
            {sourceMode === 'url' ? (
              <div className="whisper-field" style={{ marginBottom: 14 }}>
                <label>视频链接</label>
                <input
                  type="url"
                  placeholder="粘贴 B 站视频链接，例如 https://www.bilibili.com/video/BV..."
                  value={videoUrl}
                  onChange={(e) => setVideoUrl(e.target.value)}
                  required
                />
                <div className="hint" style={{ marginTop: 6 }}>
                  推荐方式：直接由 Colab 拉取音轨，绕过公网代理 100 MB 上传限制。
                </div>
              </div>
            ) : (
              <div className="whisper-field" style={{ marginBottom: 14 }}>
                <label>媒体文件</label>
                <input
                  ref={fileRef}
                  type="file"
                  accept="audio/*,video/*,.mp4,.mkv,.webm,.mov,.mp3,.m4a,.wav,.flac"
                  onChange={(e) => setFile(e.target.files?.[0] || null)}
                  required
                />
                <div className="hint" style={{ marginTop: 6 }}>
                  {file ? `已选：${file.name}（${fmtBytes(file.size)}）` : '支持常见音视频格式；大视频建议优先传音频或使用 B 站链接。'}
                </div>
              </div>
            )}

            <div className="whisper-params">
              <div className="whisper-field">
                <label>模型</label>
                <select value={model} onChange={(e) => setModel(e.target.value)}>
                  {PRESET_MODELS.map((m) => (
                    <option key={m.name} value={m.name}>
                      {m.name}
                      {cachedModelNames.has(m.name) ? ' (Drive已缓存)' : ''}
                    </option>
                  ))}
                </select>
              </div>
              <div className="whisper-field">
                <label>计算精度</label>
                <select value={computeType} onChange={(e) => setComputeType(e.target.value)}>
                  <option value="float16">float16（T4 推荐）</option>
                  <option value="int8_float16">int8_float16（省显存）</option>
                  <option value="int8">int8</option>
                </select>
              </div>
              <div className="whisper-field">
                <label>识别语言</label>
                <select value={language} onChange={(e) => setLanguage(e.target.value)}>
                  <option value="zh">中文（zh）</option>
                  <option value="auto">自动检测</option>
                  <option value="en">英文（en）</option>
                  <option value="ja">日文（ja）</option>
                </select>
              </div>
            </div>

            <div className="whisper-field" style={{ marginBottom: 14 }}>
              <label>初始提示词（可选）</label>
              <input
                placeholder="例如课程专有名词、中英术语提示"
                value={initialPrompt}
                onChange={(e) => setInitialPrompt(e.target.value)}
              />
            </div>

            <div className="flex-between">
              <label className="whisper-check">
                <input type="checkbox" checked={vadFilter} onChange={(e) => setVadFilter(e.target.checked)} />
                <span>VAD 过滤静音片段（减少空白段幻觉）</span>
              </label>
              <button className="btn btn-primary" type="submit" disabled={submitting || !selectedKey}>
                {submitting ? '提交中...' : '开始转写'}
              </button>
            </div>
          </form>
        </div>
      )}

      {/* 3. 任务列表 + 已保存文本 */}
      {section === 'tasks' && (
        <>
          <div className="card">
            <div className="flex-between" style={{ marginBottom: 12 }}>
              <h3 style={{ margin: 0 }}>执行任务</h3>
              <span className="hint">{tasks.length} 条</span>
            </div>
            {tasks.length === 0 ? (
              <div className="hint">暂无任务，可前往左侧「新建任务」或「环境配置」发起。</div>
            ) : (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
                {tasks.map((t) => (
                  <div key={t.id} className="session-card">
                    <div className="session-head">
                      <div className="session-title">
                        <span style={{ fontWeight: 600, wordBreak: 'break-all' }}>{t.title}</span>
                        {statusBadge(t.status)}
                        <span className="badge">
                          {t.source_type === 'url' ? 'yt-dlp' : t.source_type === 'setup' ? '环境/模型' : '上传'}
                        </span>
                      </div>
                      <div className="toolbar">
                        {t.error && (
                          <button
                            className="btn btn-sm btn-danger"
                            onClick={() => setErrorModal({ title: t.title, error: t.error || '' })}
                          >
                            查看错误
                          </button>
                        )}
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
                        {t.status === 'completed' && t.source_type !== 'setup' && (
                          <button className="btn btn-sm btn-primary" onClick={() => openPreview(t.id, 'txt')}>
                            查看文本
                          </button>
                        )}
                      </div>
                    </div>
                    <div className="session-meta">
                      <span>{t.account}/{t.sid}</span>
                      {t.model && (
                        <span>
                          {t.model}
                          {t.source_type !== 'setup' ? ` · ${t.compute_type} · ${t.language}` : ''}
                        </span>
                      )}
                      {t.stage && <span>{t.stage}</span>}
                      {t.duration ? <span>时长 {fmtDur(t.duration)}</span> : null}
                      <span>{fmtTime(t.created_at)}</span>
                    </div>
                    {(t.status === 'running' || t.status === 'queued') && (
                      <div className="progress-bar" style={{ marginTop: 8 }}>
                        <div className="progress-fill" style={{ width: `${Math.max(3, Math.min(100, t.pct || 0))}%` }} />
                      </div>
                    )}
                    {expandedLogId === t.id && <pre className="whisper-log">{t.logs || '暂无日志'}</pre>}
                  </div>
                ))}
              </div>
            )}
          </div>

          <div className="card">
            <div className="flex-between" style={{ marginBottom: 12 }}>
              <h3 style={{ margin: 0 }}>已保存文本（服务器本地）</h3>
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
        </>
      )}

      {/* 4. 模型导入 */}
      {section === 'models' && (
        <>
          <div className="card">
            <div className="flex-between" style={{ marginBottom: 14 }}>
              <div>
                <h3 style={{ margin: 0 }}>模型导入与缓存（主 Drive）</h3>
                <div className="hint" style={{ marginTop: 4 }}>
                  点击导入会将模型拉取到当前会话并自动打包缓存至 <code>AI_Studio/whisper/models/</code>；已缓存模型直接从主 Drive 恢复。
                </div>
              </div>
              <button className="btn btn-sm" onClick={refreshDriveAssets}>刷新 Drive 缓存</button>
            </div>

            <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
              {PRESET_MODELS.map((m) => {
                const cached = driveAssets.models.find((f) => f.name === `${m.name}.tar.gz`)
                return (
                  <div key={m.name} className="session-card">
                    <div className="session-head">
                      <div className="session-title">
                        <span style={{ fontWeight: 600 }}>{m.name}</span>
                        {cached ? (
                          <span className="badge badge-green">Drive 已缓存 · {fmtBytes(cached.size_bytes)}</span>
                        ) : (
                          <span className="badge">未缓存</span>
                        )}
                      </div>
                      <button
                        className={`btn btn-sm ${cached ? '' : 'btn-primary'}`}
                        disabled={setupBusy || !selectedKey}
                        onClick={() => handleSetup(false, m.name)}
                      >
                        {cached ? '拉取到当前会话' : '下载并缓存到 Drive'}
                      </button>
                    </div>
                    <div className="session-meta">
                      <span>{m.desc}</span>
                    </div>
                  </div>
                )
              })}
            </div>
          </div>

          <div className="card">
            <h3 style={{ margin: '0 0 10px' }}>导入自定义模型（HuggingFace / CTranslate2）</h3>
            <div className="flex-between" style={{ gap: 10 }}>
              <input
                style={{ flex: 1 }}
                placeholder="输入模型名，例如 distil-large-v3 或 Systran/faster-whisper-large-v3"
                value={customModel}
                onChange={(e) => setCustomModel(e.target.value)}
              />
              <button
                className="btn btn-primary"
                disabled={setupBusy || !selectedKey || !customModel.trim()}
                onClick={() => handleSetup(false, customModel)}
              >
                导入并缓存
              </button>
            </div>
          </div>
        </>
      )}

      {/* 错误详情弹窗 */}
      {errorModal && (
        <div className="modal-backdrop" onClick={() => setErrorModal(null)}>
          <div className="modal" style={{ maxWidth: 760, width: '92vw' }} onClick={(e) => e.stopPropagation()}>
            <div className="modal-head">
              <div style={{ fontWeight: 600, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                错误详情 · {errorModal.title}
              </div>
              <div className="toolbar">
                <button className="btn btn-sm" onClick={() => copyText(errorModal.error)}>复制</button>
                <button className="btn btn-sm btn-ghost" onClick={() => setErrorModal(null)}>关闭</button>
              </div>
            </div>
            <pre className="whisper-preview" style={{ color: 'var(--red-fg, #e5484d)' }}>{errorModal.error}</pre>
          </div>
        </div>
      )}

      {/* 文本预览弹窗 */}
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
                <button className="btn btn-sm" onClick={() => copyText(preview.content)}>复制</button>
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
