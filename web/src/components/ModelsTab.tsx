import React, { useState } from 'react'
import { MODEL_CATEGORIES, fmtBytes, fmtTime, inferFilenameFromUrl } from '../api'

export default function ModelsTab({
  mode = 'admin',
  models,
  allModels,
  filteredModels,
  totalModelBytes,
  modelCatFilter,
  setModelCatFilter,
  modelSearch,
  setModelSearch,
  refreshModelsAndQuota,
  onOpenRename,
  onOpenMove,
  onDeleteModel,
  masterModels,
  onImportMasterModel,
  accounts,
  dl,
  setDl,
  onDownloadModel,
  latestDlJob,
  onCancelJob,
  isPending,
}: any) {
  const isUserMode = mode === 'user'
  const [rightTab, setRightTab] = useState<'master' | 'remote'>(isUserMode ? 'master' : 'remote')
  const [masterCatFilter, setMasterCatFilter] = useState('all')
  const [masterSearch, setMasterSearch] = useState('')
  const dlRunning = latestDlJob?.status === 'running'

  const allMasterModels = isUserMode
    ? MODEL_CATEGORIES.flatMap((cat) => ((masterModels && masterModels[cat]) || []).map((m: any) => ({ ...m, category: cat })))
    : []
  const filteredMasterModels = allMasterModels.filter((m: any) => {
    if (masterCatFilter !== 'all' && m.category !== masterCatFilter) return false
    if (masterSearch.trim() && !m.name.toLowerCase().includes(masterSearch.trim().toLowerCase())) return false
    return true
  })

  return (
    <div className="grid-2">
      <div className="card">
        <div className="row" style={{ justifyContent: 'space-between', marginBottom: 12 }}>
          <h2 style={{ margin: 0 }}>
            {isUserMode ? '我的模型库' : '内置 Drive 模型管理'}（共 {allModels.length} 个 · {fmtBytes(totalModelBytes)}）
          </h2>
          <button
            className="btn btn-sm"
            style={{ flex: '0 0 auto' }}
            disabled={isPending('refresh:models')}
            onClick={() => refreshModelsAndQuota(true)}
          >
            {isPending('refresh:models') ? '刷新中...' : '刷新列表'}
          </button>
        </div>

        <div className="pill-bar">
          <button
            className={`pill ${modelCatFilter === 'all' ? 'active' : ''}`}
            onClick={() => setModelCatFilter('all')}
          >
            全部 ({allModels.length})
          </button>
          {MODEL_CATEGORIES.map((cat) => {
            const cnt = (models[cat] || []).length
            return (
              <button
                key={cat}
                className={`pill ${modelCatFilter === cat ? 'active' : ''}`}
                onClick={() => setModelCatFilter(cat)}
              >
                {cat} ({cnt})
              </button>
            )
          })}
        </div>

        <div className="field">
          <input
            placeholder="按文件名搜索模型..."
            value={modelSearch}
            onChange={(e) => setModelSearch(e.target.value)}
          />
        </div>

        {filteredModels.length === 0 ? (
          <div style={{ color: 'var(--muted)', fontSize: 14, padding: '24px 0', textAlign: 'center' }}>
            {isUserMode
              ? '当前分类下暂无模型文件，可在右侧「从内置 Drive 下载」或「远程直链下载」添加。'
              : '当前分类下暂无模型文件，可在右侧粘贴直链离线拉取。'}
          </div>
        ) : (
          filteredModels.map((m: any) => (
            <div className="file-row" key={m.id}>
              <div className="file-info">
                <div className="file-name">{m.name}</div>
                <div className="file-sub">
                  <span className="badge">models/{m.category}</span>
                  <span>{fmtBytes(m.size_bytes)}</span>
                  {m.modified_time && <span>{fmtTime(m.modified_time)}</span>}
                </div>
              </div>
              <div className="file-actions">
                <button className="btn btn-sm" disabled={isPending(`model:del:${m.id}`)} onClick={() => onOpenRename(m)}>重命名</button>
                <button className="btn btn-sm" disabled={isPending(`model:del:${m.id}`)} onClick={() => onOpenMove(m)}>移动</button>
                <button className="btn btn-sm btn-danger" disabled={isPending(`model:del:${m.id}`)} onClick={() => onDeleteModel(m)}>
                  {isPending(`model:del:${m.id}`) ? '删除中...' : '删除'}
                </button>
              </div>
            </div>
          ))
        )}
      </div>

      <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
        <div className="card">
          {isUserMode && (
            <div className="pill-bar" style={{ marginBottom: 14 }}>
              <button
                type="button"
                className={`pill ${rightTab === 'master' ? 'active' : ''}`}
                onClick={() => setRightTab('master')}
              >
                从内置 Drive 下载 ({allMasterModels.length})
              </button>
              <button
                type="button"
                className={`pill ${rightTab === 'remote' ? 'active' : ''}`}
                onClick={() => setRightTab('remote')}
              >
                远程直链下载
              </button>
            </div>
          )}

          {isUserMode && rightTab === 'master' ? (
            <div>
              <h2 style={{ marginTop: 0, marginBottom: 10 }}>内置 Drive 模型目录</h2>
              <div className="pill-bar">
                <button
                  type="button"
                  className={`pill ${masterCatFilter === 'all' ? 'active' : ''}`}
                  onClick={() => setMasterCatFilter('all')}
                >
                  全部 ({allMasterModels.length})
                </button>
                {MODEL_CATEGORIES.map((cat) => {
                  const cnt = ((masterModels && masterModels[cat]) || []).length
                  if (cnt === 0) return null
                  return (
                    <button
                      type="button"
                      key={cat}
                      className={`pill ${masterCatFilter === cat ? 'active' : ''}`}
                      onClick={() => setMasterCatFilter(cat)}
                    >
                      {cat} ({cnt})
                    </button>
                  )
                })}
              </div>
              <div className="field">
                <input
                  placeholder="搜索内置 Drive 模型..."
                  value={masterSearch}
                  onChange={(e) => setMasterSearch(e.target.value)}
                />
              </div>
              <div style={{ maxHeight: 420, overflowY: 'auto' }}>
                {filteredMasterModels.length === 0 ? (
                  <div style={{ color: 'var(--muted)', fontSize: 13.5, padding: '20px 0', textAlign: 'center' }}>
                    内置 Drive 当前分类下暂无模型
                  </div>
                ) : (
                  filteredMasterModels.map((m: any) => (
                    <div className="file-row" key={m.id}>
                      <div className="file-info">
                        <div className="file-name">{m.name}</div>
                        <div className="file-sub">
                          <span className="badge">models/{m.category}</span>
                          <span>{fmtBytes(m.size_bytes)}</span>
                        </div>
                      </div>
                      <div className="file-actions">
                        <button
                          type="button"
                          className="btn btn-sm btn-primary"
                          disabled={dlRunning || isPending(`model:import:${m.id}`)}
                          onClick={() => onImportMasterModel && onImportMasterModel(m)}
                        >
                          {isPending(`model:import:${m.id}`) ? '提交中...' : '下载到我的库'}
                        </button>
                      </div>
                    </div>
                  ))
                )}
              </div>
            </div>
          ) : (
            <form onSubmit={onDownloadModel}>
              <h2 style={{ marginTop: 0 }}>
                {isUserMode ? '远程直链下载（直传我的模型库）' : '远程直链离线下载（Colab CPU 直传内置主仓）'}
              </h2>
              <div className="row field">
                <div>
                  <label>执行下载账号（免费 CPU）</label>
                  <select value={dl.account} onChange={(e) => setDl({ ...dl, account: e.target.value })}>
                    {accounts.map((a: any) => <option key={a.name} value={a.name}>{a.name}</option>)}
                  </select>
                </div>
                <div>
                  <label>存入目录</label>
                  <select value={dl.category} onChange={(e) => setDl({ ...dl, category: e.target.value })}>
                    {MODEL_CATEGORIES.map((c) => (
                      <option key={c} value={c}>models/{c}</option>
                    ))}
                  </select>
                </div>
              </div>
              <div className="field">
                <label>远程下载直链（HuggingFace / Civitai / 任意直链）</label>
                <input
                  value={dl.url}
                  onChange={(e) => {
                    const val = e.target.value
                    const guessed = inferFilenameFromUrl(val)
                    setDl((prev: any) => ({
                      ...prev,
                      url: val,
                      filename: prev.filename ? prev.filename : guessed,
                    }))
                  }}
                  placeholder="https://huggingface.co/.../resolve/main/xxx.safetensors"
                  required
                />
              </div>
              <div className="field">
                <label>保存文件名（粘贴直链自动识别，可手动修改）</label>
                <input
                  value={dl.filename}
                  onChange={(e) => setDl({ ...dl, filename: e.target.value })}
                  placeholder="例如 flux1-dev-fp8.safetensors"
                  required
                />
              </div>
              <div className="field">
                <label>可选 API Token（Bearer，用于 HF 受限模型或 Civitai）</label>
                <input
                  type="password"
                  value={dl.token}
                  onChange={(e) => setDl({ ...dl, token: e.target.value })}
                  placeholder="公开直链可留空"
                />
              </div>
              {dlRunning ? (
                <button
                  className="btn btn-danger"
                  style={{ width: '100%' }}
                  type="button"
                  disabled={isPending(`job:cancel:${latestDlJob.id}`)}
                  onClick={() => onCancelJob(latestDlJob.id)}
                >
                  {isPending(`job:cancel:${latestDlJob.id}`) ? '取消中...' : '取消当前下载任务'}
                </button>
              ) : (
                <button className="btn btn-primary" style={{ width: '100%' }} type="submit" disabled={isPending('job:download')}>
                  {isPending('job:download') ? '提交中...' : '开始云端离线拉取（不走本机流量）'}
                </button>
              )}
            </form>
          )}
        </div>

        {latestDlJob && (
          <div className="card">
            <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', marginBottom: 10 }}>
              <h3 style={{ margin: 0 }}>最近下载 / 导入任务</h3>
              <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                <span className={`badge ${latestDlJob.status === 'succeeded' ? 'badge-green' : latestDlJob.status === 'failed' ? 'badge-red' : latestDlJob.status === 'canceled' ? '' : 'badge-amber'}`}>
                  {latestDlJob.status}
                </span>
                {dlRunning && (
                  <button
                    className="btn btn-sm btn-danger"
                    disabled={isPending(`job:cancel:${latestDlJob.id}`)}
                    onClick={() => onCancelJob(latestDlJob.id)}
                  >
                    {isPending(`job:cancel:${latestDlJob.id}`) ? '取消中...' : '取消'}
                  </button>
                )}
              </div>
            </div>
            <div style={{ fontSize: 13, color: 'var(--muted)', marginBottom: 8 }}>{latestDlJob.summary}</div>
            {latestDlJob.error && <div className="err-text" style={{ marginBottom: 8 }}>{latestDlJob.error}</div>}
            <div className="log-box" style={{ maxHeight: 220 }}>{latestDlJob.logs || '等待日志...'}</div>
          </div>
        )}
      </div>
    </div>
  )
}
