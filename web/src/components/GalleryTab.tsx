import React from 'react'
import { fmtBytes } from '../api'

export default function GalleryTab({ outputs, refreshOutputsOnly, onSelectLightbox, isPending }) {
  return (
    <div>
      <div className="row" style={{ justifyContent: 'space-between', marginBottom: 16 }}>
        <h2 style={{ margin: 0 }}>AI_Studio 成品图库（统一归档在 acc1 主仓）</h2>
        <button
          className="btn btn-sm"
          style={{ flex: '0 0 auto' }}
          disabled={isPending('refresh:outputs')}
          onClick={refreshOutputsOnly}
        >
          {isPending('refresh:outputs') ? '刷新中...' : '刷新图库'}
        </button>
      </div>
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
    </div>
  )
}
