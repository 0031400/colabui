import React, { useEffect, useMemo } from 'react'

export default function StudioTab({
  accounts,
  gen,
  setGen,
  onGenerate,
  jobs,
  activeJob,
  setSelectedJobId,
  onCancelJob,
  isPending,
}) {
  const runningGenJob = jobs.find((j) => j.type === 'generate' && j.status === 'running')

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
        <div className="row" style={{ justifyContent: 'space-between', marginBottom: 12 }}>
          <h2 style={{ margin: 0 }}>实时任务与日志</h2>
          <select
            style={{ width: 220, flex: '0 0 auto', padding: '5px 8px', fontSize: 12 }}
            value={activeJob?.id || ''}
            onChange={(e) => setSelectedJobId(e.target.value)}
          >
            {jobs.length === 0 && <option value="">暂无任务</option>}
            {jobs.map((j) => (
              <option key={j.id} value={j.id}>
                [{j.status}] {j.summary}
              </option>
            ))}
          </select>
        </div>

        {activeJob ? (
          <>
            <div className="row" style={{ marginBottom: 10, flexWrap: 'wrap', gap: 8, alignItems: 'center' }}>
              <span className={`badge ${activeJob.status === 'succeeded' ? 'badge-green' : activeJob.status === 'failed' ? 'badge-red' : activeJob.status === 'canceled' ? '' : 'badge-amber'}`}>
                {activeJob.status}
              </span>
              <span className="badge">{activeJob.account} / {activeJob.hardware}</span>
              {activeJob.output_path && <span className="badge badge-green">{activeJob.output_path}</span>}
              {activeJob.status === 'running' && (
                <button
                  className="btn btn-sm btn-danger"
                  style={{ marginLeft: 'auto' }}
                  disabled={isPending(`job:cancel:${activeJob.id}`)}
                  onClick={() => onCancelJob(activeJob.id)}
                >
                  {isPending(`job:cancel:${activeJob.id}`) ? '取消中...' : '取消任务'}
                </button>
              )}
            </div>
            {activeJob.error && <div className="err-text" style={{ marginBottom: 8 }}>{activeJob.error}</div>}
            <div className="log-box">{activeJob.logs || '等待日志输出...'}</div>
          </>
        ) : (
          <div style={{ color: 'var(--muted)', fontSize: 14 }}>提交生图或离线下载任务后，这里会实时显示执行日志。</div>
        )}
      </div>
    </div>
  )
}
