import React, { useEffect, useMemo, useState } from 'react'
import { fmtBytes } from '../api'

export default function GalleryTab({ auth, outputs, refreshOutputsOnly, onSelectLightbox, onGoSettings, isPending }) {
  const isGoogle = auth?.authMode === 'google'
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(20)

  const sortedOutputs = useMemo(() => {
    return [...(outputs || [])].sort((a, b) => {
      const ta = a.modified_time || a.created_time ? Date.parse(a.modified_time || a.created_time) : 0
      const tb = b.modified_time || b.created_time ? Date.parse(b.modified_time || b.created_time) : 0
      if (tb !== ta) return tb - ta
      const da = String(a.day || '')
      const db = String(b.day || '')
      if (db !== da) return db.localeCompare(da)
      return String(b.name || '').localeCompare(String(a.name || ''))
    })
  }, [outputs])

  const totalPages = Math.max(1, Math.ceil(sortedOutputs.length / pageSize))
  const safePage = Math.min(page, totalPages)
  const pagedOutputs = useMemo(
    () => sortedOutputs.slice((safePage - 1) * pageSize, safePage * pageSize),
    [sortedOutputs, safePage, pageSize],
  )

  useEffect(() => {
    if (page > totalPages) setPage(totalPages)
  }, [page, totalPages])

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
      {sortedOutputs.length === 0 ? (
        <div className="card" style={{ textAlign: 'center', padding: '32px 20px', color: 'var(--muted)' }}>
          <div style={{ marginBottom: 10 }}>暂无图片</div>
          {isGoogle && onGoSettings && (
            <button className="btn btn-sm btn-primary" onClick={onGoSettings}>
              前往个人设置
            </button>
          )}
        </div>
      ) : (
        <>
          <div className="gallery">
            {pagedOutputs.map((o) => (
              <div className="img-card" key={o.id} onClick={() => onSelectLightbox(o)}>
                <img src={`/api/drive/file/${o.id}`} alt={o.name} loading="lazy" />
                <div className="img-meta">
                  <div style={{ color: 'var(--text)' }}>{o.name}</div>
                  <div>{o.day} · {fmtBytes(o.size_bytes)}</div>
                </div>
              </div>
            ))}
          </div>
          <div className="flex-between" style={{ marginTop: 16, paddingTop: 12, borderTop: '1px solid var(--border-subtle)' }}>
            <div className="toolbar">
              <select
                style={{ width: 'auto', height: 32, padding: '0 8px', fontSize: 12.5 }}
                value={pageSize}
                onChange={(e) => {
                  setPageSize(Number(e.target.value))
                  setPage(1)
                }}
              >
                <option value={20}>20 / 页</option>
                <option value={40}>40 / 页</option>
                <option value={80}>80 / 页</option>
              </select>
              <span style={{ fontSize: 12.5, color: 'var(--muted)', fontVariantNumeric: 'tabular-nums' }}>
                共 {sortedOutputs.length} 张
              </span>
            </div>
            <div className="toolbar">
              <button
                type="button"
                className="btn btn-sm"
                disabled={safePage <= 1}
                onClick={() => setPage((p) => Math.max(1, p - 1))}
              >
                上一页
              </button>
              <span style={{ fontSize: 12.5, color: 'var(--muted)', fontVariantNumeric: 'tabular-nums' }}>
                {safePage} / {totalPages}
              </span>
              <button
                type="button"
                className="btn btn-sm"
                disabled={safePage >= totalPages}
                onClick={() => setPage((p) => Math.min(totalPages, p + 1))}
              >
                下一页
              </button>
            </div>
          </div>
        </>
      )}
    </div>
  )
}
