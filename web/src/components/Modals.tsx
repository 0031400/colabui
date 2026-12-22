import React from 'react'
import { MODEL_CATEGORIES } from '../api'

export default function Modals({
  renameTarget,
  setRenameTarget,
  renameValue,
  setRenameValue,
  onConfirmRename,
  moveTarget,
  setMoveTarget,
  moveCategory,
  setMoveCategory,
  onConfirmMove,
  modelOpErr,
  cfgModal,
  setCfgModal,
  cfgPublicUrl,
  setCfgPublicUrl,
  cfgMsg,
  onSaveConfig,
  pwModal,
  setPwModal,
  pwForm,
  setPwForm,
  pwMsg,
  onChangePassword,
  oauthModal,
  setOauthModal,
  oauthAcc,
  setOauthAcc,
  oauthUrl,
  oauthCode,
  setOauthCode,
  oauthMsg,
  onStartOAuth,
  onCompleteOAuth,
  lightbox,
  setLightbox,
  isPending,
}) {
  return (
    <>
      {renameTarget && (
        <div className="modal-backdrop" onClick={() => setRenameTarget(null)}>
          <form className="modal" onClick={(e) => e.stopPropagation()} onSubmit={onConfirmRename}>
            <h3>重命名模型文件</h3>
            <div style={{ fontSize: 13, color: 'var(--muted)', marginBottom: 12 }}>
              所在目录：models/{renameTarget.category}
            </div>
            <div className="field">
              <label>新文件名</label>
              <input value={renameValue} onChange={(e) => setRenameValue(e.target.value)} required autoFocus />
            </div>
            {modelOpErr && <div className="err-text">{modelOpErr}</div>}
            <div className="row" style={{ marginTop: 14 }}>
              <button type="button" className="btn" disabled={isPending('modal:rename')} onClick={() => setRenameTarget(null)}>取消</button>
              <button type="submit" className="btn btn-primary" disabled={isPending('modal:rename')}>
                {isPending('modal:rename') ? '重命名中...' : '确认重命名'}
              </button>
            </div>
          </form>
        </div>
      )}

      {moveTarget && (
        <div className="modal-backdrop" onClick={() => setMoveTarget(null)}>
          <form className="modal" onClick={(e) => e.stopPropagation()} onSubmit={onConfirmMove}>
            <h3>移动模型分类</h3>
            <div style={{ fontSize: 13, color: 'var(--muted)', marginBottom: 12, wordBreak: 'break-all' }}>
              文件：{moveTarget.name}
            </div>
            <div className="field">
              <label>目标目录</label>
              <select value={moveCategory} onChange={(e) => setMoveCategory(e.target.value)}>
                {MODEL_CATEGORIES.map((c) => (
                  <option key={c} value={c}>models/{c}</option>
                ))}
              </select>
            </div>
            {modelOpErr && <div className="err-text">{modelOpErr}</div>}
            <div className="row" style={{ marginTop: 14 }}>
              <button type="button" className="btn" disabled={isPending('modal:move')} onClick={() => setMoveTarget(null)}>取消</button>
              <button type="submit" className="btn btn-primary" disabled={isPending('modal:move')}>
                {isPending('modal:move') ? '移动中...' : '确认移动'}
              </button>
            </div>
          </form>
        </div>
      )}

      {cfgModal && (
        <div className="modal-backdrop" onClick={() => setCfgModal(false)}>
          <form className="modal" onClick={(e) => e.stopPropagation()} onSubmit={onSaveConfig}>
            <h3>转发公网地址设置</h3>
            <div style={{ fontSize: 13, color: 'var(--muted)', marginBottom: 12 }}>
              Colab 容器内的反向隧道代理将主动回连到此地址（支持 IP:端口 或反代后的 HTTPS 域名）。
            </div>
            <div className="field">
              <label>公网地址 (public_url)</label>
              <input
                value={cfgPublicUrl}
                onChange={(e) => setCfgPublicUrl(e.target.value)}
                placeholder="例如 http://1.2.3.4:7865 或 https://colab.example.com"
              />
            </div>
            {cfgMsg && <div className={cfgMsg.includes('成功') ? 'ok-text' : 'err-text'}>{cfgMsg}</div>}
            <div className="row" style={{ marginTop: 14 }}>
              <button type="button" className="btn" disabled={isPending('modal:cfg')} onClick={() => setCfgModal(false)}>取消</button>
              <button type="submit" className="btn btn-primary" disabled={isPending('modal:cfg')}>
                {isPending('modal:cfg') ? '保存中...' : '保存配置'}
              </button>
            </div>
          </form>
        </div>
      )}

      {pwModal && (
        <div className="modal-backdrop" onClick={() => setPwModal(false)}>
          <form className="modal" onClick={(e) => e.stopPropagation()} onSubmit={onChangePassword}>
            <h3>修改管理员密码</h3>
            <div className="field">
              <label>原密码</label>
              <input type="password" value={pwForm.old_password} onChange={(e) => setPwForm({ ...pwForm, old_password: e.target.value })} required />
            </div>
            <div className="field">
              <label>新密码（至少 8 位）</label>
              <input type="password" value={pwForm.new_password} onChange={(e) => setPwForm({ ...pwForm, new_password: e.target.value })} required />
            </div>
            {pwMsg && <div className={pwMsg.includes('成功') ? 'ok-text' : 'err-text'}>{pwMsg}</div>}
            <div className="row" style={{ marginTop: 14 }}>
              <button type="button" className="btn" disabled={isPending('modal:pw')} onClick={() => setPwModal(false)}>取消</button>
              <button type="submit" className="btn btn-primary" disabled={isPending('modal:pw')}>
                {isPending('modal:pw') ? '保存中...' : '保存新密码'}
              </button>
            </div>
          </form>
        </div>
      )}

      {oauthModal && (
        <div className="modal-backdrop" onClick={() => setOauthModal(false)}>
          <div className="modal" onClick={(e) => e.stopPropagation()}>
            <h3>添加 / 重登 Google 算力账号</h3>
            <div className="field">
              <label>账号别名（如 acc3）</label>
              <input value={oauthAcc} onChange={(e) => setOauthAcc(e.target.value)} />
            </div>
            <button
              className="btn btn-primary"
              style={{ width: '100%', marginBottom: 12 }}
              disabled={isPending('oauth:start')}
              onClick={onStartOAuth}
            >
              {isPending('oauth:start') ? '获取中...' : '1. 获取 Google OAuth 授权链接'}
            </button>
            {oauthUrl && (
              <div className="field">
                <label>点击打开链接（建议无痕窗口登录目标 Google 账号）</label>
                <a href={oauthUrl} target="_blank" rel="noreferrer" style={{ color: '#818cf8', wordBreak: 'break-all', fontSize: 13 }}>
                  {oauthUrl}
                </a>
              </div>
            )}
            <div className="field">
              <label>2. 粘贴浏览器返回的授权码</label>
              <input value={oauthCode} onChange={(e) => setOauthCode(e.target.value)} placeholder="粘贴授权码..." />
            </div>
            {oauthMsg && <div className={oauthMsg.includes('成功') ? 'ok-text' : 'err-text'}>{oauthMsg}</div>}
            <div className="row" style={{ marginTop: 14 }}>
              <button className="btn" disabled={isPending('oauth:complete')} onClick={() => setOauthModal(false)}>关闭</button>
              <button
                className="btn btn-primary"
                onClick={onCompleteOAuth}
                disabled={!oauthCode || isPending('oauth:complete')}
              >
                {isPending('oauth:complete') ? '校验中...' : '完成登录'}
              </button>
            </div>
          </div>
        </div>
      )}

      {lightbox && (
        <div className="modal-backdrop" onClick={() => setLightbox(null)}>
          <div className="modal" style={{ maxWidth: 820 }} onClick={(e) => e.stopPropagation()}>
            <div className="row" style={{ justifyContent: 'space-between', marginBottom: 10 }}>
              <strong>{lightbox.name}</strong>
              <div className="row" style={{ flex: '0 0 auto' }}>
                <a className="btn btn-sm btn-primary" href={`/api/drive/file/${lightbox.id}`} download={lightbox.name}>下载原图</a>
                <button className="btn btn-sm" onClick={() => setLightbox(null)}>关闭</button>
              </div>
            </div>
            <img src={`/api/drive/file/${lightbox.id}`} alt={lightbox.name} style={{ width: '100%', borderRadius: 8 }} />
          </div>
        </div>
      )}
    </>
  )
}
