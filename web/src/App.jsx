import React, { useEffect, useState, useCallback } from 'react'
import { MODEL_CATEGORIES, api, fmtBytes } from './api'
import ModelsTab from './components/ModelsTab'
import SyncTab from './components/SyncTab'
import StudioTab from './components/StudioTab'
import AccountsTab from './components/AccountsTab'
import GalleryTab from './components/GalleryTab'
import Modals from './components/Modals'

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

  // Model Sync tab state
  const [syncSessionKey, setSyncSessionKey] = useState('')
  const [syncCat, setSyncCat] = useState('all')
  const [syncChecked, setSyncChecked] = useState({}) // { [fileId]: true }
  const [sessionModels, setSessionModels] = useState({})
  const [sessionModelsLoading, setSessionModelsLoading] = useState(false)
  const [sessionModelsErr, setSessionModelsErr] = useState('')
  const [syncTasks, setSyncTasks] = useState([])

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

  const refreshModelsAndQuota = useCallback(async (force = true) => {
    const qs = force ? '?refresh=1' : ''
    const [mRes, qRes] = await Promise.all([
      api(`/api/drive/models${qs}`).catch(() => null),
      api(`/api/drive/quota${qs}`).catch(() => null),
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

  const refreshQuotaOnly = useCallback(async () => {
    setBusyMsg('正在刷新 Drive 配额...')
    try {
      const qRes = await api('/api/drive/quota?refresh=1')
      if (qRes) setQuota(qRes)
    } catch {}
    finally {
      setBusyMsg('')
    }
  }, [])

  const refreshAllAccounts = useCallback(async () => {
    setBusyMsg('正在刷新全部账号状态...')
    try {
      const res = await api('/api/accounts?refresh=1')
      setAccounts(res.accounts || [])
    } catch (err) {
      alert(err.message)
    } finally {
      setBusyMsg('')
    }
  }, [])

  const refreshSingleAccount = useCallback(async (accName) => {
    setBusyMsg(`正在刷新 ${accName} 状态...`)
    try {
      const st = await api(`/api/accounts/${encodeURIComponent(accName)}/refresh`, { method: 'POST' })
      setAccounts((prev) => prev.map((a) => (a.name === accName ? st : a)))
    } catch (err) {
      alert(err.message)
    } finally {
      setBusyMsg('')
    }
  }, [])

  const refreshOutputsOnly = useCallback(async () => {
    setBusyMsg('正在刷新成品图库...')
    try {
      const list = await api('/api/drive/outputs?refresh=1')
      if (Array.isArray(list)) setOutputs(list)
    } catch {}
    finally {
      setBusyMsg('')
    }
  }, [])

  const loadSessionModels = useCallback(async (key) => {
    if (!key) {
      setSessionModels({})
      setSessionModelsErr('')
      return
    }
    const [acc, sid] = key.split('/')
    setSessionModelsLoading(true)
    setSessionModelsErr('')
    try {
      const data = await api(`/api/sync/session/${encodeURIComponent(acc)}/${encodeURIComponent(sid)}/models`)
      setSessionModels(data || {})
    } catch (err) {
      setSessionModels({})
      setSessionModelsErr(err.message)
    } finally {
      setSessionModelsLoading(false)
    }
  }, [])

  const loadSyncTasks = useCallback(async () => {
    try {
      const list = await api('/api/sync/tasks')
      if (Array.isArray(list)) setSyncTasks(list)
    } catch {}
  }, [])

  const loadAll = useCallback(async (forceAcc = false) => {
    try {
      const [accRes, qRes, mRes, oRes, jRes, stRes] = await Promise.all([
        api(`/api/accounts${forceAcc ? '?refresh=1' : ''}`),
        api('/api/drive/quota').catch(() => null),
        api('/api/drive/models').catch(() => ({})),
        api('/api/drive/outputs').catch(() => []),
        api('/api/jobs').catch(() => []),
        api('/api/sync/tasks').catch(() => []),
      ])
      setAccounts(accRes.accounts || [])
      if (accRes.public_url !== undefined) setPublicUrl(accRes.public_url || '')
      if (accRes.active_account) {
        setAuth((a) => ({ ...a, activeAccount: accRes.active_account }))
        setGen((g) => ({ ...g, account: accRes.active_account }))
        setDl((d) => ({ ...d, account: accRes.active_account }))
      }
      if (Array.isArray(stRes)) setSyncTasks(stRes)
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

  // Poll sync queue every 1s while any sync task is pending/running
  useEffect(() => {
    if (!auth.authenticated) return
    const hasActive = syncTasks.some((t) => t.status === 'pending' || t.status === 'running')
    if (!hasActive) return
    const t = setInterval(async () => {
      try {
        const list = await api('/api/sync/tasks')
        if (Array.isArray(list)) {
          setSyncTasks(list)
          const stillActive = list.some((x) => x.status === 'pending' || x.status === 'running')
          if (!stillActive && syncSessionKey) {
            loadSessionModels(syncSessionKey)
          }
        }
      } catch {}
    }, 1000)
    return () => clearInterval(t)
  }, [auth.authenticated, syncTasks, syncSessionKey, loadSessionModels])

  // Refresh account telemetry every 5s when viewing accounts or sync tab
  useEffect(() => {
    if (!auth.authenticated) return
    if (tab !== 'accounts' && tab !== 'sync') return
    const t = setInterval(async () => {
      try {
        const res = await api('/api/accounts')
        setAccounts(res.accounts || [])
      } catch {}
    }, 5000)
    return () => clearInterval(t)
  }, [auth.authenticated, tab])

  // Auto-select first online session in sync tab
  useEffect(() => {
    if (tab !== 'sync') return
    const online = accounts.flatMap((a) =>
      (a.sessions || [])
        .filter((s) => !s.orphan && s.agent_online)
        .map((s) => `${a.name}/${s.name}`)
    )
    if (online.length > 0 && (!syncSessionKey || !online.includes(syncSessionKey))) {
      setSyncSessionKey(online[0])
      loadSessionModels(online[0])
    }
  }, [tab, accounts, syncSessionKey, loadSessionModels])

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

  async function onEnqueueSync(items) {
    if (!syncSessionKey) {
      alert('请先在右侧选择一个 Go Agent 在线的会话')
      return
    }
    if (!items || items.length === 0) {
      alert('请先勾选要同步的模型文件')
      return
    }
    const [acc, sid] = syncSessionKey.split('/')
    try {
      await api('/api/sync/enqueue', {
        method: 'POST',
        body: JSON.stringify({
          account: acc,
          sid,
          items: items.map((m) => ({
            file_id: m.id,
            category: m.category,
            filename: m.name,
            total_bytes: m.size_bytes || 0,
          })),
        }),
      })
      setSyncChecked({})
      await loadSyncTasks()
    } catch (err) {
      alert(err.message)
    }
  }

  async function onPushSessionModels(items) {
    if (!syncSessionKey) {
      alert('请先在右侧选择一个 Go Agent 在线的会话')
      return
    }
    if (!items || items.length === 0) return
    const [acc, sid] = syncSessionKey.split('/')
    try {
      await api('/api/sync/push', {
        method: 'POST',
        body: JSON.stringify({
          account: acc,
          sid,
          items: items.map((m) => ({
            category: m.category,
            filename: m.name,
            total_bytes: m.size_bytes || 0,
          })),
        }),
      })
      await loadSyncTasks()
    } catch (err) {
      alert(err.message)
    }
  }

  async function onCancelSyncTask(taskId) {
    try {
      await api(`/api/sync/tasks/${encodeURIComponent(taskId)}/cancel`, { method: 'POST' })
      await loadSyncTasks()
    } catch (err) {
      alert(err.message)
    }
  }

  async function onClearSyncTasks() {
    try {
      await api('/api/sync/tasks/clear', { method: 'POST' })
      await loadSyncTasks()
    } catch (err) {
      alert(err.message)
    }
  }

  async function onDeleteSessionModel(cat, filename) {
    if (!syncSessionKey) return
    if (!confirm(`确定从会话 ${syncSessionKey} 中删除 models/${cat}/${filename} 吗？（不影响主仓 Google Drive）`)) return
    const [acc, sid] = syncSessionKey.split('/')
    try {
      await api(`/api/sync/session/${encodeURIComponent(acc)}/${encodeURIComponent(sid)}/models`, {
        method: 'DELETE',
        body: JSON.stringify({ category: cat, filename }),
      })
      await loadSessionModels(syncSessionKey)
    } catch (err) {
      alert(err.message)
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

  async function onToggleOutputSync(acc, sid, enabled) {
    try {
      await api(`/api/accounts/${acc}/sessions/${encodeURIComponent(sid)}/output-sync`, {
        method: 'POST',
        body: JSON.stringify({ enabled }),
      })
      await loadAll(false)
    } catch (err) {
      alert(err.message)
    }
  }

  async function onSyncOutputsNow(acc, sid) {
    setBusyMsg(`正在将 ${acc}/${sid} 的 output 归档到主网盘...`)
    try {
      const res = await api(`/api/accounts/${acc}/sessions/${encodeURIComponent(sid)}/output-sync/now`, {
        method: 'POST',
      })
      const count = res?.data?.uploaded ?? 0
      await loadAll(false)
      if (count > 0) {
        alert(`已归档 ${count} 个新成品到主网盘 AI_Studio/output/`)
      } else {
        alert('没有新的成品需要归档')
      }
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
            <span
              className="badge badge-green"
              style={{ cursor: 'pointer' }}
              title="点击单独刷新 Drive 主仓配额"
              onClick={refreshQuotaOnly}
            >
              Drive 主仓: {fmtBytes(quota.used_bytes)} / {fmtBytes(quota.limit_bytes)} ↻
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
        <button className={`tab ${tab === 'sync' ? 'active' : ''}`} onClick={() => { setTab('sync'); loadSyncTasks(); if (syncSessionKey) loadSessionModels(syncSessionKey) }}>
          模型同步{syncTasks.some((t) => t.status === 'running' || t.status === 'pending') ? ` (${syncTasks.filter((t) => t.status === 'running' || t.status === 'pending').length})` : ''}
        </button>
        <button className={`tab ${tab === 'accounts' ? 'active' : ''}`} onClick={() => setTab('accounts')}>账号列表 ({accounts.length})</button>
        <button className={`tab ${tab === 'studio' ? 'active' : ''}`} onClick={() => setTab('studio')}>文生图 / 任务</button>
        <button className={`tab ${tab === 'gallery' ? 'active' : ''}`} onClick={() => setTab('gallery')}>成品图库 ({outputs.length})</button>
      </nav>

      <main className="container">
        {tab === 'models' && (
          <ModelsTab
            models={models}
            allModels={allModels}
            filteredModels={filteredModels}
            totalModelBytes={totalModelBytes}
            modelCatFilter={modelCatFilter}
            setModelCatFilter={setModelCatFilter}
            modelSearch={modelSearch}
            setModelSearch={setModelSearch}
            refreshModelsAndQuota={refreshModelsAndQuota}
            onOpenRename={(m) => { setModelOpErr(''); setRenameTarget(m); setRenameValue(m.name) }}
            onOpenMove={(m) => { setModelOpErr(''); setMoveTarget(m); setMoveCategory(m.category) }}
            onDeleteModel={onDeleteModel}
            accounts={accounts}
            dl={dl}
            setDl={setDl}
            onDownloadModel={onDownloadModel}
            latestDlJob={latestDlJob}
          />
        )}

        {tab === 'sync' && (
          <SyncTab
            accounts={accounts}
            allModels={allModels}
            syncCat={syncCat}
            setSyncCat={setSyncCat}
            syncChecked={syncChecked}
            setSyncChecked={setSyncChecked}
            syncSessionKey={syncSessionKey}
            setSyncSessionKey={setSyncSessionKey}
            sessionModels={sessionModels}
            sessionModelsLoading={sessionModelsLoading}
            sessionModelsErr={sessionModelsErr}
            loadSessionModels={loadSessionModels}
            refreshModelsAndQuota={refreshModelsAndQuota}
            onEnqueueSync={onEnqueueSync}
            onPushSessionModels={onPushSessionModels}
            onDeleteSessionModel={onDeleteSessionModel}
            syncTasks={syncTasks}
            onCancelSyncTask={onCancelSyncTask}
            onClearSyncTasks={onClearSyncTasks}
          />
        )}

        {tab === 'studio' && (
          <StudioTab
            accounts={accounts}
            ckptList={ckptList}
            gen={gen}
            setGen={setGen}
            onGenerate={onGenerate}
            jobs={jobs}
            activeJob={activeJob}
            setSelectedJobId={setSelectedJobId}
          />
        )}

        {tab === 'accounts' && (
          <AccountsTab
            auth={auth}
            accounts={accounts}
            jobs={jobs}
            newSess={newSess}
            setNewSess={setNewSess}
            refreshAllAccounts={refreshAllAccounts}
            refreshSingleAccount={refreshSingleAccount}
            onOpenOAuth={() => { setOauthAcc(`acc${accounts.length + 1}`); setOauthUrl(''); setOauthCode(''); setOauthMsg(''); setOauthModal(true) }}
            onSwitchAccount={onSwitchAccount}
            onStopAll={onStopAll}
            onCreateSession={onCreateSession}
            onStartComfyUI={onStartComfyUI}
            onStopComfyUI={onStopComfyUI}
            onStartSessionTunnel={onStartSessionTunnel}
            onStopSessionTunnel={onStopSessionTunnel}
            onToggleOutputSync={onToggleOutputSync}
            onSyncOutputsNow={onSyncOutputsNow}
            onDeleteSession={onDeleteSession}
          />
        )}

        {tab === 'gallery' && (
          <GalleryTab
            outputs={outputs}
            refreshOutputsOnly={refreshOutputsOnly}
            onSelectLightbox={setLightbox}
          />
        )}
      </main>

      <Modals
        renameTarget={renameTarget}
        setRenameTarget={setRenameTarget}
        renameValue={renameValue}
        setRenameValue={setRenameValue}
        onConfirmRename={onConfirmRename}
        moveTarget={moveTarget}
        setMoveTarget={setMoveTarget}
        moveCategory={moveCategory}
        setMoveCategory={setMoveCategory}
        onConfirmMove={onConfirmMove}
        modelOpErr={modelOpErr}
        cfgModal={cfgModal}
        setCfgModal={setCfgModal}
        cfgPublicUrl={cfgPublicUrl}
        setCfgPublicUrl={setCfgPublicUrl}
        cfgMsg={cfgMsg}
        onSaveConfig={onSaveConfig}
        pwModal={pwModal}
        setPwModal={setPwModal}
        pwForm={pwForm}
        setPwForm={setPwForm}
        pwMsg={pwMsg}
        onChangePassword={onChangePassword}
        oauthModal={oauthModal}
        setOauthModal={setOauthModal}
        oauthAcc={oauthAcc}
        setOauthAcc={setOauthAcc}
        oauthUrl={oauthUrl}
        oauthCode={oauthCode}
        setOauthCode={setOauthCode}
        oauthMsg={oauthMsg}
        onStartOAuth={onStartOAuth}
        onCompleteOAuth={onCompleteOAuth}
        lightbox={lightbox}
        setLightbox={setLightbox}
      />
    </div>
  )
}

