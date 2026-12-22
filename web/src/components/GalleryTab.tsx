import React from 'react'
import { fmtBytes } from '../api'

export default function GalleryTab({ auth, outputs, refreshOutputsOnly, onSelectLightbox, onGoSettings, isPending }) {
  const isGoogle = auth?.authMode === 'google'
  return (
    <div>
      <div className="row" style={{ justifyContent: 'space-between', marginBottom: 16 }}>
        <h2 style={{ margin: 0 }}>
          {isGoogle ? '个人成品图库（同步至个人 Google Drive）' : 'AI_Studio 成品图库（统一归档在 acc1 主仓）'}
        </h2>
        <button
          className="btn btn-sm"
          style={{ flex: '0 0 auto' }}
          disabled={isPending('refresh:outputs')}
          onClick={refreshOutputsOnly}
        >
          {isPending('refresh:outputs') ? '刷新中...' : '刷新图库'}
        </button>
      </div>
      {outputs.length === 0 ? (
        <div className="card" style={{ textAlign: 'center', padding: '32px 20px', color: 'var(--muted)' }}>
          <div style={{ marginBottom: 10 }}>
            {isGoogle ? '暂无个人成品图片。请先在「个人设置」中绑定 Google Drive 并设置输出目录。' : '暂无成品图片。'}
          </div>
          {isGoogle && onGoSettings && (
            <button className="btn btn-sm btn-primary" onClick={onGoSettings}>
              前往个人设置
            </button>
          )}
        </div>
      ) : (
        <div className="gallery">
          {outputs.map((o) => (
            <div className="img-card" key={o.id} onClick={() => onSelectLightbox(o)}>
              <img src={`/api/drive/file/${o.id}`} alt={o.name} loading="lazy" />
              <div className="img-meta">
                <div style={{ color: 'var(--text)' }}>{o.name}</div>
                <div>{o.day} · {fmtBytes(o.size_bytes)}</div>
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  )
}
