import React from 'react'
import { fmtBytes } from '../api'

export default function StudioTab({
  accounts,
  ckptList,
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
  return (
    <div className="grid-2">
      <form className="card" onSubmit={onGenerate}>
        <h2>ComfyUI 文生图</h2>
        <div className="row field">
          <div>
            <label>算力账号</label>
            <select value={gen.account} onChange={(e) => setGen({ ...gen, account: e.target.value })}>
              {accounts.map((a) => (
                <option key={a.name} value={a.name}>{a.name}</option>
              ))}
            </select>
          </div>
          <div>
            <label>硬件规格</label>
            <select value={gen.hardware} onChange={(e) => setGen({ ...gen, hardware: e.target.value })}>
              <option value="T4">T4 GPU (免费推荐)</option>
              <option value="L4">L4 GPU (Pro)</option>
              <option value="A100">A100 GPU (Pro+)</option>
              <option value="CPU">CPU (无卡测试)</option>
            </select>
          </div>
        </div>

        <div className="field">
          <label>底模 (AI_Studio/models/checkpoints)</label>
          <select value={gen.checkpoint} onChange={(e) => setGen({ ...gen, checkpoint: e.target.value })}>
            {ckptList.length === 0 && <option value={gen.checkpoint}>{gen.checkpoint}</option>}
            {ckptList.map((m) => (
              <option key={m.id} value={m.name}>{m.name} ({fmtBytes(m.size_bytes)})</option>
            ))}
          </select>
        </div>

        <div className="field">
          <label>正向提示词 (Prompt)</label>
          <textarea rows={3} value={gen.prompt} onChange={(e) => setGen({ ...gen, prompt: e.target.value })} required />
        </div>

        <div className="field">
          <label>反向提示词 (Negative Prompt)</label>
          <textarea rows={2} value={gen.neg_prompt} onChange={(e) => setGen({ ...gen, neg_prompt: e.target.value })} />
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
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, paddingTop: 20 }}>
            <input
              type="checkbox"
              style={{ width: 16, height: 16 }}
              checked={gen.auto_stop}
              onChange={(e) => setGen({ ...gen, auto_stop: e.target.checked })}
            />
            <span style={{ fontSize: 13 }}>生成完自动停机省额度</span>
          </div>
        </div>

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
          <button className="btn btn-primary" style={{ width: '100%' }} type="submit" disabled={isPending('job:generate')}>
            {isPending('job:generate') ? '提交中...' : `开始生成（走 ${gen.account} · ${gen.hardware}）`}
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
