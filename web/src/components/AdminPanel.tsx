import React, { useCallback, useEffect, useRef, useState } from 'react'
import { MODEL_CATEGORIES, api, fmtBytes } from '../api'
import ModelsTab from './ModelsTab'

export default function AdminPanel({
  auth,
  theme,
  setTheme,
  onLogout,
}: {
  auth: any
  theme: string
  setTheme: (fn: (t: string) => string) => void
  onLogout: () => void
}) {
  const [models, setModels] = useState<Record<string, any[]>>({})
  const [quota, setQuota] = useState<any>(null)
  const [accounts, setAccounts] = useState<any[]>([])
  const [jobs, setJobs] = useState<any[]>([])
  const [modelCatFilter, setModelCatFilter] = useState('all')
  const [modelSearch, setModelSearch] = useState('')
  const [busyMsg, setBusyMsg] = useState('')
  const [dl, setDl] = useState({ account: 'acc1', sid: '', category: 'checkpoints', filename: '', url: '', token: '' })

  const [renameTarget, setRenameTarget] = useState<any>(null)
  const [renameValue, setRenameValue] = useState('')
  const [moveTarget, setMoveTarget] = useState<any>(null)
  const [moveCategory, setMoveCategory] = useState('checkpoints')
  const [modelOpErr, setModelOpErr] = useState('')
  const [colabOAuthOpen, setColabOAuthOpen] = useState(false)
  const [colabOAuthUrl, setColabOAuthUrl] = useState('')
  const [colabOAuthCode, setColabOAuthCode] = useState('')
  const [colabOAuthErr, setColabOAuthErr] = useState('')
  const [authStatus, setAuthStatus] = useState<any>(null)

  const [pendingActions, setPendingActions] = useState<Record<string, boolean>>({})
  const pendingRef = useRef<Record<string, boolean>>({})
  const isPending = useCallback((k: string) => !!pendingActions[k], [pendingActions])

  const runAction = useCallback(async (key: string, fn: () => Promise<any>) => {
    if (pendingRef.current[key]) return
    pendingRef.current[key] = true
    setPendingActions((prev) => ({ ...prev, [key]: true }))
    try {
      return await fn()
    } finally {
      delete pendingRef.current[key]
      setPendingActions((prev) => {
        if (!prev[key]) return prev
        const next = { ...prev }
        delete next[key]
        return next
      })
    }
  }, [])

  const refreshModelsAndQuota = useCallback(async (force = true) => {
    return runAction('refresh:models', async () => {
      const qs = force ? '?refresh=1' : ''
      const [mRes, qRes] = await Promise.all([
        api(`/api/admin/drive/models${qs}`).catch(() => null),
        api(`/api/admin/drive/quota${qs}`).catch(() => null),
      ])
      if (mRes) setModels(mRes)
      if (qRes) setQuota(qRes)
    })
  }, [runAction])

  const loadAll = useCallback(async () => {
    const [accRes, mRes, qRes, jRes, stRes] = await Promise.all([
      api('/api/admin/accounts').catch(() => ({ accounts: [] })),
      api('/api/admin/drive/models').catch(() => ({})),
      api('/api/admin/drive/quota').catch(() => null),
      api('/api/admin/jobs').catch(() => []),
      api('/api/admin/auth-status').catch(() => null),
    ])
    const accList = accRes?.accounts || []
    setAccounts(accList)
    const flatOnline: any[] = []
    for (const a of accList) {
      for (const s of a.sessions || []) {
        if (!s.orphan && s.agent_online) {
          flatOnline.push({ account: a.name, sid: s.name, hardware: s.hardware || '' })
        }
      }
    }
    const preferred = flatOnline.find((x) => String(x.hardware).toUpperCase().includes('CPU')) || flatOnline[0]
    if (preferred) {
      setDl((d) => ({ ...d, account: preferred.account, sid: preferred.sid }))
    } else if (accRes?.active_account) {
      setDl((d) => ({ ...d, account: accRes.active_account, sid: '' }))
    } else if (accList.length > 0) {
      setDl((d) => ({ ...d, account: accList[0].name, sid: '' }))
    }
    if (mRes) setModels(mRes)
    if (qRes) setQuota(qRes)
    if (Array.isArray(jRes)) setJobs(jRes)
    if (stRes) setAuthStatus(stRes)
  }, [])

  useEffect(() => {
    loadAll()
  }, [loadAll])

  useEffect(() => {
    const hasRunning = jobs.some((j) => j.status === 'running')
    if (!hasRunning) return
    const t = setInterval(async () => {
      try {
        const list = await api('/api/admin/jobs')
        if (Array.isArray(list)) {
          setJobs(list)
          if (!list.some((j) => j.status === 'running')) {
            refreshModelsAndQuota(true)
          }
        }
      } catch {}
    }, 2500)
    return () => clearInterval(t)
  }, [jobs, refreshModelsAndQuota])

  async function onDownloadModel(e: React.FormEvent) {
    e.preventDefault()
    return runAction('job:download', async () => {
      try {
        const j = await api('/api/admin/drive/download', { method: 'POST', body: JSON.stringify(dl) })
        setJobs((prev) => [j, ...prev])
        setDl((d) => ({ ...d, url: '', filename: '' }))
      } catch (err: any) {
        alert(err.message)
      }
    })
  }

  async function onDeleteJob(jobId: string) {
    return runAction(`job:del:${jobId}`, async () => {
      try {
        await api(`/api/admin/jobs/${encodeURIComponent(jobId)}`, { method: 'DELETE' })
        setJobs((prev) => prev.filter((x) => x.id !== jobId))
      } catch (err: any) {
        alert(err.message)
      }
    })
  }

  async function onClearFinishedJobs(type = '') {
    return runAction('jobs:clear_dl', async () => {
      try {
        await api('/api/admin/jobs/clear-finished', {
          method: 'POST',
          body: JSON.stringify({ type }),
        })
        setJobs((prev) =>
          prev.filter((j) => {
            const finished = j.status === 'succeeded' || j.status === 'failed' || j.status === 'canceled'
            const typeMatch = !type || j.type === type
            return !(finished && typeMatch)
          }),
        )
      } catch (err: any) {
        alert(err.message)
      }
    })
  }

  async function onCancelJob(jobId: string) {
    return runAction(`job:cancel:${jobId}`, async () => {
      try {
        const j = await api(`/api/admin/jobs/${encodeURIComponent(jobId)}/cancel`, { method: 'POST' })
        setJobs((prev) => prev.map((x) => (x.id === jobId ? j : x)))
      } catch (err: any) {
        alert(err.message)
      }
    })
  }

  async function onConfirmRename(e: React.FormEvent) {
    e.preventDefault()
    if (!renameTarget) return
    return runAction('modal:rename', async () => {
      setModelOpErr('')
      setBusyMsg(`正在重命名 ${renameTarget.name}...`)
      try {
        await api(`/api/admin/drive/models/${renameTarget.id}/rename`, {
          method: 'POST',
          body: JSON.stringify({ name: renameValue.trim() }),
        })
        setRenameTarget(null)
        await refreshModelsAndQuota(true)
      } catch (err: any) {
        setModelOpErr(err.message)
      } finally {
        setBusyMsg('')
      }
    })
  }

  async function onConfirmMove(e: React.FormEvent) {
    e.preventDefault()
    if (!moveTarget) return
    return runAction('modal:move', async () => {
      setModelOpErr('')
      setBusyMsg(`正在移动 ${moveTarget.name} 到 models/${moveCategory}...`)
      try {
        await api(`/api/admin/drive/models/${moveTarget.id}/move`, {
          method: 'POST',
          body: JSON.stringify({ category: moveCategory }),
        })
        setMoveTarget(null)
        await refreshModelsAndQuota(true)
      } catch (err: any) {
        setModelOpErr(err.message)
      } finally {
        setBusyMsg('')
      }
    })
  }

  async function onStartAdminColabOAuth() {
    return runAction('admin:colab_oauth_start', async () => {
      setColabOAuthErr('')
      setColabOAuthCode('')
      setColabOAuthUrl('')
      setColabOAuthOpen(true)
      try {
        const res = await api('/api/admin/colab/oauth/start', { method: 'POST' })
        setColabOAuthUrl(res?.url || '')
      } catch (err: any) {
        setColabOAuthErr(err.message)
      }
    })
  }

  async function onCompleteAdminColabOAuth(e: React.FormEvent) {
    e.preventDefault()
    return runAction('admin:colab_oauth_complete', async () => {
      setColabOAuthErr('')
      try {
        await api('/api/admin/colab/oauth/complete', {
          method: 'POST',
          body: JSON.stringify({ code: colabOAuthCode.trim() }),
        })
        setColabOAuthOpen(false)
        await loadAll()
      } catch (err: any) {
        setColabOAuthErr(err.message)
      }
    })
  }

  async function onDeleteModel(m: any) {
    if (!confirm(`确定永久删除内置 Drive 中的模型？\n\nmodels/${m.category}/${m.name} (${fmtBytes(m.size_bytes)})\n\n删除后无法恢复。`)) return
    return runAction(`model:del:${m.id}`, async () => {
      setBusyMsg(`正在删除 ${m.name}...`)
      try {
        await api(`/api/admin/drive/models/${m.id}`, { method: 'DELETE' })
        await refreshModelsAndQuota(true)
      } catch (err: any) {
        alert(err.message)
      } finally {
        setBusyMsg('')
      }
    })
  }

  const allModels = MODEL_CATEGORIES.flatMap((cat) => (models[cat] || []).map((m) => ({ ...m, category: cat })))
  const filteredModels = allModels.filter((m) => {
    if (modelCatFilter !== 'all' && m.category !== modelCatFilter) return false
    if (modelSearch.trim() && !m.name.toLowerCase().includes(modelSearch.trim().toLowerCase())) return false
    return true
  })
  const totalModelBytes = allModels.reduce((s, m) => s + (m.size_bytes || 0), 0)
  const latestDlJob = jobs.find((j) => j.type === 'download')

  return (
    <div style={{ minHeight: '100vh', background: 'var(--bg)', color: 'var(--text)' }}>
      <header className="main-header" style={{ position: 'sticky', top: 0, zIndex: 20 }}>
        <div className="main-title">
          <span className="brand-dot" style={{ marginRight: 6 }}>A</span>
          <span>ColabUI Admin · 内置 Drive 模型管理</span>
          {quota && (
            <span className="badge" style={{ marginLeft: 8 }}>
              {fmtBytes(quota.used_bytes)} / {fmtBytes(quota.limit_bytes)}
            </span>
          )}
        </div>
        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
          {busyMsg && <span className="badge badge-amber">{busyMsg}</span>}
          <span style={{ fontSize: 12.5, color: 'var(--muted)' }}>{auth.username}</span>
          <button
            className="btn btn-sm"
            onClick={() => setTheme((t) => (t === 'dark' ? 'light' : 'dark'))}
            title="切换主题"
          >
            {theme === 'dark' ? '☀️' : '🌙'}
          </button>
          <a href="/console" className="btn btn-sm" style={{ textDecoration: 'none' }}>前往 /console</a>
          <button className="btn btn-sm btn-danger" onClick={onLogout}>退出</button>
        </div>
      </header>

      <main className="container" style={{ maxWidth: 1400, margin: '0 auto', padding: '20px 16px' }}>
        <div className="card" style={{ marginBottom: 16 }}>
          <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', marginBottom: 10, gap: 8, flexWrap: 'wrap' }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
              <h3 style={{ margin: 0 }}>主 Drive 与管理员 Colab</h3>
              {authStatus?.master_drive && (
                <span className={`badge ${authStatus.master_drive.authorized ? 'badge-green' : 'badge-red'}`}>
                  主 Drive：{authStatus.master_drive.authorized ? (authStatus.master_drive.email || '已授权') : '未授权'}
                </span>
              )}
              {authStatus?.master_colab && (
                <span className={`badge ${authStatus.master_colab.authorized ? 'badge-green' : 'badge-red'}`}>
                  管理员 Colab：{authStatus.master_colab.authorized ? (authStatus.master_colab.email || authStatus.master_colab.account || '已授权') : '未授权'}
                </span>
              )}
            </div>
            <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
              <a className="btn btn-sm" href="/auth/google/bind-master-drive" style={{ textDecoration: 'none' }}>
                授权主 Drive
              </a>
              <button
                className="btn btn-sm btn-primary"
                type="button"
                disabled={isPending('admin:colab_oauth_start')}
                onClick={onStartAdminColabOAuth}
              >
                {isPending('admin:colab_oauth_start') ? '获取中...' : '授权管理员 Colab'}
              </button>
              <button className="btn btn-sm" type="button" onClick={() => loadAll()}>刷新会话</button>
            </div>
          </div>
          {(() => {
            const allSessions: any[] = []
            for (const a of accounts) {
              for (const s of a.sessions || []) {
                if (!s.orphan) allSessions.push({ account: a.name, ...s })
              }
            }
            if (allSessions.length === 0) {
              return <div style={{ fontSize: 13, color: 'var(--muted)' }}>当前主账号暂无活跃会话；离线下载将默认自动启动临时 CPU 容器，完成后自动销毁。</div>
            }
            return (
              <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(260px, 1fr))', gap: 10 }}>
                {allSessions.map((s) => {
                  const selected = dl.account === s.account && dl.sid === s.name
                  return (
                    <div
                      key={`${s.account}/${s.name}`}
                      className="session-card"
                      style={{ borderColor: selected ? 'var(--accent)' : undefined }}
                    >
                      <div className="session-head">
                        <div className="session-title">
                          <span style={{ fontWeight: 600 }}>{s.account}/{s.name}</span>
                          <span className="badge">{s.hardware}</span>
                          <span className={`badge ${s.agent_online ? 'badge-green' : 'badge-amber'}`}>
                            {s.agent_online ? 'Agent 在线' : '离线'}
                          </span>
                        </div>
                      </div>
                      <div className="session-meta" style={{ marginBottom: 8 }}>
                        <span>
                          {s.telemetry?.disk_free_gb > 0
                            ? `剩余磁盘 ${s.telemetry.disk_free_gb.toFixed(1)} GB`
                            : (s.agent_online ? '可用作上传会话' : '等待 Agent 上线')}
                        </span>
                      </div>
                      <button
                        type="button"
                        className={`btn btn-sm ${selected ? 'btn-primary' : ''}`}
                        style={{ width: '100%' }}
                        disabled={!s.agent_online}
                        onClick={() => setDl((d) => ({ ...d, account: s.account, sid: s.name }))}
                      >
                        {selected ? '已选为上传会话' : '设为上传会话'}
                      </button>
                    </div>
                  )
                })}
              </div>
            )
          })()}
        </div>

        <ModelsTab
          mode="admin"
          models={models}
          allModels={allModels}
          filteredModels={filteredModels}
          totalModelBytes={totalModelBytes}
          modelCatFilter={modelCatFilter}
          setModelCatFilter={setModelCatFilter}
          modelSearch={modelSearch}
          setModelSearch={setModelSearch}
          refreshModelsAndQuota={refreshModelsAndQuota}
          onOpenRename={(m: any) => { setModelOpErr(''); setRenameTarget(m); setRenameValue(m.name) }}
          onOpenMove={(m: any) => { setModelOpErr(''); setMoveTarget(m); setMoveCategory(m.category) }}
          onDeleteModel={onDeleteModel}
          accounts={accounts}
          dl={dl}
          setDl={setDl}
          onDownloadModel={onDownloadModel}
          latestDlJob={latestDlJob}
          dlJobs={jobs.filter((j) => j.type === 'download')}
          onCancelJob={onCancelJob}
          onDeleteJob={onDeleteJob}
          onClearFinishedJobs={onClearFinishedJobs}
          isPending={isPending}
        />
      </main>

      {renameTarget && (
        <div className="modal-backdrop" onClick={() => setRenameTarget(null)}>
          <form className="modal" onClick={(e) => e.stopPropagation()} onSubmit={onConfirmRename}>
            <h3 style={{ marginTop: 0 }}>重命名内置模型</h3>
            <div className="field">
              <label>原文件名：<code>{renameTarget.name}</code></label>
              <input value={renameValue} onChange={(e) => setRenameValue(e.target.value)} required autoFocus />
            </div>
            {modelOpErr && <div className="err-text" style={{ marginBottom: 10 }}>{modelOpErr}</div>}
            <div style={{ display: 'flex', justifyContent: 'flex-end', gap: 8 }}>
              <button type="button" className="btn btn-sm" onClick={() => setRenameTarget(null)}>取消</button>
              <button type="submit" className="btn btn-sm btn-primary" disabled={isPending('modal:rename')}>
                {isPending('modal:rename') ? '保存中...' : '保存'}
              </button>
            </div>
          </form>
        </div>
      )}

      {moveTarget && (
        <div className="modal-backdrop" onClick={() => setMoveTarget(null)}>
          <form className="modal" onClick={(e) => e.stopPropagation()} onSubmit={onConfirmMove}>
            <h3 style={{ marginTop: 0 }}>移动内置模型分类</h3>
            <div className="field">
              <label>文件：<code>{moveTarget.name}</code></label>
              <select value={moveCategory} onChange={(e) => setMoveCategory(e.target.value)}>
                {MODEL_CATEGORIES.map((c) => <option key={c} value={c}>models/{c}</option>)}
              </select>
            </div>
            {modelOpErr && <div className="err-text" style={{ marginBottom: 10 }}>{modelOpErr}</div>}
            <div style={{ display: 'flex', justifyContent: 'flex-end', gap: 8 }}>
              <button type="button" className="btn btn-sm" onClick={() => setMoveTarget(null)}>取消</button>
              <button type="submit" className="btn btn-sm btn-primary" disabled={isPending('modal:move')}>
                {isPending('modal:move') ? '移动中...' : '确认移动'}
              </button>
            </div>
          </form>
        </div>
      )}

      {colabOAuthOpen && (
        <div className="modal-backdrop" onClick={() => setColabOAuthOpen(false)}>
          <form className="modal" onClick={(e) => e.stopPropagation()} onSubmit={onCompleteAdminColabOAuth}>
            <h3 style={{ marginTop: 0 }}>授权管理员 Colab 算力</h3>
            <div className="hint" style={{ marginBottom: 10 }}>
              1. 打开下方链接并授权 Google 账号；2. 将回调页显示的授权码粘贴到输入框提交。
            </div>
            {colabOAuthUrl && (
              <div className="field">
                <a className="btn btn-sm" href={colabOAuthUrl} target="_blank" rel="noreferrer" style={{ textDecoration: 'none' }}>
                  打开 Google 授权页 ↗
                </a>
              </div>
            )}
            <div className="field">
              <label>授权码</label>
              <input
                value={colabOAuthCode}
                onChange={(e) => setColabOAuthCode(e.target.value)}
                placeholder="粘贴授权码..."
                required
              />
            </div>
            {colabOAuthErr && <div className="err-text" style={{ marginBottom: 8 }}>{colabOAuthErr}</div>}
            <div style={{ display: 'flex', justifyContent: 'flex-end', gap: 8 }}>
              <button type="button" className="btn btn-sm" onClick={() => setColabOAuthOpen(false)}>取消</button>
              <button type="submit" className="btn btn-sm btn-primary" disabled={isPending('admin:colab_oauth_complete') || !colabOAuthCode.trim()}>
                {isPending('admin:colab_oauth_complete') ? '提交中...' : '完成授权'}
              </button>
            </div>
          </form>
        </div>
      )}
    </div>
  )
}
