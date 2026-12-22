import React, { useState } from 'react'
import { fmtTime } from '../api'
import SessionToolsModal from './SessionToolsModal'

export default function AccountsTab({
  auth,
  accounts,
  jobs,
  newSess,
  setNewSess,
  refreshAllAccounts,
  refreshSingleAccount,
  onOpenOAuth,
  onGoSettings,
  onSwitchAccount,
  onStopAll,
  onCreateSession,
  onStartComfyUI,
  onStopComfyUI,
  onStartSessionTunnel,
  onStopSessionTunnel,
  onToggleOutputSync,
  onSyncOutputsNow,
  onToggleKeepalive,
  onDeleteSession,
  onCancelJob,
  isPending,
}) {
  const [toolModal, setToolModal] = useState(null) // { account, sid, initialTab }
  const runningComfyJob = jobs.find((j) => j.type === 'comfy_start' && j.status === 'running')

  return (
    <div>
      <div className="row" style={{ justifyContent: 'space-between', marginBottom: 16, gap: 8, flexWrap: 'wrap' }}>
        <h2 style={{ margin: 0 }}>账号列表</h2>
        <div style={{ display: 'flex', gap: 8, flex: '0 0 auto' }}>
          <button className="btn btn-sm" disabled={isPending('accounts:refresh_all')} onClick={refreshAllAccounts}>
            {isPending('accounts:refresh_all') ? '刷新中...' : '刷新全部账号'}
          </button>
          <button className="btn btn-sm btn-primary" onClick={onOpenOAuth}>
            {auth?.authMode === 'google' ? '+ 管理 / 绑定 Colab 账号' : '+ 添加 / 重登 Google 账号'}
          </button>
        </div>
      </div>

      {runningComfyJob && (
        <div className="card" style={{ marginBottom: 16 }}>
          <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', marginBottom: 8 }}>
            <strong>{runningComfyJob.summary}</strong>
            <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
              <span className="badge badge-amber">启动中</span>
              <button
                className="btn btn-sm btn-danger"
                disabled={isPending(`job:cancel:${runningComfyJob.id}`)}
                onClick={() => onCancelJob(runningComfyJob.id)}
              >
                {isPending(`job:cancel:${runningComfyJob.id}`) ? '取消中...' : '取消启动'}
              </button>
            </div>
          </div>
          <div className="log-box" style={{ maxHeight: 160 }}>{runningComfyJob.logs || '正在准备 ComfyUI 环境...'}</div>
        </div>
      )}

      <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
        {accounts.length === 0 && auth?.authMode === 'google' && (
          <div className="card" style={{ textAlign: 'center', padding: '32px 20px' }}>
            <div style={{ fontSize: 15, fontWeight: 500, marginBottom: 8 }}>尚未绑定 Colab 算力账号</div>
            <div style={{ fontSize: 13, color: 'var(--muted)', marginBottom: 14 }}>
              前往「个人设置」为主账号或小号完成 Colab 算力授权后，即可在此创建 GPU/CPU 会话并运行 ComfyUI。
            </div>
            <button className="btn btn-sm btn-primary" onClick={onGoSettings || onOpenOAuth}>
              前往个人设置绑定算力
            </button>
          </div>
        )}
        {accounts.map((a) => {
          const spec = newSess[a.name] || { sid: '', gpu: 'T4' }
          const displayName = /^u\d+_/.test(a.name) ? a.name.replace(/^u\d+_/, '') : a.name
          return (
            <div className="card" key={a.name} style={{ borderColor: a.name === auth.activeAccount ? 'var(--accent)' : undefined }}>
              <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', marginBottom: 10, flexWrap: 'wrap', gap: 8 }}>
                <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
                  <strong style={{ fontSize: 17 }}>{displayName}</strong>
                  {a.email && <span className="badge">{a.email}</span>}
                  {a.name === auth.activeAccount && <span className="badge badge-green">当前主力</span>}
                </div>
                <div style={{ display: 'flex', gap: 8, flex: '0 0 auto' }}>
                  <button className="btn btn-sm" disabled={isPending(`acc:refresh:${a.name}`)} onClick={() => refreshSingleAccount(a.name)}>
                    {isPending(`acc:refresh:${a.name}`) ? '刷新中...' : '刷新此号'}
                  </button>
                  {a.name !== auth.activeAccount && (
                    <button className="btn btn-sm" disabled={isPending(`acc:switch:${a.name}`)} onClick={() => onSwitchAccount(a.name)}>
                      {isPending(`acc:switch:${a.name}`) ? '切换中...' : '切换为此号'}
                    </button>
                  )}
                  <button className="btn btn-sm btn-danger" disabled={isPending(`acc:stopall:${a.name}`)} onClick={() => onStopAll(a.name)}>
                    {isPending(`acc:stopall:${a.name}`) ? '停机中...' : '全部停机'}
                  </button>
                </div>
              </div>

              <div style={{ fontSize: 13, color: 'var(--muted)', marginBottom: 12 }}>
                余额：{a.balance || '未知'} · 消耗：{a.usage_rate || '-'} · 活跃会话：{a.sessions?.length || 0} 个
                {a.updated_at && ` · 上次刷新：${fmtTime(a.updated_at)}`}
              </div>
              {a.error && <div className="err-text" style={{ marginBottom: 10 }}>{a.error}</div>}

              <div
                className="row"
                style={{
                  gap: 8,
                  alignItems: 'center',
                  flexWrap: 'wrap',
                  padding: '10px 12px',
                  background: 'var(--panel-2)',
                  borderRadius: 8,
                  marginBottom: 12,
                }}
              >
                <span style={{ fontSize: 13, color: 'var(--muted)', flex: '0 0 auto' }}>新增会话：</span>
                <select
                  style={{ width: 130, flex: '0 0 auto', padding: '5px 8px' }}
                  value={spec.gpu}
                  onChange={(e) => setNewSess((p) => ({ ...p, [a.name]: { ...spec, gpu: e.target.value } }))}
                >
                  <option value="T4">T4 GPU</option>
                  <option value="L4">L4 GPU</option>
                  <option value="A100">A100 GPU</option>
                  <option value="CPU">CPU</option>
                </select>
                <input
                  style={{ width: 130, flex: '0 0 auto', padding: '5px 8px' }}
                  placeholder="会话ID (默认 0,1...)"
                  value={spec.sid}
                  onChange={(e) => setNewSess((p) => ({ ...p, [a.name]: { ...spec, sid: e.target.value } }))}
                />
                <button
                  className="btn btn-sm btn-primary"
                  style={{ flex: '0 0 auto' }}
                  disabled={isPending(`acc:createsess:${a.name}`)}
                  onClick={() => onCreateSession(a.name)}
                >
                  {isPending(`acc:createsess:${a.name}`) ? '创建中...' : '+ 新增会话'}
                </button>
              </div>

              <div style={{ fontSize: 13, fontWeight: 600, marginBottom: 8 }}>会话列表</div>
              {(!a.sessions || a.sessions.length === 0) ? (
                <div style={{ fontSize: 13, color: 'var(--muted)', padding: '8px 0' }}>
                  暂无活跃会话
                </div>
              ) : (
                <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
                  {a.sessions.map((s) => {
                    const sessComfyJob = jobs.find(
                      (j) => j.type === 'comfy_start' && j.status === 'running' && j.account === a.name && j.hardware === `session:${s.name}`
                    )
                    const comfyBusy = isPending(`sess:comfy:${a.name}/${s.name}`)
                    const tunnelBusy = isPending(`sess:tunnel:${a.name}/${s.name}`)
                    const delKey = `sess:del:${a.name}/${s.orphan ? s.endpoint : s.name}`

                    return (
                      <div className="session-card" key={s.endpoint || s.name}>
                        {/* Row 1: Identity + Status | Primary Action */}
                        <div className="session-head">
                          <div className="session-title">
                            <span>会话 <code>{s.name}</code></span>
                            <span className="badge">{s.hardware}</span>
                            {!s.orphan && (
                              <span className={`badge ${s.agent_online ? 'badge-green' : 'badge-amber'}`}>
                                {s.agent_online ? '● Agent 在线' : '○ 连接中'}
                              </span>
                            )}
                            {!s.orphan && (
                              <span className={`badge ${s.comfy_running ? 'badge-green' : ''}`}>
                                {s.comfy_running ? 'ComfyUI 运行中' : 'ComfyUI 未启动'}
                              </span>
                            )}
                            {!s.orphan && s.keepalive_enabled && (
                              <span
                                className={`badge ${s.keepalive_error ? 'badge-red' : 'badge-green'}`}
                                title={s.keepalive_error || (s.keepalive_last_at ? `最近保活: ${s.keepalive_last_at}` : '每 4 分钟自动保活')}
                              >
                                保活{s.keepalive_count > 0 ? ` #${s.keepalive_count}` : ''}
                              </span>
                            )}
                          </div>

                          <div className="toolbar">
                            {!s.orphan && s.tunnel_connected && s.proxy_path && (
                              <a
                                className="btn btn-sm btn-primary"
                                href={s.proxy_path}
                                target="_blank"
                                rel="noopener noreferrer"
                                style={{ textDecoration: 'none' }}
                              >
                                打开 ComfyUI ↗
                              </a>
                            )}
                            {!s.orphan && sessComfyJob && (
                              <button
                                className="btn btn-sm btn-danger"
                                disabled={isPending(`job:cancel:${sessComfyJob.id}`)}
                                onClick={() => onCancelJob(sessComfyJob.id)}
                              >
                                {isPending(`job:cancel:${sessComfyJob.id}`) ? '取消中...' : '取消启动'}
                              </button>
                            )}
                            {!s.orphan && !sessComfyJob && !s.comfy_running && (
                              <button
                                className="btn btn-sm btn-primary"
                                disabled={comfyBusy}
                                onClick={() => onStartComfyUI(a.name, s.name)}
                              >
                                {comfyBusy ? '开启中...' : '开启 ComfyUI'}
                              </button>
                            )}
                            <button
                              className="btn btn-sm btn-danger"
                              disabled={isPending(delKey)}
                              onClick={() => onDeleteSession(a.name, s)}
                            >
                              {isPending(delKey) ? '删除中...' : '删除'}
                            </button>
                          </div>
                        </div>

                        {/* Row 2: Telemetry */}
                        <div className="session-meta">
                          <span>{s.endpoint}</span>
                          {s.telemetry?.gpu_name && (
                            <span>{s.telemetry.gpu_name} · {s.telemetry.vram_used_mb}/{s.telemetry.vram_total_mb} MB</span>
                          )}
                          {s.telemetry?.disk_free_gb > 0 && (
                            <span>剩余磁盘 {s.telemetry.disk_free_gb.toFixed(1)} GB</span>
                          )}
                          {!s.orphan && (
                            <span>
                              自动存档：{s.auto_sync_outputs !== false ? '开' : '关'}
                              {s.telemetry?.synced_outputs > 0 ? ` (${s.telemetry.synced_outputs})` : ''}
                            </span>
                          )}
                          {!s.orphan && s.proxy_path && <span>路径：<code>{s.proxy_path}</code></span>}
                        </div>

                        {/* Row 3: Workbench & Controls */}
                        {!s.orphan && (
                          <div className="session-toolbar">
                            <div className="toolbar">
                              {s.agent_online ? (
                                <div className="seg-group">
                                  <button
                                    className="seg-btn"
                                    onClick={() => setToolModal({ account: a.name, sid: s.name, initialTab: 'logs' })}
                                  >
                                    日志
                                  </button>
                                  <button
                                    className="seg-btn"
                                    onClick={() => setToolModal({ account: a.name, sid: s.name, initialTab: 'shell' })}
                                  >
                                    WebShell
                                  </button>
                                  <button
                                    className="seg-btn"
                                    onClick={() => setToolModal({ account: a.name, sid: s.name, initialTab: 'files' })}
                                  >
                                    文件
                                  </button>
                                </div>
                              ) : (
                                <span style={{ fontSize: 12, color: 'var(--muted)' }}>等待 Agent 上线后可使用工作台</span>
                              )}
                            </div>

                            <div className="toolbar">
                              {s.comfy_running && !sessComfyJob && (
                                <button className="btn btn-sm" disabled={comfyBusy} onClick={() => onStopComfyUI(a.name, s.name)}>
                                  {comfyBusy ? '停止中...' : '停止 ComfyUI'}
                                </button>
                              )}
                              <button
                                className="btn btn-sm"
                                disabled={tunnelBusy}
                                onClick={() => (s.tunnel_enabled ? onStopSessionTunnel(a.name, s.name) : onStartSessionTunnel(a.name, s.name))}
                              >
                                {tunnelBusy ? '切换中...' : (s.tunnel_enabled ? '转发：开' : '转发：关')}
                              </button>
                              <button
                                className="btn btn-sm"
                                disabled={isPending(`sess:outsync:${a.name}/${s.name}`)}
                                onClick={() => onToggleOutputSync(a.name, s.name, s.auto_sync_outputs === false)}
                              >
                                {isPending(`sess:outsync:${a.name}/${s.name}`) ? '切换中...' : (s.auto_sync_outputs !== false ? '存档：开' : '存档：关')}
                              </button>
                              {s.agent_online && (
                                <button
                                  className="btn btn-sm"
                                  disabled={isPending(`sess:outnow:${a.name}/${s.name}`)}
                                  onClick={() => onSyncOutputsNow(a.name, s.name)}
                                >
                                  {isPending(`sess:outnow:${a.name}/${s.name}`) ? '存档中...' : '立即存档'}
                                </button>
                              )}
                              <button
                                className="btn btn-sm"
                                disabled={isPending(`sess:keepalive:${a.name}/${s.name}`)}
                                onClick={() => onToggleKeepalive(a.name, s.name, !s.keepalive_enabled)}
                              >
                                {isPending(`sess:keepalive:${a.name}/${s.name}`) ? '切换中...' : (s.keepalive_enabled ? '保活：开' : '保活：关')}
                              </button>
                            </div>
                          </div>
                        )}
                      </div>
                    )
                  })}
                </div>
              )}
            </div>
          )
        })}
      </div>

      {toolModal && (
        <SessionToolsModal
          session={toolModal}
          onClose={() => setToolModal(null)}
        />
      )}
    </div>
  )
}
