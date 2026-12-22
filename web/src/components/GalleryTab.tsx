import React from 'react'
import { fmtBytes } from '../api'

export default function GalleryTab({ auth, outputs, refreshOutputsOnly, onSelectLightbox, onGoSettings, isPending }) {
  const isGoogle = auth?.authMode === 'google'
  return (
    <div>
      <div className="row" style={{ justifyContent: 'space-between', marginBottom: 16 }}>
        <h2 style={{ margin: 0 }}>成品图库</h2>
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
          <div style={{ marginBottom: 10 }}>暂无图片</div>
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
