import React, { useCallback, useEffect, useState } from 'react'
import { MODEL_CATEGORIES, api, fmtBytes } from '../api'

export default function SyncTab({
  accounts,
  allModels,
  masterModels,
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
  isPending,
}) {
  const [syncSubTab, setSyncSubTab] = useState('models')
  const [modelSrc, setModelSrc] = useState('user') // 'user' | 'master' // 'models' | 'workflows' | 'plugins'
  const [driveWorkflows, setDriveWorkflows] = useState([])
  const [driveWfLoading, setDriveWfLoading] = useState(false)
  const [sessionWorkflows, setSessionWorkflows] = useState([])
  const [sessionWfLoading, setSessionWfLoading] = useState(false)
  const [wfBusy, setWfBusy] = useState('')
  const [wfErr, setWfErr] = useState('')

  const [drivePlugins, setDrivePlugins] = useState([])
  const [drivePlLoading, setDrivePlLoading] = useState(false)
  const [sessionPlugins, setSessionPlugins] = useState([])
  const [sessionPlLoading, setSessionPlLoading] = useState(false)
  const [plBusy, setPlBusy] = useState('')
  const [plErr, setPlErr] = useState('')
  const [plInstallDeps, setPlInstallDeps] = useState(true)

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

  const loadDrivePlugins = useCallback(async () => {
    setDrivePlLoading(true)
    setPlErr('')
    try {
      const res = await api('/api/drive/plugins')
      setDrivePlugins(Array.isArray(res?.files) ? res.files : [])
    } catch (err) {
      setPlErr(err.message)
    } finally {
      setDrivePlLoading(false)
    }
  }, [])

  const loadSessionPlugins = useCallback(async (key) => {
    if (!key) {
      setSessionPlugins([])
      return
    }
    const [acc, sid] = key.split('/')
    setSessionPlLoading(true)
    setPlErr('')
    try {
      const res = await api(`/api/sync/session/${encodeURIComponent(acc)}/${encodeURIComponent(sid)}/plugins`)
      setSessionPlugins(Array.isArray(res?.plugins) ? res.plugins : [])
    } catch (err) {
      setSessionPlugins([])
      setPlErr(err.message)
    } finally {
      setSessionPlLoading(false)
    }
  }, [])

  useEffect(() => {
    loadDriveWorkflows()
    loadDrivePlugins()
  }, [loadDriveWorkflows, loadDrivePlugins])

  useEffect(() => {
    loadSessionWorkflows(syncSessionKey)
    loadSessionPlugins(syncSessionKey)
  }, [syncSessionKey, loadSessionWorkflows, loadSessionPlugins])

  async function onPullPlugins(files = null, overwrite = true) {
    if (!syncSessionKey) return
    const [acc, sid] = syncSessionKey.split('/')
    setPlBusy(files ? `正在拉取并解压 ${files[0]}...` : '正在从主盘拉取全部插件...')
    setPlErr('')
    try {
      const res = await api(`/api/sync/session/${encodeURIComponent(acc)}/${encodeURIComponent(sid)}/plugins/pull`, {
        method: 'POST',
        body: JSON.stringify({ files: files || [], overwrite, install_deps: plInstallDeps }),
      })
      const pulled = res?.data?.pulled ?? 0
      const skipped = res?.data?.skipped ?? 0
      await loadSessionPlugins(syncSessionKey)
      alert(`插件拉取完成：解压 ${pulled} 个${skipped > 0 ? `，跳过已存在 ${skipped} 个` : ''}（如新增节点，请重启 ComfyUI 生效）`)
    } catch (err) {
      setPlErr(err.message)
    } finally {
      setPlBusy('')
    }
  }

  async function onArchivePlugins(files = null) {
    if (!syncSessionKey) return
    const [acc, sid] = syncSessionKey.split('/')
    setPlBusy(files ? `正在打包存档 ${files[0]} 到主盘...` : '正在打包存档全部会话插件到主盘...')
    setPlErr('')
    try {
      const res = await api(`/api/sync/session/${encodeURIComponent(acc)}/${encodeURIComponent(sid)}/plugins/archive`, {
        method: 'POST',
        body: JSON.stringify({ files: files || [] }),
      })
      const archived = res?.data?.archived ?? 0
      await Promise.all([loadDrivePlugins(), loadSessionPlugins(syncSessionKey)])
      alert(`插件存档完成：已打包上传 ${archived} 个 zip 到主盘 AI_Studio/custom_nodes/`)
    } catch (err) {
      setPlErr(err.message)
    } finally {
      setPlBusy('')
    }
  }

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
  const masterFlat = MODEL_CATEGORIES.flatMap((cat) => ((masterModels && masterModels[cat]) || []).map((m) => ({ ...m, category: cat })))
  const sourceModels = modelSrc === 'master' ? masterFlat : allModels
  const leftModels = sourceModels.filter((m) => syncCat === 'all' || m.category === syncCat)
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
  const drivePlSet = new Set(drivePlugins.map((f) => f.name.replace(/\.zip$/i, '')))
  const sessionPlSet = new Set(sessionPlugins.map((p) => p.name))

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
      <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap', gap: 10 }}>
        <div className="pill-bar" style={{ marginBottom: 0 }}>
          <button
            className={`pill ${syncSubTab === 'models' ? 'active' : ''}`}
            onClick={() => setSyncSubTab('models')}
          >
            模型同步 ({allModels.length})
          </button>
          <button
            className={`pill ${syncSubTab === 'workflows' ? 'active' : ''}`}
            onClick={() => setSyncSubTab('workflows')}
          >
            工作流同步 ({driveWorkflows.length})
          </button>
          <button
            className={`pill ${syncSubTab === 'plugins' ? 'active' : ''}`}
            onClick={() => setSyncSubTab('plugins')}
          >
            插件同步 ({drivePlugins.length})
          </button>
        </div>

        <select
          style={{ minWidth: 0, width: '100%', maxWidth: 340, flex: '1 1 200px', padding: '6px 10px' }}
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
      </div>

      {syncSubTab === 'models' && (
      <>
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
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
              <h2 style={{ margin: 0 }}>模型来源</h2>
              <div className="seg-group">
                <button type="button" className={`seg-btn ${modelSrc === 'user' ? 'active' : ''}`} onClick={() => setModelSrc('user')}>
                  我的 Drive
                </button>
                <button type="button" className={`seg-btn ${modelSrc === 'master' ? 'active' : ''}`} onClick={() => setModelSrc('master')}>
                  内置 Drive
                </button>
              </div>
            </div>
            <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
              <button
                className="btn btn-sm btn-primary"
                disabled={!syncSessionKey || checkedList.length === 0 || isPending('sync:enqueue_batch')}
                onClick={() => onEnqueueSync(checkedList, 'sync:enqueue_batch')}
              >
                {isPending('sync:enqueue_batch') ? '提交中...' : `同步选中项 (${checkedList.length}) →`}
              </button>
              <button
                className="btn btn-sm"
                disabled={isPending('refresh:models')}
                onClick={refreshModelsAndQuota}
              >
                {isPending('refresh:models') ? '刷新中...' : '刷新'}
              </button>
            </div>
          </div>

          {leftModels.length === 0 ? (
            <div style={{ color: 'var(--muted)', fontSize: 13, padding: '20px 0', textAlign: 'center' }}>
              当前分类下主仓库暂无模型
            </div>
          ) : (
            leftModels.map((m) => {
              const already = rightSet.has(`${m.category}/${m.name}`)
              const enqueueKey = `sync:enqueue:${m.id}`
              const activePull = syncTasks.find(
                (t) =>
                  (t.status === 'pending' || t.status === 'running') &&
                  t.direction !== 'push' &&
                  t.session_key === syncSessionKey &&
                  t.category === m.category &&
                  t.filename === m.name
              )
              const cancelPullKey = activePull ? `sync:cancel:${activePull.id}` : ''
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
                    {activePull ? (
                      <button
                        className="btn btn-sm btn-danger"
                        disabled={isPending(cancelPullKey)}
                        onClick={() => onCancelSyncTask(activePull.id)}
                      >
                        {isPending(cancelPullKey) ? '取消中...' : '取消同步'}
                      </button>
                    ) : (
                      <button
                        className="btn btn-sm btn-primary"
                        disabled={!syncSessionKey || isPending(enqueueKey)}
                        onClick={() => onEnqueueSync([m], enqueueKey)}
                      >
                        {isPending(enqueueKey) ? '提交中...' : '同步 →'}
                      </button>
                    )}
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
                style={{ minWidth: 0, flex: '1 1 180px', maxWidth: '100%', padding: '5px 8px' }}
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
                  disabled={!syncSessionKey || isPending('sync:push_batch')}
                  onClick={() => onPushSessionModels(unarchivedLocalModels, 'sync:push_batch')}
                >
                  {isPending('sync:push_batch') ? '提交中...' : `← 推送未入库 (${unarchivedLocalModels.length})`}
                </button>
              )}
              <button
                className="btn btn-sm"
                disabled={!syncSessionKey || sessionModelsLoading}
                onClick={() => loadSessionModels(syncSessionKey)}
              >
                {sessionModelsLoading ? '刷新中...' : '刷新'}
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
              const pushKey = `sync:push:${m.category}/${m.name}`
              const delKey = `sync:del:${m.category}/${m.name}`
              const activePush = syncTasks.find(
                (t) =>
                  (t.status === 'pending' || t.status === 'running') &&
                  t.direction === 'push' &&
                  t.session_key === syncSessionKey &&
                  t.category === m.category &&
                  t.filename === m.name
              )
              const cancelPushKey = activePush ? `sync:cancel:${activePush.id}` : ''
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
                    {activePush ? (
                      <button
                        className="btn btn-sm btn-danger"
                        disabled={isPending(cancelPushKey)}
                        onClick={() => onCancelSyncTask(activePush.id)}
                      >
                        {isPending(cancelPushKey) ? '取消中...' : '取消推送'}
                      </button>
                    ) : (
                      <button
                        className="btn btn-sm btn-primary"
                        disabled={isPending(pushKey) || isPending(delKey)}
                        onClick={() => onPushSessionModels([m], pushKey)}
                      >
                        {isPending(pushKey) ? '提交中...' : '← 推送到主盘'}
                      </button>
                    )}
                    <button
                      className="btn btn-sm btn-danger"
                      disabled={isPending(delKey) || !!activePush}
                      onClick={() => onDeleteSessionModel(m.category, m.name)}
                    >
                      {isPending(delKey) ? '删除中...' : '删除'}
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
          <button
            className="btn btn-sm"
            style={{ flex: '0 0 auto' }}
            disabled={isPending('sync:clear')}
            onClick={onClearSyncTasks}
          >
            {isPending('sync:clear') ? '清理中...' : '清理已结束任务'}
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
                        <button
                          className="btn btn-sm btn-danger"
                          disabled={isPending(`sync:cancel:${t.id}`)}
                          onClick={() => onCancelSyncTask(t.id)}
                        >
                          {isPending(`sync:cancel:${t.id}`) ? '取消中...' : '取消'}
                        </button>
                      )}
                    </div>
                  </div>
                  <div style={{ height: 6, background: 'var(--track-bg)', borderRadius: 4, overflow: 'hidden' }}>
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
      </>
      )}

      {syncSubTab === 'workflows' && (
      <div className="grid-2">
        <div className="card">
          <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', marginBottom: 12, gap: 8, flexWrap: 'wrap' }}>
            <h2 style={{ margin: 0 }}>主盘工作流仓 (AI_Studio/workflows)</h2>
            <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
              <button
                className="btn btn-sm btn-primary"
                disabled={!syncSessionKey || !!wfBusy || driveWorkflows.length === 0}
                onClick={() => onPullWorkflows(null, true)}
              >
                {wfBusy ? '处理中...' : '拉取全部 →'}
              </button>
              <button className="btn btn-sm" disabled={driveWfLoading} onClick={loadDriveWorkflows}>
                {driveWfLoading ? '刷新中...' : '刷新'}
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
                      {wfBusy ? '处理中...' : '拉取 →'}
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
            <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
              <button
                className="btn btn-sm btn-primary"
                disabled={!syncSessionKey || !!wfBusy || sessionWorkflows.length === 0}
                onClick={() => onArchiveWorkflows(null)}
              >
                {wfBusy ? '处理中...' : '← 全部存档到主盘'}
              </button>
              <button
                className="btn btn-sm"
                disabled={!syncSessionKey || sessionWfLoading}
                onClick={() => loadSessionWorkflows(syncSessionKey)}
              >
                {sessionWfLoading ? '刷新中...' : '刷新'}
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
                      {wfBusy ? '处理中...' : '← 存档到主盘'}
                    </button>
                  </div>
                </div>
              )
            })
          )}
        </div>
      </div>
      )}

      {syncSubTab === 'plugins' && (
      <div className="grid-2">
        <div className="card">
          <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', marginBottom: 12, gap: 8, flexWrap: 'wrap' }}>
            <h2 style={{ margin: 0 }}>主盘插件仓 (AI_Studio/custom_nodes)</h2>
            <div style={{ display: 'flex', gap: 8, alignItems: 'center', flex: '0 0 auto', flexWrap: 'wrap' }}>
              <label style={{ display: 'inline-flex', alignItems: 'center', gap: 5, fontSize: 12, color: 'var(--muted)', cursor: 'pointer' }}>
                <input
                  type="checkbox"
                  style={{ width: 14, height: 14 }}
                  checked={plInstallDeps}
                  onChange={(e) => setPlInstallDeps(e.target.checked)}
                />
                安装依赖
              </label>
              <button
                className="btn btn-sm btn-primary"
                disabled={!syncSessionKey || !!plBusy || drivePlugins.length === 0}
                onClick={() => onPullPlugins(null, true)}
              >
                {plBusy ? '处理中...' : '拉取全部 →'}
              </button>
              <button className="btn btn-sm" disabled={drivePlLoading} onClick={loadDrivePlugins}>
                {drivePlLoading ? '刷新中...' : '刷新'}
              </button>
            </div>
          </div>

          {plBusy && <div style={{ fontSize: 12, color: 'var(--accent)', marginBottom: 8 }}>{plBusy}</div>}
          {plErr && <div className="err-text" style={{ marginBottom: 8 }}>{plErr}</div>}

          {drivePlLoading ? (
            <div style={{ color: 'var(--muted)', fontSize: 13, padding: '16px 0', textAlign: 'center' }}>正在读取主盘插件 zip...</div>
          ) : drivePlugins.length === 0 ? (
            <div style={{ color: 'var(--muted)', fontSize: 13, padding: '16px 0', textAlign: 'center' }}>
              主盘 AI_Studio/custom_nodes/ 暂无插件 zip
            </div>
          ) : (
            drivePlugins.map((f) => {
              const baseName = f.name.replace(/\.zip$/i, '')
              const inSession = sessionPlSet.has(baseName)
              return (
                <div className="file-row" key={f.id || f.name}>
                  <div className="file-info">
                    <div className="file-name">
                      {f.name}
                      {inSession && <span className="badge badge-green" style={{ marginLeft: 8 }}>已在会话</span>}
                    </div>
                    <div className="file-sub">
                      <span>{fmtBytes(f.size_bytes)}</span>
                    </div>
                  </div>
                  <div className="file-actions">
                    <button
                      className="btn btn-sm btn-primary"
                      disabled={!syncSessionKey || !!plBusy}
                      onClick={() => onPullPlugins([f.name], true)}
                    >
                      {plBusy ? '处理中...' : '拉取并解压 →'}
                    </button>
                  </div>
                </div>
              )
            })
          )}
        </div>

        <div className="card">
          <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', marginBottom: 12, gap: 8, flexWrap: 'wrap' }}>
            <h2 style={{ margin: 0 }}>会话插件 (custom_nodes/)</h2>
            <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
              <button
                className="btn btn-sm btn-primary"
                disabled={!syncSessionKey || !!plBusy || sessionPlugins.length === 0}
                onClick={() => onArchivePlugins(null)}
              >
                {plBusy ? '处理中...' : '← 全部打包存档'}
              </button>
              <button
                className="btn btn-sm"
                disabled={!syncSessionKey || sessionPlLoading}
                onClick={() => loadSessionPlugins(syncSessionKey)}
              >
                {sessionPlLoading ? '刷新中...' : '刷新'}
              </button>
            </div>
          </div>

          {!syncSessionKey ? (
            <div style={{ color: 'var(--muted)', fontSize: 13, padding: '16px 0', textAlign: 'center' }}>
              请先在上方选择在线会话
            </div>
          ) : sessionPlLoading ? (
            <div style={{ color: 'var(--muted)', fontSize: 13, padding: '16px 0', textAlign: 'center' }}>正在读取会话插件目录...</div>
          ) : sessionPlugins.length === 0 ? (
            <div style={{ color: 'var(--muted)', fontSize: 13, padding: '16px 0', textAlign: 'center' }}>
              当前会话 custom_nodes/ 暂无第三方插件，可从左侧「拉取并解压 →」。
            </div>
          ) : (
            sessionPlugins.map((p) => {
              const inDrive = drivePlSet.has(p.name)
              return (
                <div className="file-row" key={p.name}>
                  <div className="file-info">
                    <div className="file-name">
                      {p.name}
                      {inDrive && <span className="badge badge-green" style={{ marginLeft: 8 }}>已存 zip</span>}
                      {p.has_requirements && <span className="badge" style={{ marginLeft: 6 }}>req</span>}
                    </div>
                  </div>
                  <div className="file-actions">
                    <button
                      className="btn btn-sm btn-primary"
                      disabled={!!plBusy}
                      onClick={() => onArchivePlugins([p.name])}
                    >
                      {plBusy ? '处理中...' : '← 打包存档'}
                    </button>
                  </div>
                </div>
              )
            })
          )}
        </div>
      </div>
      )}
    </div>
  )
}
