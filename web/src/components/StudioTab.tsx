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
  isPending,
}) {
  const [expandedLogId, setExpandedLogId] = useState('')
  const [previewJob, setPreviewJob] = useState(null)

  const genJobs = useMemo(() => (jobs || []).filter((j) => j.type === 'generate'), [jobs])
  const runningGenJob = genJobs.find((j) => j.status === 'running')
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

        <div className="hint" style={{ marginBottom: 12, lineHeight: 1.5 }}>
          通过所选会话直接调用 ComfyUI CLI/API 执行；所需模型：
          <code>z_image_turbo_int8_convrot.safetensors</code>、
          <code>qwen_3_4b_fp8_mixed.safetensors</code>、
          <code>ae.safetensors</code>。若环境未搭建、缺少模型或 ComfyUI 未启动，将直接返回具体报错。
        </div>

        <div className="field">
          <label>正向提示词 (Prompt)</label>
          <textarea rows={3} value={gen.prompt} onChange={(e) => setGen({ ...gen, prompt: e.target.value })} required />
        </div>

        <div className="field">
          <label>反向提示词 (可选)</label>
          <textarea rows={2} value={gen.neg_prompt} onChange={(e) => setGen({ ...gen, neg_prompt: e.target.value })} placeholder="Z-Image Turbo 通常可留空" />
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
        </div>

        {onlineSessions.length === 0 && (
          <div className="err-text" style={{ marginBottom: 10 }}>
            当前没有可用会话，请先前往「账号与会话」启动一个 Colab 会话。
          </div>
        )}

        {runningGenJob ? (
          <button
            className="btn btn-danger"
            style={{ width: '100%' }}
            type="button"
            disabled={isPending(`job:cancel:${runningGenJob.id}`)}
            onClick={() => onCancelJob(runningGenJob.id)}
          >
            {isPending(`job:cancel:${runningGenJob.id}`) ? '取消中...' : '取消当前生成任务'}
          </button>
        ) : (
          <button
            className="btn btn-primary"
            style={{ width: '100%' }}
            type="submit"
            disabled={isPending('job:generate') || !selectedKey}
          >
            {isPending('job:generate')
              ? '提交中...'
              : selectedKey
                ? `开始生成（${selectedKey}）`
                : '请先选择执行会话'}
          </button>
        )}
      </form>

      <div className="card">
        <div className="flex-between" style={{ marginBottom: 12 }}>
          <h2 style={{ margin: 0 }}>文生图任务 ({genJobs.length})</h2>
          <div className="toolbar">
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
          <div style={{ color: 'var(--muted)', fontSize: 13.5 }}>暂无文生图任务，选择会话并提交后将显示在这里。</div>
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 10, maxHeight: '72vh', overflowY: 'auto' }}>
            {genJobs.map((j) => {
              const finished = j.status === 'succeeded' || j.status === 'failed' || j.status === 'canceled'
              const badgeCls =
                j.status === 'succeeded'
                  ? 'badge-green'
                  : j.status === 'failed'
                    ? 'badge-red'
                    : j.status === 'canceled'
                      ? ''
                      : 'badge-amber'
              const statusLabel =
                j.status === 'succeeded'
                  ? '成功'
                  : j.status === 'failed'
                    ? '失败'
                    : j.status === 'canceled'
                      ? '已取消'
                      : '执行中'
              return (
                <div key={j.id} className="session-card">
                  <div className="session-head">
                    <div className="session-title" style={{ minWidth: 0 }}>
                      <span className={`badge ${badgeCls}`}>{statusLabel}</span>
                      <span style={{ wordBreak: 'break-word' }}>{j.summary}</span>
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
