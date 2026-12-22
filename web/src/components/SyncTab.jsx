import React, { useCallback, useEffect, useState } from 'react'
import { MODEL_CATEGORIES, api, fmtBytes } from '../api'

export default function SyncTab({
  accounts,
  allModels,
  syncCat,
  setSyncCat,
  syncChecked,
  setSyncChecked,
  syncSessionKey,
  setSyncSessionKey,
  sessionModels,
  sessionModelsLoading,
  sessionModelsErr,
  loadSessionModels,
  refreshModelsAndQuota,
  onEnqueueSync,
  onPushSessionModels,
  onDeleteSessionModel,
  syncTasks,
  onCancelSyncTask,
  onClearSyncTasks,
}) {
  const [driveWorkflows, setDriveWorkflows] = useState([])
  const [driveWfLoading, setDriveWfLoading] = useState(false)
  const [sessionWorkflows, setSessionWorkflows] = useState([])
  const [sessionWfLoading, setSessionWfLoading] = useState(false)
  const [wfBusy, setWfBusy] = useState('')
  const [wfErr, setWfErr] = useState('')

  const loadDriveWorkflows = useCallback(async () => {
    setDriveWfLoading(true)
    setWfErr('')
    try {
      const res = await api('/api/drive/workflows')
      setDriveWorkflows(Array.isArray(res?.files) ? res.files : [])
    } catch (err) {
      setWfErr(err.message)
    } finally {
      setDriveWfLoading(false)
    }
  }, [])

  const loadSessionWorkflows = useCallback(async (key) => {
    if (!key) {
      setSessionWorkflows([])
      return
    }
    const [acc, sid] = key.split('/')
    setSessionWfLoading(true)
    setWfErr('')
    try {
      const res = await api(`/api/sync/session/${encodeURIComponent(acc)}/${encodeURIComponent(sid)}/workflows`)
      setSessionWorkflows(Array.isArray(res?.files) ? res.files : [])
    } catch (err) {
      setSessionWorkflows([])
      setWfErr(err.message)
    } finally {
      setSessionWfLoading(false)
    }
  }, [])

  useEffect(() => {
    loadDriveWorkflows()
  }, [loadDriveWorkflows])

  useEffect(() => {
    loadSessionWorkflows(syncSessionKey)
  }, [syncSessionKey, loadSessionWorkflows])

  async function onPullWorkflows(files = null, overwrite = true) {
    if (!syncSessionKey) return
    const [acc, sid] = syncSessionKey.split('/')
    setWfBusy(files ? `正在拉取 ${files[0]}...` : '正在从主盘拉取全部工作流...')
    setWfErr('')
    try {
      const res = await api(`/api/sync/session/${encodeURIComponent(acc)}/${encodeURIComponent(sid)}/workflows/pull`, {
        method: 'POST',
        body: JSON.stringify({ files: files || [], overwrite }),
      })
      const pulled = res?.data?.pulled ?? 0
      const skipped = res?.data?.skipped ?? 0
      await loadSessionWorkflows(syncSessionKey)
      if (!files) {
        alert(`工作流拉取完成：拉取 ${pulled} 个${skipped > 0 ? `，跳过未变更 ${skipped} 个` : ''}`)
      }
    } catch (err) {
      setWfErr(err.message)
    } finally {
      setWfBusy('')
    }
  }

  async function onArchiveWorkflows(files = null) {
    if (!syncSessionKey) return
    const [acc, sid] = syncSessionKey.split('/')
    setWfBusy(files ? `正在存档 ${files[0]} 到主盘...` : '正在存档全部本地工作流到主盘...')
    setWfErr('')
    try {
      const res = await api(`/api/sync/session/${encodeURIComponent(acc)}/${encodeURIComponent(sid)}/workflows/archive`, {
        method: 'POST',
        body: JSON.stringify({ files: files || [] }),
      })
      const archived = res?.data?.archived ?? 0
      await Promise.all([loadDriveWorkflows(), loadSessionWorkflows(syncSessionKey)])
      if (!files) {
        alert(`工作流存档完成：已上传/更新 ${archived} 个工作流到主盘 AI_Studio/workflows/`)
      }
    } catch (err) {
      setWfErr(err.message)
    } finally {
      setWfBusy('')
    }
  }

  const onlineSessions = accounts.flatMap((a) =>
    (a.sessions || [])
      .filter((s) => !s.orphan && s.agent_online)
      .map((s) => ({
        key: `${a.name}/${s.name}`,
        label: `${a.name} / 会话 ${s.name} (${s.hardware}${s.telemetry?.disk_free_gb ? ` · 剩余 ${s.telemetry.disk_free_gb.toFixed(1)} GB` : ''})`,
        session: s,
      }))
  )
  const leftModels = allModels.filter((m) => syncCat === 'all' || m.category === syncCat)
  const rightModels = MODEL_CATEGORIES.flatMap((cat) =>
    (sessionModels[cat] || []).map((m) => ({ ...m, category: cat }))
  ).filter((m) => syncCat === 'all' || m.category === syncCat)
  const leftSet = new Set(allModels.map((m) => `${m.category}/${m.name}`))
  const rightSet = new Set(
    MODEL_CATEGORIES.flatMap((cat) => (sessionModels[cat] || []).map((m) => `${cat}/${m.name}`))
  )
  const checkedList = leftModels.filter((m) => syncChecked[m.id])
  const unarchivedLocalModels = rightModels.filter((m) => !leftSet.has(`${m.category}/${m.name}`))

  const driveWfSet = new Set(driveWorkflows.map((f) => f.rel_path))
  const sessionWfSet = new Set(sessionWorkflows.map((f) => f.rel_path))

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
      <div className="pill-bar" style={{ marginBottom: 0 }}>
        <button className={`pill ${syncCat === 'all' ? 'active' : ''}`} onClick={() => setSyncCat('all')}>
          全部分类
        </button>
        {MODEL_CATEGORIES.map((cat) => (
          <button key={cat} className={`pill ${syncCat === cat ? 'active' : ''}`} onClick={() => setSyncCat(cat)}>
            {cat}
          </button>
        ))}
      </div>

      <div className="grid-2">
        <div className="card">
          <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', marginBottom: 12, gap: 8, flexWrap: 'wrap' }}>
            <h2 style={{ margin: 0 }}>主仓库模型文件夹 (Drive)</h2>
            <div style={{ display: 'flex', gap: 8, flex: '0 0 auto' }}>
              <button
                className="btn btn-sm btn-primary"
                disabled={!syncSessionKey || checkedList.length === 0}
                onClick={() => onEnqueueSync(checkedList)}
              >
                同步选中项 ({checkedList.length}) →
              </button>
              <button className="btn btn-sm" onClick={refreshModelsAndQuota}>刷新</button>
            </div>
          </div>

          {leftModels.length === 0 ? (
            <div style={{ color: 'var(--muted)', fontSize: 13, padding: '20px 0', textAlign: 'center' }}>
              当前分类下主仓库暂无模型
            </div>
          ) : (
            leftModels.map((m) => {
              const already = rightSet.has(`${m.category}/${m.name}`)
              return (
                <div className="file-row" key={m.id}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 10, minWidth: 0, flex: 1 }}>
                    <input
                      type="checkbox"
                      style={{ width: 16, height: 16, flex: '0 0 auto' }}
                      checked={!!syncChecked[m.id]}
                      onChange={(e) => setSyncChecked((prev) => ({ ...prev, [m.id]: e.target.checked }))}
                    />
                    <div className="file-info">
                      <div className="file-name">
                        {m.name}
                        {already && <span className="badge badge-green" style={{ marginLeft: 8 }}>已同步</span>}
                      </div>
                      <div className="file-sub">
                        <span className="badge">models/{m.category}</span>
                        <span>{fmtBytes(m.size_bytes)}</span>
                      </div>
                    </div>
                  </div>
                  <div className="file-actions">
                    <button
                      className="btn btn-sm btn-primary"
                      disabled={!syncSessionKey}
                      onClick={() => onEnqueueSync([m])}
                    >
                      同步 →
                    </button>
                  </div>
                </div>
              )
            })
          )}
        </div>

        <div className="card">
          <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', marginBottom: 12, gap: 8, flexWrap: 'wrap' }}>
            <h2 style={{ margin: 0 }}>会话模型文件夹</h2>
            <div style={{ display: 'flex', gap: 8, flex: '0 0 auto', alignItems: 'center', flexWrap: 'wrap' }}>
              <select
                style={{ minWidth: 210, padding: '5px 8px' }}
                value={syncSessionKey}
                onChange={(e) => {
                  setSyncSessionKey(e.target.value)
                  loadSessionModels(e.target.value)
                }}
              >
                {onlineSessions.length === 0 && <option value="">暂无在线会话 (请先在账号列表创建)</option>}
                {onlineSessions.map((o) => (
                  <option key={o.key} value={o.key}>{o.label}</option>
                ))}
              </select>
              {unarchivedLocalModels.length > 0 && (
                <button
                  className="btn btn-sm btn-primary"
                  disabled={!syncSessionKey}
                  onClick={() => onPushSessionModels(unarchivedLocalModels)}
                >
                  ← 推送未入库 ({unarchivedLocalModels.length})
                </button>
              )}
              <button
                className="btn btn-sm"
                disabled={!syncSessionKey || sessionModelsLoading}
                onClick={() => loadSessionModels(syncSessionKey)}
              >
                刷新
              </button>
            </div>
          </div>

          {sessionModelsErr && <div className="err-text" style={{ marginBottom: 10 }}>{sessionModelsErr}</div>}

          {!syncSessionKey ? (
            <div style={{ color: 'var(--muted)', fontSize: 13, padding: '20px 0', textAlign: 'center' }}>
              请先在「账号列表」中创建会话并等待 Go Agent 上线。
            </div>
          ) : sessionModelsLoading ? (
            <div style={{ color: 'var(--muted)', fontSize: 13, padding: '20px 0', textAlign: 'center' }}>
              正在读取会话模型目录...
            </div>
          ) : rightModels.length === 0 ? (
            <div style={{ color: 'var(--muted)', fontSize: 13, padding: '20px 0', textAlign: 'center' }}>
              当前会话 /content/ComfyUI/models/ 下暂无模型，可在左侧点击「同步 →」。
            </div>
          ) : (
            rightModels.map((m) => {
              const inDrive = leftSet.has(`${m.category}/${m.name}`)
              return (
                <div className="file-row" key={`${m.category}/${m.name}`}>
                  <div className="file-info">
                    <div className="file-name">
                      {m.name}
                      {inDrive && <span className="badge badge-green" style={{ marginLeft: 8 }}>已入主盘</span>}
                    </div>
                    <div className="file-sub">
                      <span className="badge">models/{m.category}</span>
                      <span>{fmtBytes(m.size_bytes)}</span>
                    </div>
                  </div>
                  <div className="file-actions" style={{ display: 'flex', gap: 6 }}>
                    <button
                      className="btn btn-sm btn-primary"
                      onClick={() => onPushSessionModels([m])}
                    >
                      ← 推送到主盘
                    </button>
                    <button className="btn btn-sm btn-danger" onClick={() => onDeleteSessionModel(m.category, m.name)}>
                      删除
                    </button>
                  </div>
                </div>
              )
            })
          )}
        </div>
      </div>

      <div className="card">
        <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', marginBottom: 12 }}>
          <h2 style={{ margin: 0 }}>同步任务队列 ({syncTasks.length})</h2>
          <button className="btn btn-sm" style={{ flex: '0 0 auto' }} onClick={onClearSyncTasks}>
            清理已结束任务
          </button>
        </div>
        {syncTasks.length === 0 ? (
          <div style={{ color: 'var(--muted)', fontSize: 13 }}>暂无同步任务</div>
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
            {syncTasks.map((t) => {
              const isPush = t.direction === 'push'
              return (
                <div className="file-row" key={t.id} style={{ flexDirection: 'column', alignItems: 'stretch', gap: 8 }}>
                  <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap', gap: 8 }}>
                    <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                      <span className={`badge ${t.status === 'succeeded' ? 'badge-green' : t.status === 'failed' ? 'badge-red' : t.status === 'canceled' ? '' : 'badge-amber'}`}>
                        {t.status === 'pending' ? '排队中' : t.status === 'running' ? (isPush ? '推送中' : '同步中') : t.status === 'succeeded' ? '已完成' : t.status === 'canceled' ? '已取消' : '失败'}
                      </span>
                      <strong>{t.filename}</strong>
                      <span className="badge">models/{t.category}</span>
                      <span style={{ fontSize: 12, color: 'var(--muted)' }}>
                        {isPush ? `${t.session_key} → 主盘 Drive` : `主盘 Drive → ${t.session_key}`}
                      </span>
                    </div>
                    <div style={{ display: 'flex', alignItems: 'center', gap: 10, flex: '0 0 auto' }}>
                      <span style={{ fontSize: 12, color: 'var(--muted)' }}>
                        {fmtBytes(t.bytes_done)} / {fmtBytes(t.total_bytes)}
                        {t.status === 'running' && t.speed_mbps > 0 ? ` · ${t.speed_mbps.toFixed(1)} MB/s` : ''}
                        {` · ${(t.percent || 0).toFixed(1)}%`}
                      </span>
                      {(t.status === 'pending' || t.status === 'running') && (
                        <button className="btn btn-sm btn-danger" onClick={() => onCancelSyncTask(t.id)}>
                          取消
                        </button>
                      )}
                    </div>
                  </div>
                  <div style={{ height: 6, background: 'rgba(255,255,255,0.08)', borderRadius: 4, overflow: 'hidden' }}>
                    <div
                      style={{
                        width: `${Math.min(100, Math.max(0, t.percent || 0))}%`,
                        height: '100%',
                        background: t.status === 'succeeded' ? '#10b981' : t.status === 'failed' ? '#ef4444' : t.status === 'canceled' ? '#64748b' : 'var(--accent)',
                        transition: 'width 0.3s ease',
                      }}
                    />
                  </div>
                  {t.error && <div className="err-text" style={{ margin: 0 }}>{t.error}</div>}
                </div>
              )
            })}
          </div>
        )}
      </div>

      <div className="grid-2">
        <div className="card">
          <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', marginBottom: 12, gap: 8, flexWrap: 'wrap' }}>
            <h2 style={{ margin: 0 }}>主盘工作流仓 (AI_Studio/workflows)</h2>
            <div style={{ display: 'flex', gap: 8, flex: '0 0 auto' }}>
              <button
                className="btn btn-sm btn-primary"
                disabled={!syncSessionKey || !!wfBusy || driveWorkflows.length === 0}
                onClick={() => onPullWorkflows(null, true)}
              >
                拉取全部 →
              </button>
              <button className="btn btn-sm" disabled={driveWfLoading} onClick={loadDriveWorkflows}>
                刷新
              </button>
            </div>
          </div>

          {wfBusy && <div style={{ fontSize: 12, color: 'var(--accent)', marginBottom: 8 }}>{wfBusy}</div>}
          {wfErr && <div className="err-text" style={{ marginBottom: 8 }}>{wfErr}</div>}

          {driveWfLoading ? (
            <div style={{ color: 'var(--muted)', fontSize: 13, padding: '16px 0', textAlign: 'center' }}>正在读取主盘工作流...</div>
          ) : driveWorkflows.length === 0 ? (
            <div style={{ color: 'var(--muted)', fontSize: 13, padding: '16px 0', textAlign: 'center' }}>
              主盘 AI_Studio/workflows/ 暂无工作流 JSON
            </div>
          ) : (
            driveWorkflows.map((f) => {
              const inSession = sessionWfSet.has(f.rel_path)
              return (
                <div className="file-row" key={f.id || f.rel_path}>
                  <div className="file-info">
                    <div className="file-name">
                      {f.rel_path}
                      {inSession && <span className="badge badge-green" style={{ marginLeft: 8 }}>已在会话</span>}
                    </div>
                    <div className="file-sub">
                      <span>{fmtBytes(f.size_bytes)}</span>
                    </div>
                  </div>
                  <div className="file-actions">
                    <button
                      className="btn btn-sm btn-primary"
                      disabled={!syncSessionKey || !!wfBusy}
                      onClick={() => onPullWorkflows([f.rel_path], true)}
                    >
                      拉取 →
                    </button>
                  </div>
                </div>
              )
            })
          )}
        </div>

        <div className="card">
          <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', marginBottom: 12, gap: 8, flexWrap: 'wrap' }}>
            <h2 style={{ margin: 0 }}>会话工作流 (user/default/workflows)</h2>
            <div style={{ display: 'flex', gap: 8, flex: '0 0 auto' }}>
              <button
                className="btn btn-sm btn-primary"
                disabled={!syncSessionKey || !!wfBusy || sessionWorkflows.length === 0}
                onClick={() => onArchiveWorkflows(null)}
              >
                ← 全部存档到主盘
              </button>
              <button
                className="btn btn-sm"
                disabled={!syncSessionKey || sessionWfLoading}
                onClick={() => loadSessionWorkflows(syncSessionKey)}
              >
                刷新
              </button>
            </div>
          </div>

          {!syncSessionKey ? (
            <div style={{ color: 'var(--muted)', fontSize: 13, padding: '16px 0', textAlign: 'center' }}>
              请先在上方选择在线会话
            </div>
          ) : sessionWfLoading ? (
            <div style={{ color: 'var(--muted)', fontSize: 13, padding: '16px 0', textAlign: 'center' }}>正在读取会话工作流...</div>
          ) : sessionWorkflows.length === 0 ? (
            <div style={{ color: 'var(--muted)', fontSize: 13, padding: '16px 0', textAlign: 'center' }}>
              当前会话暂无本地工作流，可从左侧「拉取 →」或在 ComfyUI 内保存。
            </div>
          ) : (
            sessionWorkflows.map((f) => {
              const inDrive = driveWfSet.has(f.rel_path)
              return (
                <div className="file-row" key={f.rel_path}>
                  <div className="file-info">
                    <div className="file-name">
                      {f.rel_path}
                      {inDrive && <span className="badge badge-green" style={{ marginLeft: 8 }}>已存档</span>}
                    </div>
                    <div className="file-sub">
                      <span>{fmtBytes(f.size_bytes)}</span>
                    </div>
                  </div>
                  <div className="file-actions">
                    <button
                      className="btn btn-sm btn-primary"
                      disabled={!!wfBusy}
                      onClick={() => onArchiveWorkflows([f.rel_path])}
                    >
                      ← 存档到主盘
                    </button>
                  </div>
                </div>
              )
            })
          )}
        </div>
      </div>
    </div>
  )
}
