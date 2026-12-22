import React, { useEffect, useState, useCallback } from 'react'
import { api } from '../api'

export default function SettingsTab({ auth, onLogout }: { auth: any; onLogout: () => void }) {
  const [loading, setLoading] = useState(false)
  const [err, setErr] = useState('')
  const [msg, setMsg] = useState('')
  const [accounts, setAccounts] = useState<any[]>([])
  const [storage, setStorage] = useState<any>({
    storage_account_id: null,
    root_folder_id: '',
    root_folder_path: 'ColabUI',
    outputs_subpath: 'outputs',
    workflows_subpath: 'workflows',
    transcripts_subpath: 'transcripts',
    auto_sync_outputs: true,
  })

  // Bind Colab modal
  const [colabModal, setColabModal] = useState(false)
  const [colabAlias, setColabAlias] = useState('alt1')
  const [colabUrl, setColabUrl] = useState('')
  const [colabCode, setColabCode] = useState('')
  const [colabBusy, setColabBusy] = useState(false)
  const [colabErr, setColabErr] = useState('')

  // Drive bind alias
  const [driveAlias, setDriveAlias] = useState('alt1')

  // Save storage busy
  const [savingStorage, setSavingStorage] = useState(false)

  // Delete account modal & receipt
  const [delModal, setDelModal] = useState(false)
  const [delConfirm, setDelConfirm] = useState('')
  const [delBusy, setDelBusy] = useState(false)
  const [delReceipt, setDelReceipt] = useState<any>(null)

  const isGoogle = auth?.authProvider === 'google'

  const loadData = useCallback(async () => {
    if (!isGoogle) return
    setLoading(true)
    setErr('')
    try {
      const res = await api('/api/user/accounts')
      setAccounts(res.accounts || [])
      if (res.storage) {
        setStorage(res.storage)
      }
    } catch (e: any) {
      setErr(e.message || '加载个人设置失败')
    } finally {
      setLoading(false)
    }
  }, [isGoogle])

  useEffect(() => {
    loadData()
  }, [loadData])

  async function startColabBind(presetAlias?: string) {
    const alias = (presetAlias ?? colabAlias).trim() || 'alt1'
    setColabAlias(alias)
    setColabUrl('')
    setColabCode('')
    setColabErr('')
    setColabModal(true)
    setColabBusy(true)
    try {
      const res = await api('/api/user/accounts/colab/start', {
        method: 'POST',
        body: JSON.stringify({ alias }),
      })
      setColabUrl(res.url || '')
    } catch (e: any) {
      setColabErr(e.message || '获取授权链接失败')
    } finally {
      setColabBusy(false)
    }
  }

  async function completeColabBind() {
    if (!colabCode.trim()) {
      setColabErr('请粘贴 Google 页面显示的授权码')
      return
    }
    setColabBusy(true)
    setColabErr('')
    try {
      await api('/api/user/accounts/colab/complete', {
        method: 'POST',
        body: JSON.stringify({ alias: colabAlias.trim() || 'alt1', code: colabCode.trim() }),
      })
      setColabModal(false)
      setMsg('Colab 算力账号已绑定')
      await loadData()
    } catch (e: any) {
      setColabErr(e.message || '绑定失败')
    } finally {
      setColabBusy(false)
    }
  }

  async function unbindKind(id: number, kind: 'colab' | 'drive', email: string) {
    const label = kind === 'colab' ? 'Colab 算力' : 'Drive 存储'
    if (!confirm(`确定解除 ${email} 的「${label}」授权吗？系统会向 Google 撤销该项 Token。`)) return
    setMsg('')
    setErr('')
    try {
      await api(`/api/user/accounts/${id}/${kind}/unbind`, { method: 'POST' })
      setMsg(`已撤销并解除 ${email} 的 ${label} 授权`)
      await loadData()
    } catch (e: any) {
      setErr(e.message || '解绑失败')
    }
  }

  async function deleteSubAccount(id: number, email: string) {
    if (!confirm(`确定移除小号 ${email} 吗？\n\n移除后将撤销其所有 Google 授权，且该账号可恢复独立登录网站。`)) return
    setMsg('')
    setErr('')
    try {
      const res = await api(`/api/user/accounts/${id}`, { method: 'DELETE' })
      setMsg(res.message || '已移除小号')
      await loadData()
    } catch (e: any) {
      setErr(e.message || '移除失败')
    }
  }

  async function saveStorage() {
    setSavingStorage(true)
    setMsg('')
    setErr('')
    try {
      const res = await api('/api/user/storage', {
        method: 'PUT',
        body: JSON.stringify(storage),
      })
      if (res.storage) setStorage(res.storage)
      setMsg('个人存储路径已保存并在所选 Google Drive 中初始化完成')
    } catch (e: any) {
      setErr(e.message || '保存存储设置失败')
    } finally {
      setSavingStorage(false)
    }
  }

  async function confirmDeleteAccount() {
    if (delConfirm.trim().toUpperCase() !== 'DELETE') return
    setDelBusy(true)
    setErr('')
    try {
      const res = await api('/api/auth/delete-account', { method: 'POST' })
      setDelModal(false)
      setDelReceipt(res)
    } catch (e: any) {
      setErr(e.message || '注销账号失败')
    } finally {
      setDelBusy(false)
    }
  }

  const driveBoundAccounts = accounts.filter((a) => a.drive_bound)

  if (delReceipt) {
    return (
      <div className="card" style={{ maxWidth: 560, margin: '24px auto' }}>
        <h3 style={{ marginTop: 0 }}>账号已彻底注销</h3>
        <p style={{ color: 'var(--muted)', lineHeight: 1.7 }}>{delReceipt.message}</p>
        <div style={{ fontSize: 13, background: 'var(--panel-2)', padding: 12, borderRadius: 8, marginBottom: 16 }}>
          <div>已向 Google 撤销 Colab 授权：{delReceipt.revoked_colab_count ?? 0} 个</div>
          <div>已向 Google 撤销 Drive 授权：{delReceipt.revoked_drive_count ?? 0} 个</div>
          <div>登录状态：已退出并销毁服务端会话</div>
        </div>
        <p style={{ fontSize: 13, color: 'var(--muted)', lineHeight: 1.6 }}>
          你也可以打开 Google 官方账号管理页，确认本应用的授权已完全移除：
          <br />
          <a href="https://myaccount.google.com/connections" target="_blank" rel="noreferrer">
            https://myaccount.google.com/connections
          </a>
        </p>
        <button className="btn btn-primary btn-sm" onClick={() => { window.location.href = '/' }}>
          返回首页
        </button>
      </div>
    )
  }

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
      {msg && <div className="card" style={{ borderColor: '#22c55e', color: '#22c55e', padding: '10px 14px', fontSize: 13 }}>{msg}</div>}
      {err && <div className="card" style={{ borderColor: '#ef4444', color: '#ef4444', padding: '10px 14px', fontSize: 13 }}>{err}</div>}

      {/* 1. Profile & Logout/Revoke */}
      <div className="card">
        <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap', gap: 12 }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 12 }}>
            {auth.avatarUrl && (
              <img src={auth.avatarUrl} alt="" style={{ width: 42, height: 42, borderRadius: '50%', objectFit: 'cover' }} />
            )}
            <div>
              <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                <strong style={{ fontSize: 16 }}>{auth.name || auth.username}</strong>
                <span className="badge">{auth.role === 'admin' ? '管理员' : '用户'}</span>
                <span className="badge">{isGoogle ? 'Google 登录' : '本地登录'}</span>
              </div>
              <div style={{ fontSize: 13, color: 'var(--muted)', marginTop: 2 }}>{auth.email || auth.username}</div>
            </div>
          </div>

          <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
            <button className="btn btn-sm" onClick={onLogout}>退出登录</button>
            {isGoogle && (
              <button className="btn btn-sm btn-danger" onClick={() => { setDelConfirm(''); setDelModal(true) }}>
                注销账号并撤销授权
              </button>
            )}
          </div>
        </div>

        {!isGoogle && (
          <div style={{ marginTop: 12, fontSize: 13, color: 'var(--muted)' }}>
            当前通过本地管理员密码登录。退出后点击「使用 Google 账号登录」，即可体验多小号独占绑定与个人 Google Drive 存储路径配置。
          </div>
        )}
      </div>

      {/* 2. Bound Google Accounts (Primary + Sub-accounts) */}
      {isGoogle && (
        <div className="card">
          <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', marginBottom: 12, flexWrap: 'wrap', gap: 8 }}>
            <div>
              <h3 style={{ margin: 0 }}>关联的 Google 账号（主号与小号）</h3>
              <div style={{ fontSize: 12.5, color: 'var(--muted)', marginTop: 4 }}>
                已被绑定为小号的 Google 账号不可独立登录本网站；解绑移除后即撤销授权并恢复独立登录。
              </div>
            </div>
            <div style={{ display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap' }}>
              <input
                style={{ width: 110, padding: '5px 8px', fontSize: 13 }}
                value={driveAlias}
                onChange={(e) => setDriveAlias(e.target.value)}
                placeholder="小号别名"
              />
              <button className="btn btn-sm btn-primary" onClick={() => startColabBind(driveAlias)}>
                + 绑定 Colab 算力
              </button>
              <a
                className="btn btn-sm"
                href={`/auth/google/bind-drive?alias=${encodeURIComponent(driveAlias.trim() || 'alt')}`}
                style={{ textDecoration: 'none' }}
              >
                + 授权 Drive 存储
              </a>
            </div>
          </div>

          {loading ? (
            <div style={{ fontSize: 13, color: 'var(--muted)' }}>加载中...</div>
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
              {accounts.map((a) => (
                <div
                  key={a.id}
                  style={{
                    padding: '12px 14px',
                    borderRadius: 8,
                    background: 'var(--panel-2)',
                    display: 'flex',
                    justifyContent: 'space-between',
                    alignItems: 'center',
                    flexWrap: 'wrap',
                    gap: 10,
                  }}
                >
                  <div>
                    <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                      <strong>{a.alias}</strong>
                      <span style={{ fontSize: 13, color: 'var(--muted)' }}>{a.email}</span>
                      {a.is_primary ? <span className="badge badge-green">主登录号</span> : <span className="badge">子账号</span>}
                    </div>
                    <div style={{ display: 'flex', gap: 8, marginTop: 6, fontSize: 12.5 }}>
                      <span className={`badge ${a.colab_bound ? 'badge-green' : ''}`}>
                        Colab 算力：{a.colab_bound ? '已绑定' : '未绑定'}
                      </span>
                      <span className={`badge ${a.drive_bound ? 'badge-green' : ''}`}>
                        Drive 存储：{a.drive_bound ? '已授权' : '未授权'}
                      </span>
                    </div>
                  </div>

                  <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}>
                    {a.colab_bound ? (
                      <button className="btn btn-sm" onClick={() => unbindKind(a.id, 'colab', a.email)}>解除 Colab</button>
                    ) : (
                      <button className="btn btn-sm" onClick={() => startColabBind(a.alias)}>绑定 Colab</button>
                    )}
                    {a.drive_bound ? (
                      <button className="btn btn-sm" onClick={() => unbindKind(a.id, 'drive', a.email)}>解除 Drive</button>
                    ) : (
                      <a
                        className="btn btn-sm"
                        href={`/auth/google/bind-drive?alias=${encodeURIComponent(a.alias)}`}
                        style={{ textDecoration: 'none' }}
                      >
                        授权 Drive
                      </a>
                    )}
                    {!a.is_primary && (
                      <button className="btn btn-sm btn-danger" onClick={() => deleteSubAccount(a.id, a.email)}>移除小号</button>
                    )}
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      )}

      {/* 3. Personal Data Storage Settings */}
      {isGoogle && (
        <div className="card">
          <h3 style={{ marginTop: 0, marginBottom: 4 }}>个人数据存储设置</h3>
          <p style={{ fontSize: 12.5, color: 'var(--muted)', marginTop: 0, marginBottom: 14 }}>
            ComfyUI 模型、依赖库与内置工作流由服务端公共主 Drive 统一提供下载；你的个人成品输出、自定义工作流与转写文本将同步到下面指定的账号与路径。
          </p>

          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(220px, 1fr))', gap: 12 }}>
            <div>
              <label style={{ display: 'block', fontSize: 12.5, color: 'var(--muted)', marginBottom: 4 }}>个人存储账号（需先授权 Drive）</label>
              <select
                value={storage.storage_account_id ?? ''}
                onChange={(e) => setStorage({ ...storage, storage_account_id: e.target.value ? Number(e.target.value) : null })}
              >
                <option value="">暂未指定（仅本地临时保存）</option>
                {driveBoundAccounts.map((a) => (
                  <option key={a.id} value={a.id}>
                    {a.alias} ({a.email})
                  </option>
                ))}
              </select>
            </div>

            <div>
              <label style={{ display: 'block', fontSize: 12.5, color: 'var(--muted)', marginBottom: 4 }}>Drive 根目录路径</label>
              <input
                value={storage.root_folder_path || ''}
                onChange={(e) => setStorage({ ...storage, root_folder_path: e.target.value })}
                placeholder="ColabUI"
              />
            </div>

            <div>
              <label style={{ display: 'block', fontSize: 12.5, color: 'var(--muted)', marginBottom: 4 }}>成品输出子目录</label>
              <input
                value={storage.outputs_subpath || ''}
                onChange={(e) => setStorage({ ...storage, outputs_subpath: e.target.value })}
                placeholder="outputs"
              />
            </div>

            <div>
              <label style={{ display: 'block', fontSize: 12.5, color: 'var(--muted)', marginBottom: 4 }}>自定义工作流子目录</label>
              <input
                value={storage.workflows_subpath || ''}
                onChange={(e) => setStorage({ ...storage, workflows_subpath: e.target.value })}
                placeholder="workflows"
              />
            </div>

            <div>
              <label style={{ display: 'block', fontSize: 12.5, color: 'var(--muted)', marginBottom: 4 }}>转写文本子目录</label>
              <input
                value={storage.transcripts_subpath || ''}
                onChange={(e) => setStorage({ ...storage, transcripts_subpath: e.target.value })}
                placeholder="transcripts"
              />
            </div>
          </div>

          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginTop: 14, flexWrap: 'wrap', gap: 10 }}>
            <label style={{ display: 'inline-flex', alignItems: 'center', gap: 8, fontSize: 13, cursor: 'pointer' }}>
              <input
                type="checkbox"
                style={{ width: 'auto' }}
                checked={!!storage.auto_sync_outputs}
                onChange={(e) => setStorage({ ...storage, auto_sync_outputs: e.target.checked })}
              />
              <span>自动同步个人成品与工作流到该 Drive 路径</span>
            </label>
            <button className="btn btn-sm btn-primary" disabled={savingStorage} onClick={saveStorage}>
              {savingStorage ? '保存并初始化中...' : '保存并初始化 Drive 目录'}
            </button>
          </div>

          {storage.root_folder_id && (
            <div style={{ marginTop: 10, fontSize: 12, color: 'var(--muted)' }}>
              已初始化 Drive 根目录 ID：<code>{storage.root_folder_id}</code>
            </div>
          )}
        </div>
      )}

      {/* Bind Colab Modal */}
      {colabModal && (
        <div className="modal-backdrop" onClick={() => !colabBusy && setColabModal(false)}>
          <div className="modal" style={{ maxWidth: 520 }} onClick={(e) => e.stopPropagation()}>
            <h3 style={{ marginTop: 0 }}>绑定 Colab 算力账号（最小权限）</h3>
            <p style={{ fontSize: 13, color: 'var(--muted)', marginTop: 0 }}>
              仅申请 <code>openid</code> + <code>userinfo.email</code> + <code>colaboratory</code>，不包含 Drive 或 GCP 权限。
            </p>
            <div style={{ marginBottom: 10 }}>
              <label style={{ display: 'block', fontSize: 12.5, marginBottom: 4 }}>账号别名</label>
              <input value={colabAlias} onChange={(e) => setColabAlias(e.target.value)} disabled={colabBusy} />
            </div>
            {colabUrl && (
              <div style={{ marginBottom: 12 }}>
                <div style={{ fontSize: 12.5, marginBottom: 4 }}>第 1 步：打开授权链接并选择要绑定的 Google 账号</div>
                <a href={colabUrl} target="_blank" rel="noreferrer" className="btn btn-sm btn-primary" style={{ textDecoration: 'none' }}>
                  打开 Google 授权页
                </a>
              </div>
            )}
            <div style={{ marginBottom: 12 }}>
              <label style={{ display: 'block', fontSize: 12.5, marginBottom: 4 }}>第 2 步：粘贴页面显示的授权码</label>
              <input
                value={colabCode}
                onChange={(e) => setColabCode(e.target.value)}
                placeholder="4/0A..."
                disabled={colabBusy}
              />
            </div>
            {colabErr && <div className="err-text" style={{ marginBottom: 10 }}>{colabErr}</div>}
            <div style={{ display: 'flex', justifyContent: 'flex-end', gap: 8 }}>
              <button className="btn btn-sm" disabled={colabBusy} onClick={() => setColabModal(false)}>取消</button>
              <button className="btn btn-sm btn-primary" disabled={colabBusy || !colabCode.trim()} onClick={completeColabBind}>
                {colabBusy ? '校验中...' : '确认绑定'}
              </button>
            </div>
          </div>
        </div>
      )}

      {/* Delete Account Modal */}
      {delModal && (
        <div className="modal-backdrop" onClick={() => !delBusy && setDelModal(false)}>
          <div className="modal" style={{ maxWidth: 460 }} onClick={(e) => e.stopPropagation()}>
            <h3 style={{ marginTop: 0, color: '#ef4444' }}>确认注销账号并撤销所有授权？</h3>
            <p style={{ fontSize: 13, color: 'var(--muted)', lineHeight: 1.6 }}>
              此操作将：
              <br />1. 向 Google 撤销你主号及所有已绑定小号的 Colab 与 Drive OAuth 凭据；
              <br />2. 删除服务器上你的账号记录、会话与配置；
              <br />3. 释放已绑定的小号，使其可恢复独立登录。
            </p>
            <div style={{ marginBottom: 12 }}>
              <label style={{ display: 'block', fontSize: 12.5, marginBottom: 4 }}>请输入 <code>DELETE</code> 确认</label>
              <input value={delConfirm} onChange={(e) => setDelConfirm(e.target.value)} placeholder="DELETE" disabled={delBusy} />
            </div>
            <div style={{ display: 'flex', justifyContent: 'flex-end', gap: 8 }}>
              <button className="btn btn-sm" disabled={delBusy} onClick={() => setDelModal(false)}>取消</button>
              <button
                className="btn btn-sm btn-danger"
                disabled={delBusy || delConfirm.trim().toUpperCase() !== 'DELETE'}
                onClick={confirmDeleteAccount}
              >
                {delBusy ? '注销中...' : '确认彻底注销'}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
