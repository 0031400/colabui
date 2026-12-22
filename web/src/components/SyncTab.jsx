import React from 'react'
import { MODEL_CATEGORIES, fmtBytes } from '../api'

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
  onDeleteSessionModel,
  syncTasks,
  onCancelSyncTask,
  onClearSyncTasks,
}) {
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
  const rightSet = new Set(
    MODEL_CATEGORIES.flatMap((cat) => (sessionModels[cat] || []).map((m) => `${cat}/${m.name}`))
  )
  const checkedList = leftModels.filter((m) => syncChecked[m.id])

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
            <div style={{ display: 'flex', gap: 8, flex: '0 0 auto', alignItems: 'center' }}>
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
            rightModels.map((m) => (
              <div className="file-row" key={`${m.category}/${m.name}`}>
                <div className="file-info">
                  <div className="file-name">{m.name}</div>
                  <div className="file-sub">
                    <span className="badge">models/{m.category}</span>
                    <span>{fmtBytes(m.size_bytes)}</span>
                  </div>
                </div>
                <div className="file-actions">
                  <button className="btn btn-sm btn-danger" onClick={() => onDeleteSessionModel(m.category, m.name)}>
                    删除
                  </button>
                </div>
              </div>
            ))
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
            {syncTasks.map((t) => (
              <div className="file-row" key={t.id} style={{ flexDirection: 'column', alignItems: 'stretch', gap: 8 }}>
                <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap', gap: 8 }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                    <span className={`badge ${t.status === 'succeeded' ? 'badge-green' : t.status === 'failed' ? 'badge-red' : t.status === 'canceled' ? '' : 'badge-amber'}`}>
                      {t.status === 'pending' ? '排队中' : t.status === 'running' ? '同步中' : t.status === 'succeeded' ? '已完成' : t.status === 'canceled' ? '已取消' : '失败'}
                    </span>
                    <strong>{t.filename}</strong>
                    <span className="badge">models/{t.category}</span>
                    <span style={{ fontSize: 12, color: 'var(--muted)' }}>→ {t.session_key}</span>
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
            ))}
          </div>
        )}
      </div>
    </div>
  )
}
