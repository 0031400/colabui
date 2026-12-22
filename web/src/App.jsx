import React, { useEffect, useState, useCallback } from 'react'

const MODEL_CATEGORIES = [
  'checkpoints',
  'diffusion_models',
  'text_encoders',
  'clip_vision',
  'vae',
  'loras',
  'controlnet',
  'upscale_models',
  'embeddings',
]

async function api(path, opts = {}) {
  const res = await fetch(path, {
    credentials: 'include',
    headers: { 'Content-Type': 'application/json', ...(opts.headers || {}) },
    ...opts,
  })
  const data = await res.json().catch(() => ({}))
  if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
  return data
}

function fmtBytes(b) {
  if (!b) return '0 B'
  const u = ['B', 'KB', 'MB', 'GB', 'TB']
  let i = 0
  let v = b
  while (v >= 1024 && i < u.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(i >= 2 ? 2 : 0)} ${u[i]}`
}

function fmtTime(iso) {
  if (!iso) return ''
  try {
    return new Date(iso).toLocaleString('zh-CN', { hour12: false })
  } catch {
    return iso
  }
}

function inferFilenameFromUrl(raw) {
  try {
    const u = new URL(raw.trim())
    const seg = decodeURIComponent(u.pathname.split('/').filter(Boolean).pop() || '')
    if (seg && seg.includes('.')) return seg
  } catch {}
  return ''
}

export default function App() {
  const [auth, setAuth] = useState({ loading: true, authenticated: false, username: '', activeAccount: 'acc1' })
  const [loginForm, setLoginForm] = useState({ username: 'admin', password: '' })
  const [loginErr, setLoginErr] = useState('')

  const [tab, setTab] = useState('models')
  const [accounts, setAccounts] = useState([])
  const [quota, setQuota] = useState(null)
  const [models, setModels] = useState({})
  const [outputs, setOutputs] = useState([])
  const [jobs, setJobs] = useState([])
  const [publicUrl, setPublicUrl] = useState('')
  const [selectedJobId, setSelectedJobId] = useState('')
  const [busyMsg, setBusyMsg] = useState('')

  // Per-account "add session" form state: { [accName]: { sid: '', gpu: 'T4' } }
  const [newSess, setNewSess] = useState({})

  // Config modal
  const [cfgModal, setCfgModal] = useState(false)
  const [cfgPublicUrl, setCfgPublicUrl] = useState('')
  const [cfgMsg, setCfgMsg] = useState('')

  // Model manager state
  const [modelCatFilter, setModelCatFilter] = useState('all')
  const [modelSearch, setModelSearch] = useState('')
  const [renameTarget, setRenameTarget] = useState(null) // { id, name, category }
  const [renameValue, setRenameValue] = useState('')
  const [moveTarget, setMoveTarget] = useState(null) // { id, name, category }
  const [moveCategory, setMoveCategory] = useState('checkpoints')
  const [modelOpErr, setModelOpErr] = useState('')

  // Studio form
  const [gen, setGen] = useState({
    account: 'acc1',
    hardware: 'T4',
    checkpoint: 'v1-5-pruned-emaonly-fp16.safetensors',
    prompt: 'a cozy cyberpunk ramen shop in Tokyo at night, neon reflections, masterpiece, detailed',
    neg_prompt: 'blurry, low quality, watermark, deformed',
    width: 512,
    height: 512,
    steps: 20,
    cfg: 7.0,
    seed: -1,
    auto_stop: false,
  })

  // Offline download form
  const [dl, setDl] = useState({
    account: 'acc1',
    category: 'checkpoints',
    filename: '',
    url: '',
    token: '',
  })

  // Modals
  const [pwModal, setPwModal] = useState(false)
  const [pwForm, setPwForm] = useState({ old_password: '', new_password: '' })
  const [pwMsg, setPwMsg] = useState('')

  const [oauthModal, setOauthModal] = useState(false)
  const [oauthAcc, setOauthAcc] = useState('')
  const [oauthUrl, setOauthUrl] = useState('')
  const [oauthCode, setOauthCode] = useState('')
  const [oauthMsg, setOauthMsg] = useState('')

  const [lightbox, setLightbox] = useState(null)

  const refreshModelsAndQuota = useCallback(async () => {
    const [mRes, qRes] = await Promise.all([
      api('/api/drive/models').catch(() => null),
      api('/api/drive/quota').catch(() => null),
    ])
    if (mRes) {
      setModels(mRes)
      const ckpts = mRes.checkpoints || []
      if (ckpts.length > 0) {
        setGen((g) => (ckpts.some((c) => c.name === g.checkpoint) ? g : { ...g, checkpoint: ckpts[0].name }))
      }
    }
    if (qRes) setQuota(qRes)
  }, [])

  const loadAll = useCallback(async (forceAcc = false) => {
    try {
      const [accRes, qRes, mRes, oRes, jRes] = await Promise.all([
        api(`/api/accounts${forceAcc ? '?refresh=1' : ''}`),
        api('/api/drive/quota').catch(() => null),
        api('/api/drive/models').catch(() => ({})),
        api('/api/drive/outputs').catch(() => []),
        api('/api/jobs').catch(() => []),
      ])
      setAccounts(accRes.accounts || [])
      if (accRes.public_url !== undefined) setPublicUrl(accRes.public_url || '')
      if (accRes.active_account) {
        setAuth((a) => ({ ...a, activeAccount: accRes.active_account }))
        setGen((g) => ({ ...g, account: accRes.active_account }))
        setDl((d) => ({ ...d, account: accRes.active_account }))
      }
      if (qRes) setQuota(qRes)
      if (mRes) {
        setModels(mRes)
        const ckpts = mRes.checkpoints || []
        if (ckpts.length > 0) {
          setGen((g) => (ckpts.some((c) => c.name === g.checkpoint) ? g : { ...g, checkpoint: ckpts[0].name }))
        }
      }
      if (Array.isArray(oRes)) setOutputs(oRes)
      if (Array.isArray(jRes)) {
        setJobs(jRes)
        if (!selectedJobId && jRes.length > 0) setSelectedJobId(jRes[0].id)
      }
    } catch (e) {
      console.error(e)
    }
  }, [selectedJobId])

  useEffect(() => {
    api('/api/auth/me')
      .then((res) => {
        setAuth({
          loading: false,
          authenticated: !!res.authenticated,
          username: res.username || '',
          activeAccount: res.active_account || 'acc1',
        })
      })
      .catch(() => setAuth({ loading: false, authenticated: false, username: '', activeAccount: 'acc1' }))
  }, [])

  useEffect(() => {
    if (auth.authenticated) loadAll(false)
  }, [auth.authenticated])

  // Poll jobs every 2.5s when any job is running
  useEffect(() => {
    if (!auth.authenticated) return
    const hasRunning = jobs.some((j) => j.status === 'running')
    if (!hasRunning) return
    const t = setInterval(async () => {
      try {
        const list = await api('/api/jobs')
        setJobs(list)
        if (!list.some((j) => j.status === 'running')) {
          api('/api/drive/outputs').then(setOutputs).catch(() => {})
          refreshModelsAndQuota()
          api('/api/accounts?refresh=1').then((r) => setAccounts(r.accounts || [])).catch(() => {})
        }
      } catch {}
    }, 2500)
    return () => clearInterval(t)
  }, [auth.authenticated, jobs, refreshModelsAndQuota])

  async function onLogin(e) {
    e.preventDefault()
    setLoginErr('')
    try {
      const res = await api('/api/auth/login', { method: 'POST', body: JSON.stringify(loginForm) })
      setAuth({ loading: false, authenticated: true, username: res.username, activeAccount: res.active_account || 'acc1' })
      setLoginForm((f) => ({ ...f, password: '' }))
    } catch (err) {
      setLoginErr(err.message)
    }
  }

  async function onLogout() {
    await api('/api/auth/logout', { method: 'POST' })
    setAuth({ loading: false, authenticated: false, username: '', activeAccount: 'acc1' })
  }

  async function onSwitchAccount(acc) {
    try {
      await api('/api/accounts/switch', { method: 'POST', body: JSON.stringify({ account: acc }) })
      setAuth((a) => ({ ...a, activeAccount: acc }))
      setGen((g) => ({ ...g, account: acc }))
      setDl((d) => ({ ...d, account: acc }))
    } catch (err) {
      alert(err.message)
    }
  }

  async function onStartRuntime(acc, gpu) {
    setBusyMsg(`正在为 ${acc} 启动 ${gpu} 运行时...`)
    try {
      await api(`/api/accounts/${acc}/start`, { method: 'POST', body: JSON.stringify({ session: 'studio', gpu }) })
      await loadAll(true)
    } catch (err) {
      alert(err.message)
    } finally {
      setBusyMsg('')
    }
  }

  async function onStopAll(acc) {
    setBusyMsg(`正在释放 ${acc} 所有会话...`)
    try {
      await api(`/api/accounts/${acc}/stop`, { method: 'POST' })
      await loadAll(true)
    } catch (err) {
      alert(err.message)
    } finally {
      setBusyMsg('')
    }
  }

  async function onGenerate(e) {
    e.preventDefault()
    try {
      const j = await api('/api/jobs/generate', {
        method: 'POST',
        body: JSON.stringify({
          ...gen,
          width: Number(gen.width),
          height: Number(gen.height),
          steps: Number(gen.steps),
          cfg: Number(gen.cfg),
          seed: Number(gen.seed),
        }),
      })
      setJobs((prev) => [j, ...prev])
      setSelectedJobId(j.id)
    } catch (err) {
      alert(err.message)
    }
  }

  async function onDownloadModel(e) {
    e.preventDefault()
    try {
      const j = await api('/api/drive/download', { method: 'POST', body: JSON.stringify(dl) })
      setJobs((prev) => [j, ...prev])
      setSelectedJobId(j.id)
      setDl((d) => ({ ...d, url: '', filename: '' }))
    } catch (err) {
      alert(err.message)
    }
  }

  async function onConfirmRename(e) {
    e.preventDefault()
    if (!renameTarget) return
    setModelOpErr('')
    setBusyMsg(`正在重命名 ${renameTarget.name}...`)
    try {
      await api(`/api/drive/models/${renameTarget.id}/rename`, {
        method: 'POST',
        body: JSON.stringify({ name: renameValue.trim() }),
      })
      setRenameTarget(null)
      await refreshModelsAndQuota()
    } catch (err) {
      setModelOpErr(err.message)
    } finally {
      setBusyMsg('')
    }
  }

  async function onConfirmMove(e) {
    e.preventDefault()
    if (!moveTarget) return
    setModelOpErr('')
    setBusyMsg(`正在移动 ${moveTarget.name} 到 models/${moveCategory}...`)
    try {
      await api(`/api/drive/models/${moveTarget.id}/move`, {
        method: 'POST',
        body: JSON.stringify({ category: moveCategory }),
      })
      setMoveTarget(null)
      await refreshModelsAndQuota()
    } catch (err) {
      setModelOpErr(err.message)
    } finally {
      setBusyMsg('')
    }
  }

  async function onDeleteModel(m) {
    if (!confirm(`确定永久删除 Google Drive 中的模型文件？\n\nmodels/${m.category}/${m.name} (${fmtBytes(m.size_bytes)})\n\n删除后将立即释放 Drive 空间且无法恢复。`)) {
      return
    }
    setBusyMsg(`正在删除 ${m.name}...`)
    try {
      await api(`/api/drive/models/${m.id}`, { method: 'DELETE' })
      await refreshModelsAndQuota()
    } catch (err) {
      alert(err.message)
    } finally {
      setBusyMsg('')
    }
  }

  async function onStartOAuth() {
    setOauthMsg('正在请求 Google 授权链接...')
    setOauthUrl('')
    try {
      const res = await api('/api/accounts/oauth/start', { method: 'POST', body: JSON.stringify({ account: oauthAcc }) })
      setOauthUrl(res.url)
      setOauthMsg('请打开链接登录对应 Google 账号，并将授权码尽快粘贴到下方')
    } catch (err) {
      setOauthMsg(err.message)
    }
  }

  async function onCompleteOAuth() {
    setOauthMsg('正在校验授权码...')
    try {
      await api('/api/accounts/oauth/complete', {
        method: 'POST',
        body: JSON.stringify({ account: oauthAcc, code: oauthCode }),
      })
      setOauthMsg('登录成功！')
      setOauthUrl('')
      setOauthCode('')
      await loadAll(true)
      setTimeout(() => setOauthModal(false), 800)
    } catch (err) {
      setOauthMsg(err.message)
    }
  }

  async function onChangePassword(e) {
    e.preventDefault()
    setPwMsg('')
    try {
      await api('/api/auth/password', { method: 'POST', body: JSON.stringify(pwForm) })
      setPwMsg('密码修改成功')
      setPwForm({ old_password: '', new_password: '' })
      setTimeout(() => setPwModal(false), 800)
    } catch (err) {
      setPwMsg(err.message)
    }
  }

  async function onSaveConfig(e) {
    e.preventDefault()
    setCfgMsg('')
    try {
      const res = await api('/api/config', {
        method: 'POST',
        body: JSON.stringify({ public_url: cfgPublicUrl.trim() }),
      })
      setPublicUrl(res.public_url || '')
      setCfgMsg('保存成功')
      setTimeout(() => setCfgModal(false), 600)
    } catch (err) {
      setCfgMsg(err.message)
    }
  }

  async function onCreateSession(acc) {
    const spec = newSess[acc] || { sid: '', gpu: 'T4' }
    setBusyMsg(`正在为 ${acc} 新增 ${spec.gpu} 会话...`)
    try {
      await api(`/api/accounts/${acc}/sessions`, {
        method: 'POST',
        body: JSON.stringify({ sid: (spec.sid || '').trim(), gpu: spec.gpu || 'T4' }),
      })
      setNewSess((prev) => ({ ...prev, [acc]: { sid: '', gpu: spec.gpu || 'T4' } }))
      await loadAll(true)
    } catch (err) {
      alert(err.message)
    } finally {
      setBusyMsg('')
    }
  }

  async function onDeleteSession(acc, s) {
    const label = s.orphan ? s.endpoint : s.name
    if (!confirm(`确定删除 ${acc} 的会话 [${label}] (${s.hardware}) 吗？`)) return
    setBusyMsg(`正在删除 ${acc} 会话 [${label}]...`)
    try {
      const sidParam = encodeURIComponent(s.orphan ? 'orphan' : s.name)
      const qs = s.orphan ? `?endpoint=${encodeURIComponent(s.endpoint)}` : ''
      await api(`/api/accounts/${acc}/sessions/${sidParam}${qs}`, { method: 'DELETE' })
      await loadAll(true)
    } catch (err) {
      alert(err.message)
    } finally {
      setBusyMsg('')
    }
  }

  async function onStartComfyUI(acc, sid) {
    setBusyMsg(`正在会话 ${acc}/${sid} 开启 ComfyUI...`)
    try {
      const res = await api(`/api/accounts/${acc}/sessions/${encodeURIComponent(sid)}/comfyui/start`, {
        method: 'POST',
        body: JSON.stringify({}),
      })
      if (res.job) {
        setJobs((prev) => [res.job, ...prev])
        setSelectedJobId(res.job.id)
      }
    } catch (err) {
      alert(err.message)
    } finally {
      setBusyMsg('')
    }
  }

  async function onStopComfyUI(acc, sid) {
    setBusyMsg(`正在关闭会话 ${acc}/${sid} 的 ComfyUI...`)
    try {
      await api(`/api/accounts/${acc}/sessions/${encodeURIComponent(sid)}/comfyui/stop`, { method: 'POST' })
      await loadAll(false)
    } catch (err) {
      alert(err.message)
    } finally {
      setBusyMsg('')
    }
  }

  async function onStartSessionTunnel(acc, sid) {
    setBusyMsg(`正在开启会话 ${acc}/${sid} 转发...`)
    try {
      await api(`/api/accounts/${acc}/sessions/${encodeURIComponent(sid)}/tunnel/start`, { method: 'POST' })
      await loadAll(false)
    } catch (err) {
      alert(err.message)
    } finally {
      setBusyMsg('')
    }
  }

  async function onStopSessionTunnel(acc, sid) {
    setBusyMsg(`正在关闭会话 ${acc}/${sid} 转发...`)
    try {
      await api(`/api/accounts/${acc}/sessions/${encodeURIComponent(sid)}/tunnel/stop`, { method: 'POST' })
      await loadAll(false)
    } catch (err) {
      alert(err.message)
    } finally {
      setBusyMsg('')
    }
  }

  if (auth.loading) return <div className="login-wrap">加载中...</div>

  if (!auth.authenticated) {
    return (
      <div className="login-wrap">
        <form className="login-card" onSubmit={onLogin}>
          <h1>ColabUI Studio</h1>
          <p>多账号云端 ComfyUI 控制台 · 请登录后访问</p>
          <div className="field">
            <label>用户名</label>
            <input
              value={loginForm.username}
              onChange={(e) => setLoginForm({ ...loginForm, username: e.target.value })}
              autoComplete="username"
              required
            />
          </div>
          <div className="field">
            <label>密码</label>
            <input
              type="password"
              value={loginForm.password}
              onChange={(e) => setLoginForm({ ...loginForm, password: e.target.value })}
              autoComplete="current-password"
              required
            />
          </div>
          {loginErr && <div className="err-text">{loginErr}</div>}
          <button className="btn btn-primary" style={{ width: '100%', marginTop: 14 }} type="submit">
            登录控制台
          </button>
        </form>
      </div>
    )
  }

  const activeJob = jobs.find((j) => j.id === selectedJobId) || jobs[0]
  const latestDlJob = jobs.find((j) => j.type === 'download')
  const ckptList = models.checkpoints || []

  // Flatten & filter models
  const allModels = MODEL_CATEGORIES.flatMap((cat) => (models[cat] || []).map((m) => ({ ...m, category: cat })))
  const filteredModels = allModels.filter((m) => {
    if (modelCatFilter !== 'all' && m.category !== modelCatFilter) return false
    if (modelSearch.trim() && !m.name.toLowerCase().includes(modelSearch.trim().toLowerCase())) return false
    return true
  })
  const totalModelBytes = allModels.reduce((s, m) => s + (m.size_bytes || 0), 0)

  return (
    <div>
      <header className="topbar">
        <div className="brand">
          <span>ColabUI Studio</span>
          {quota && (
            <span className="badge badge-green">
              Drive 主仓: {fmtBytes(quota.used_bytes)} / {fmtBytes(quota.limit_bytes)}
            </span>
          )}
          {busyMsg && <span className="badge badge-amber">{busyMsg}</span>}
        </div>
        <div className="row" style={{ flex: '0 0 auto', gap: 8 }}>
          <select
            style={{ width: 130, padding: '6px 10px' }}
            value={auth.activeAccount}
            onChange={(e) => onSwitchAccount(e.target.value)}
            title="当前算力账号"
          >
            {accounts.map((a) => (
              <option key={a.name} value={a.name}>
                {a.name} ({a.sessions?.length || 0} 活跃)
              </option>
            ))}
          </select>
          <button className="btn btn-sm" onClick={() => loadAll(true)}>刷新状态</button>
          <button
            className="btn btn-sm"
            onClick={() => {
              setCfgPublicUrl(publicUrl || window.location.origin)
              setCfgMsg('')
              setCfgModal(true)
            }}
          >
            转发设置
          </button>
          <button className="btn btn-sm" onClick={() => { setPwMsg(''); setPwModal(true) }}>改密码</button>
          <button className="btn btn-sm btn-danger" onClick={onLogout}>退出</button>
        </div>
      </header>

      <nav className="tabs">
        <button className={`tab ${tab === 'models' ? 'active' : ''}`} onClick={() => setTab('models')}>Drive 模型仓 ({allModels.length})</button>
        <button className={`tab ${tab === 'studio' ? 'active' : ''}`} onClick={() => setTab('studio')}>文生图 / 任务</button>
        <button className={`tab ${tab === 'accounts' ? 'active' : ''}`} onClick={() => setTab('accounts')}>账号列表 ({accounts.length})</button>
        <button className={`tab ${tab === 'gallery' ? 'active' : ''}`} onClick={() => setTab('gallery')}>成品图库 ({outputs.length})</button>
      </nav>

      <main className="container">
        {tab === 'models' && (
          <div className="grid-2">
            <div className="card">
              <div className="row" style={{ justifyContent: 'space-between', marginBottom: 12 }}>
                <h2 style={{ margin: 0 }}>模型文件管理（共 {allModels.length} 个 · {fmtBytes(totalModelBytes)}）</h2>
                <button className="btn btn-sm" style={{ flex: '0 0 auto' }} onClick={refreshModelsAndQuota}>刷新列表</button>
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
                  当前分类下暂无模型文件，可在右侧粘贴直链离线拉取。
                </div>
              ) : (
                filteredModels.map((m) => (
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
                      <button
                        className="btn btn-sm"
                        onClick={() => { setModelOpErr(''); setRenameTarget(m); setRenameValue(m.name) }}
                      >
                        重命名
                      </button>
                      <button
                        className="btn btn-sm"
                        onClick={() => { setModelOpErr(''); setMoveTarget(m); setMoveCategory(m.category) }}
                      >
                        移动
                      </button>
                      <button className="btn btn-sm btn-danger" onClick={() => onDeleteModel(m)}>
                        删除
                      </button>
                    </div>
                  </div>
                ))
              )}
            </div>

            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              <form className="card" onSubmit={onDownloadModel}>
                <h2>远程直链离线下载（Colab CPU 直传主仓）</h2>
                <div className="row field">
                  <div>
                    <label>执行下载账号（免费 CPU）</label>
                    <select value={dl.account} onChange={(e) => setDl({ ...dl, account: e.target.value })}>
                      {accounts.map((a) => <option key={a.name} value={a.name}>{a.name}</option>)}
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
                      setDl((prev) => ({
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
                <button className="btn btn-primary" style={{ width: '100%' }} type="submit">
                  开始云端离线拉取（不走本机流量）
                </button>
              </form>

              {latestDlJob && (
                <div className="card">
                  <div className="row" style={{ justifyContent: 'space-between', marginBottom: 10 }}>
                    <h3 style={{ margin: 0 }}>最近下载任务</h3>
                    <span className={`badge ${latestDlJob.status === 'succeeded' ? 'badge-green' : latestDlJob.status === 'failed' ? 'badge-red' : 'badge-amber'}`}>
                      {latestDlJob.status}
                    </span>
                  </div>
                  <div style={{ fontSize: 13, color: 'var(--muted)', marginBottom: 8 }}>{latestDlJob.summary}</div>
                  {latestDlJob.error && <div className="err-text" style={{ marginBottom: 8 }}>{latestDlJob.error}</div>}
                  <div className="log-box" style={{ maxHeight: 220 }}>{latestDlJob.logs || '等待日志...'}</div>
                </div>
              )}
            </div>
          </div>
        )}

        {tab === 'studio' && (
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

              <button className="btn btn-primary" style={{ width: '100%' }} type="submit">
                开始生成（走 {gen.account} · {gen.hardware}）
              </button>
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
                  <div className="row" style={{ marginBottom: 10, flexWrap: 'wrap', gap: 8 }}>
                    <span className={`badge ${activeJob.status === 'succeeded' ? 'badge-green' : activeJob.status === 'failed' ? 'badge-red' : 'badge-amber'}`}>
                      {activeJob.status}
                    </span>
                    <span className="badge">{activeJob.account} / {activeJob.hardware}</span>
                    {activeJob.output_path && <span className="badge badge-green">{activeJob.output_path}</span>}
                  </div>
                  {activeJob.error && <div className="err-text" style={{ marginBottom: 8 }}>{activeJob.error}</div>}
                  <div className="log-box">{activeJob.logs || '等待日志输出...'}</div>
                </>
              ) : (
                <div style={{ color: 'var(--muted)', fontSize: 14 }}>提交生图或离线下载任务后，这里会实时显示执行日志。</div>
              )}
            </div>
          </div>
        )}

        {tab === 'accounts' && (
          <div>
            <div className="row" style={{ justifyContent: 'space-between', marginBottom: 16 }}>
              <h2 style={{ margin: 0 }}>账号列表</h2>
              <button
                className="btn btn-primary"
                style={{ flex: '0 0 auto' }}
                onClick={() => { setOauthAcc(`acc${accounts.length + 1}`); setOauthUrl(''); setOauthCode(''); setOauthMsg(''); setOauthModal(true) }}
              >
                + 添加 / 重登 Google 账号
              </button>
            </div>

            {jobs.some((j) => j.type === 'comfy_start' && j.status === 'running') && (() => {
              const cj = jobs.find((j) => j.type === 'comfy_start' && j.status === 'running')
              return (
                <div className="card" style={{ marginBottom: 16 }}>
                  <div className="row" style={{ justifyContent: 'space-between', marginBottom: 8 }}>
                    <strong>{cj.summary}</strong>
                    <span className="badge badge-amber">启动中</span>
                  </div>
                  <div className="log-box" style={{ maxHeight: 160 }}>{cj.logs || '正在准备 ComfyUI 环境...'}</div>
                </div>
              )
            })()}

            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              {accounts.map((a) => {
                const spec = newSess[a.name] || { sid: '', gpu: 'T4' }
                return (
                  <div className="card" key={a.name} style={{ borderColor: a.name === auth.activeAccount ? 'var(--accent)' : undefined }}>
                    <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', marginBottom: 10, flexWrap: 'wrap', gap: 8 }}>
                      <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
                        <strong style={{ fontSize: 17 }}>{a.name}</strong>
                        {a.email && <span className="badge">{a.email}</span>}
                        {a.name === auth.activeAccount && <span className="badge badge-green">当前主力</span>}
                      </div>
                      <div style={{ display: 'flex', gap: 8, flex: '0 0 auto' }}>
                        {a.name !== auth.activeAccount && (
                          <button className="btn btn-sm" onClick={() => onSwitchAccount(a.name)}>切换为此号</button>
                        )}
                        <button className="btn btn-sm btn-danger" onClick={() => onStopAll(a.name)}>全部停机</button>
                      </div>
                    </div>

                    <div style={{ fontSize: 13, color: 'var(--muted)', marginBottom: 12 }}>
                      余额：{a.balance || '未知'} · 消耗：{a.usage_rate || '-'} · 活跃会话：{a.sessions?.length || 0} 个
                    </div>
                    {a.error && <div className="err-text" style={{ marginBottom: 10 }}>{a.error}</div>}

                    <div
                      className="row"
                      style={{
                        gap: 8,
                        alignItems: 'center',
                        flexWrap: 'wrap',
                        padding: '10px 12px',
                        background: 'rgba(255,255,255,0.03)',
                        borderRadius: 8,
                        marginBottom: 12,
                      }}
                    >
                      <span style={{ fontSize: 13, color: 'var(--muted)', flex: '0 0 auto' }}>新增会话：</span>
                      <select
                        style={{ width: 130, flex: '0 0 auto', padding: '5px 8px' }}
                        value={spec.gpu}
                        onChange={(e) => setNewSess((p) => ({ ...p, [a.name]: { ...spec, gpu: e.target.value } }))}
                      >
                        <option value="T4">T4 GPU</option>
                        <option value="L4">L4 GPU</option>
                        <option value="A100">A100 GPU</option>
                        <option value="CPU">CPU</option>
                      </select>
                      <input
                        style={{ width: 130, flex: '0 0 auto', padding: '5px 8px' }}
                        placeholder="会话ID (默认 0,1...)"
                        value={spec.sid}
                        onChange={(e) => setNewSess((p) => ({ ...p, [a.name]: { ...spec, sid: e.target.value } }))}
                      />
                      <button
                        className="btn btn-sm btn-primary"
                        style={{ flex: '0 0 auto' }}
                        onClick={() => onCreateSession(a.name)}
                      >
                        + 新增会话
                      </button>
                    </div>

                    <div style={{ fontSize: 13, fontWeight: 600, marginBottom: 8 }}>会话列表</div>
                    {(!a.sessions || a.sessions.length === 0) ? (
                      <div style={{ fontSize: 13, color: 'var(--muted)', padding: '8px 0' }}>
                        暂无活跃会话
                      </div>
                    ) : (
                      <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                        {a.sessions.map((s) => (
                          <div className="file-row" key={s.endpoint || s.name}>
                            <div className="file-info">
                              <div className="file-name" style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                                <span>会话 <code>{s.name}</code></span>
                                <span className="badge">{s.hardware}</span>
                                {!s.orphan && (
                                  <span className={`badge ${s.comfy_running ? 'badge-green' : ''}`}>
                                    {s.comfy_running ? 'ComfyUI 运行中' : 'ComfyUI 未启动'}
                                  </span>
                                )}
                                {!s.orphan && (
                                  <span className={`badge ${s.tunnel_connected ? 'badge-green' : s.tunnel_enabled ? 'badge-amber' : ''}`}>
                                    {s.tunnel_connected ? '转发已连接' : s.tunnel_enabled ? '转发等待回连' : '转发未开启'}
                                  </span>
                                )}
                              </div>
                              <div className="file-sub">
                                <span>Endpoint: {s.endpoint}</span>
                                {!s.orphan && s.proxy_path && <span>路径: <code>{s.proxy_path}</code></span>}
                              </div>
                            </div>
                            <div className="file-actions" style={{ flexWrap: 'wrap' }}>
                              {!s.orphan && (
                                s.comfy_running ? (
                                  <button className="btn btn-sm" onClick={() => onStopComfyUI(a.name, s.name)}>关闭 ComfyUI</button>
                                ) : (
                                  <button className="btn btn-sm btn-primary" onClick={() => onStartComfyUI(a.name, s.name)}>开启 ComfyUI</button>
                                )
                              )}
                              {!s.orphan && (
                                s.tunnel_enabled ? (
                                  <button className="btn btn-sm" onClick={() => onStopSessionTunnel(a.name, s.name)}>关闭转发</button>
                                ) : (
                                  <button className="btn btn-sm" onClick={() => onStartSessionTunnel(a.name, s.name)}>开启转发</button>
                                )
                              )}
                              {!s.orphan && s.tunnel_connected && s.proxy_path && (
                                <a
                                  className="btn btn-sm btn-primary"
                                  href={s.proxy_path}
                                  target="_blank"
                                  rel="noopener noreferrer"
                                  style={{ textDecoration: 'none' }}
                                >
                                  打开 ComfyUI
                                </a>
                              )}
                              <button className="btn btn-sm btn-danger" onClick={() => onDeleteSession(a.name, s)}>
                                删除会话
                              </button>
                            </div>
                          </div>
                        ))}
                      </div>
                    )}
                  </div>
                )
              })}
            </div>
          </div>
        )}

        {tab === 'gallery' && (
          <div>
            <div className="row" style={{ justifyContent: 'space-between', marginBottom: 16 }}>
              <h2 style={{ margin: 0 }}>AI_Studio 成品图库（统一归档在 acc1 主仓）</h2>
              <button className="btn btn-sm" style={{ flex: '0 0 auto' }} onClick={() => api('/api/drive/outputs').then(setOutputs)}>刷新图库</button>
            </div>
            <div className="gallery">
              {outputs.map((o) => (
                <div className="img-card" key={o.id} onClick={() => setLightbox(o)}>
                  <img src={`/api/drive/file/${o.id}`} alt={o.name} loading="lazy" />
                  <div className="img-meta">
                    <div style={{ color: 'var(--text)' }}>{o.name}</div>
                    <div>{o.day} · {fmtBytes(o.size_bytes)}</div>
                  </div>
                </div>
              ))}
            </div>
          </div>
        )}
      </main>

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
              <button type="button" className="btn" onClick={() => setRenameTarget(null)}>取消</button>
              <button type="submit" className="btn btn-primary">确认重命名</button>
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
              <button type="button" className="btn" onClick={() => setMoveTarget(null)}>取消</button>
              <button type="submit" className="btn btn-primary">确认移动</button>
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
              <button type="button" className="btn" onClick={() => setCfgModal(false)}>取消</button>
              <button type="submit" className="btn btn-primary">保存配置</button>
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
              <button type="button" className="btn" onClick={() => setPwModal(false)}>取消</button>
              <button type="submit" className="btn btn-primary">保存新密码</button>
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
            <button className="btn btn-primary" style={{ width: '100%', marginBottom: 12 }} onClick={onStartOAuth}>
              1. 获取 Google OAuth 授权链接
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
              <button className="btn" onClick={() => setOauthModal(false)}>关闭</button>
              <button className="btn btn-primary" onClick={onCompleteOAuth} disabled={!oauthCode}>完成登录</button>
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
    </div>
  )
}
