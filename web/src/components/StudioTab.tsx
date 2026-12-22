import React, { useEffect, useMemo, useState } from 'react'
import { fmtTime } from '../api'

export default function StudioTab({
  accounts,
  gen,
  setGen,
  onGenerate,
  jobs,
  onCancelJob,
  onDeleteJob,
  onClearFinishedJobs,
  onClearFailedJobs,
  onClearQueuedJobs,
  isPending,
}) {
  const [expandedLogId, setExpandedLogId] = useState('')
  const [previewJob, setPreviewJob] = useState(null)
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(10)

  const genJobs = useMemo(() => {
    const list = (jobs || []).filter((j) => j.type === 'generate')
    return [...list].sort((a, b) => {
      const ta = a.created_at ? Date.parse(a.created_at) : 0
      const tb = b.created_at ? Date.parse(b.created_at) : 0
      if (tb !== ta) return tb - ta
      return String(b.id || '').localeCompare(String(a.id || ''))
    })
  }, [jobs])
  const totalPages = Math.max(1, Math.ceil(genJobs.length / pageSize))
  const safePage = Math.min(page, totalPages)
  const pagedGenJobs = useMemo(
    () => genJobs.slice((safePage - 1) * pageSize, safePage * pageSize),
    [genJobs, safePage, pageSize],
  )
  useEffect(() => {
    if (page > totalPages) setPage(totalPages)
  }, [page, totalPages])
  const hasQueued = genJobs.some((j) => j.status === 'queued')
  const hasFailed = genJobs.some((j) => j.status === 'failed')
  const hasFinished = genJobs.some((j) => j.status === 'succeeded' || j.status === 'failed' || j.status === 'canceled')

  const onlineSessions = useMemo(() => {
    const out = []
    for (const a of accounts || []) {
      for (const s of a.sessions || []) {
        if (!s.orphan) {
          out.push({
            key: `${a.name}/${s.name}`,
            account: a.name,
            sid: s.name,
            hardware: s.hardware || '',
            agentOnline: !!s.agent_online,
            comfyRunning: !!s.comfy_running,
          })
        }
      }
    }
    return out
  }, [accounts])

  const selectedKey = gen.account && gen.sid ? `${gen.account}/${gen.sid}` : ''

  useEffect(() => {
    if (selectedKey && onlineSessions.some((s) => s.key === selectedKey)) return
    const preferred = onlineSessions.find((s) => s.agentOnline) || onlineSessions[0]
    if (preferred) {
      setGen((prev) => ({
        ...prev,
        account: preferred.account,
        sid: preferred.sid,
        hardware: preferred.hardware || prev.hardware,
      }))
    }
  }, [onlineSessions, selectedKey, setGen])

  return (
    <div className="grid-2">
      <form className="card" onSubmit={onGenerate}>
        <h2>ComfyUI 文生图</h2>
        <div className="row field">
          <div>
            <label>内置模板</label>
            <select
              value={gen.template || 'z-image-turbo'}
              onChange={(e) => setGen({ ...gen, template: e.target.value })}
            >
              <option value="z-image-turbo">Z-Image Turbo 文生图</option>
            </select>
          </div>
          <div>
            <label>执行会话 (Session)</label>
            <select
              value={selectedKey}
              onChange={(e) => {
                const picked = onlineSessions.find((s) => s.key === e.target.value)
                if (picked) {
                  setGen({ ...gen, account: picked.account, sid: picked.sid, hardware: picked.hardware || gen.hardware })
                } else {
                  setGen({ ...gen, sid: '' })
                }
              }}
              required
            >
              {onlineSessions.length === 0 && <option value="">暂无可用会话</option>}
              {onlineSessions.map((s) => (
                <option key={s.key} value={s.key}>
                  {s.key} ({s.hardware || '未知'}{s.agentOnline ? ' · 在线' : ' · 离线'}{s.comfyRunning ? ' · ComfyUI运行中' : ''})
                </option>
              ))}
            </select>
          </div>
        </div>

        <div className="field">
          <label>正向提示词 (Prompt)</label>
          <textarea rows={3} value={gen.prompt} onChange={(e) => setGen({ ...gen, prompt: e.target.value })} required />
        </div>

        <div className="field">
          <label>反向提示词</label>
          <textarea rows={2} value={gen.neg_prompt} onChange={(e) => setGen({ ...gen, neg_prompt: e.target.value })} placeholder="可选" />
        </div>

        <div className="row field">
          <div>
            <label>宽 (Width)</label>
            <input type="number" step="64" value={gen.width} onChange={(e) => setGen({ ...gen, width: e.target.value })} />
          </div>
          <div>
            <label>高 (Height)</label>
            <input type="number" step="64" value={gen.height} onChange={(e) => setGen({ ...gen, height: e.target.value })} />
          </div>
          <div>
            <label>步数 (Steps)</label>
            <input type="number" value={gen.steps} onChange={(e) => setGen({ ...gen, steps: e.target.value })} />
          </div>
          <div>
            <label>CFG</label>
            <input type="number" step="0.5" value={gen.cfg} onChange={(e) => setGen({ ...gen, cfg: e.target.value })} />
          </div>
        </div>

        <div className="row field">
          <div>
            <label>Seed (-1 随机)</label>
            <input type="number" value={gen.seed} onChange={(e) => setGen({ ...gen, seed: e.target.value })} />
          </div>
          <div>
            <label>次数 (1-50)</label>
            <input
              type="number"
              min="1"
              max="50"
              value={gen.count ?? 1}
              onChange={(e) => setGen({ ...gen, count: e.target.value })}
            />
          </div>
        </div>

        {onlineSessions.length === 0 && (
          <div className="err-text" style={{ marginBottom: 10 }}>
            暂无可用会话
          </div>
        )}

        <button
          className="btn btn-primary"
          style={{ width: '100%' }}
          type="submit"
          disabled={isPending('job:generate') || !selectedKey}
        >
          {isPending('job:generate')
            ? '提交中...'
            : selectedKey
              ? `开始生成${Number(gen.count) > 1 ? ` ×${Math.min(50, Number(gen.count))}` : ''}（${selectedKey}）`
              : '请先选择执行会话'}
        </button>
      </form>

      <div className="card">
        <div className="flex-between" style={{ marginBottom: 12 }}>
          <h2 style={{ margin: 0 }}>文生图任务 ({genJobs.length})</h2>
          <div className="toolbar">
            {hasQueued && (
              <button
                type="button"
                className="btn btn-sm btn-danger"
                disabled={isPending('jobs:clear_queued')}
                onClick={() => onClearQueuedJobs('generate')}
              >
                {isPending('jobs:clear_queued') ? '清理中...' : '清空队列'}
              </button>
            )}
            {hasFailed && (
              <button
                type="button"
                className="btn btn-sm btn-ghost"
                disabled={isPending('jobs:clear_failed')}
                onClick={() => onClearFailedJobs('generate')}
              >
                {isPending('jobs:clear_failed') ? '清理中...' : '清空失败'}
              </button>
            )}
            {hasFinished && (
              <button
                type="button"
                className="btn btn-sm btn-ghost"
                disabled={isPending('jobs:clear_dl')}
                onClick={() => onClearFinishedJobs('generate')}
              >
                {isPending('jobs:clear_dl') ? '清理中...' : '清空全部'}
              </button>
            )}
          </div>
        </div>

        {genJobs.length === 0 ? (
          <div style={{ color: 'var(--muted)', fontSize: 13.5 }}>暂无任务</div>
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 10, minWidth: 0 }}>
            {pagedGenJobs.map((j) => {
              const finished = j.status === 'succeeded' || j.status === 'failed' || j.status === 'canceled'
              const badgeCls =
                j.status === 'succeeded'
                  ? 'badge-green'
                  : j.status === 'failed'
                    ? 'badge-red'
                    : j.status === 'canceled' || j.status === 'queued'
                      ? ''
                      : 'badge-amber'
              const statusLabel =
                j.status === 'succeeded'
                  ? '成功'
                  : j.status === 'failed'
                    ? '失败'
                    : j.status === 'canceled'
                      ? '已取消'
                      : j.status === 'queued'
                        ? '队列中'
                        : '执行中'
              return (
                <div key={j.id} className="session-card">
                  <div className="session-head">
                    <div className="session-title">
                      <span className={`badge ${badgeCls}`}>{statusLabel}</span>
                      <span style={{ minWidth: 0, overflowWrap: 'anywhere', wordBreak: 'break-word' }}>{j.summary}</span>
                    </div>
                    <div className="toolbar">
                      {j.status === 'succeeded' && j.output_path && (
                        <button
                          type="button"
                          className="btn btn-sm btn-primary"
                          onClick={() => setPreviewJob(j)}
                        >
                          预览
                        </button>
                      )}
                      <button
                        type="button"
                        className="btn btn-sm btn-ghost"
                        onClick={() => setExpandedLogId(expandedLogId === j.id ? '' : j.id)}
                      >
                        {expandedLogId === j.id ? '收起日志' : '日志'}
                      </button>
                      {(j.status === 'running' || j.status === 'queued') && (
                        <button
                          type="button"
                          className="btn btn-sm btn-danger"
                          disabled={isPending(`job:cancel:${j.id}`)}
                          onClick={() => onCancelJob(j.id)}
                        >
                          {isPending(`job:cancel:${j.id}`) ? '取消中...' : '取消'}
                        </button>
                      )}
                      {finished && (
                        <button
                          type="button"
                          className="btn btn-sm btn-ghost"
                          disabled={isPending(`job:delete:${j.id}`)}
                          onClick={() => onDeleteJob(j.id)}
                        >
                          删除
                        </button>
                      )}
                    </div>
                  </div>
                  <div className="session-meta">
                    <span>{j.account} / {j.hardware}</span>
                    {j.created_at && <span>{fmtTime(j.created_at)}</span>}
                    {j.output_path && <span style={{ wordBreak: 'break-all' }}>{j.output_path}</span>}
                  </div>
                  {j.error && <div className="err-text">{j.error}</div>}
                  {expandedLogId === j.id && <pre className="whisper-log">{j.logs || '等待日志输出...'}</pre>}
                </div>
              )
            })}
            {genJobs.length > 0 && (
              <div className="flex-between" style={{ marginTop: 4, paddingTop: 10, borderTop: '1px solid var(--border-subtle)' }}>
                <div className="toolbar">
                  <select
                    style={{ width: 'auto', height: 32, padding: '0 8px', fontSize: 12.5 }}
                    value={pageSize}
                    onChange={(e) => {
                      setPageSize(Number(e.target.value))
                      setPage(1)
                    }}
                  >
                    <option value={10}>10 / 页</option>
                    <option value={20}>20 / 页</option>
                    <option value={50}>50 / 页</option>
                  </select>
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
            )}
          </div>
        )}
      </div>

      {previewJob && (
        <div className="modal-backdrop" onClick={() => setPreviewJob(null)}>
          <div className="modal" style={{ maxWidth: 720 }} onClick={(e) => e.stopPropagation()}>
            <div className="modal-head">
              <strong style={{ fontSize: 14, wordBreak: 'break-word' }}>{previewJob.summary}</strong>
              <div className="toolbar">
                <a
                  className="btn btn-sm btn-ghost"
                  href={`/api/jobs/${encodeURIComponent(previewJob.id)}/image`}
                  download={`${previewJob.id}.png`}
                >
                  下载
                </a>
                <button type="button" className="btn btn-sm" onClick={() => setPreviewJob(null)}>
                  关闭
                </button>
              </div>
            </div>
            <div style={{ marginTop: 12, textAlign: 'center' }}>
              <img
                src={`/api/jobs/${encodeURIComponent(previewJob.id)}/image`}
                alt={previewJob.summary}
                style={{ maxWidth: '100%', maxHeight: '70vh', borderRadius: 10, display: 'inline-block' }}
              />
              {previewJob.output_path && (
                <div className="hint" style={{ marginTop: 8, wordBreak: 'break-all' }}>
                  {previewJob.output_path}
                </div>
              )}
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
