import React, { useEffect, useState, useCallback, useRef } from 'react'
import { MODEL_CATEGORIES, api, fmtBytes } from './api'
import ModelsTab from './components/ModelsTab'
import SyncTab from './components/SyncTab'
import StudioTab from './components/StudioTab'
import AccountsTab from './components/AccountsTab'
import GalleryTab from './components/GalleryTab'
import WhisperTab from './components/WhisperTab'
import SettingsTab from './components/SettingsTab'
import AdminPanel from './components/AdminPanel'
import Modals from './components/Modals'

const TAB_TO_PATH: Record<string, string> = {
  settings: '/console/settings',
  accounts: '/console/accounts',
  models: '/console/models',
  sync: '/console/sync',
  studio: '/console/studio',
  gallery: '/console/gallery',
  'whisper-create': '/console/whisper/create',
  'whisper-tasks': '/console/whisper/tasks',
  'whisper-models': '/console/whisper/models',
}

const PATH_TO_TAB: Record<string, string> = Object.fromEntries(
  Object.entries(TAB_TO_PATH).map(([k, v]) => [v, k]),
)

function getTabFromLocation(): string {
  const path = window.location.pathname.replace(/\/+$/, '') || '/console'
  if (PATH_TO_TAB[path]) return PATH_TO_TAB[path]
  const q = new URLSearchParams(window.location.search).get('tab')
  if (q && TAB_TO_PATH[q]) return q
  return 'models'
}

export default function App() {
  const [auth, setAuth] = useState<any>({
    loading: true,
    authenticated: false,
    googleOAuthEnabled: false,
    authProvider: '',
    username: '',
    email: '',
    name: '',
    avatarUrl: '',
    role: '',
    activeAccount: 'acc1',
  })
  const [loginForm, setLoginForm] = useState({ username: 'admin', password: '' })
  const [loginErr, setLoginErr] = useState('')

  const [tab, setTab] = useState(() => getTabFromLocation())

  useEffect(() => {
    const onPopState = () => {
      if (!window.location.pathname.startsWith('/admin')) {
        setTab(getTabFromLocation())
      }
    }
    window.addEventListener('popstate', onPopState)
    return () => window.removeEventListener('popstate', onPopState)
  }, [])
  const [theme, setTheme] = useState(() => localStorage.getItem('colabui_theme') || 'light')
  const [sidebarOpen, setSidebarOpen] = useState(false)

  useEffect(() => {
    document.documentElement.dataset.theme = theme
    localStorage.setItem('colabui_theme', theme)
  }, [theme])
  const [accounts, setAccounts] = useState<any[]>([])
  const [quota, setQuota] = useState<any>(null)
  const [models, setModels] = useState<Record<string, any[]>>({})
  const [userModels, setUserModels] = useState<Record<string, any[]>>({})
  const [outputs, setOutputs] = useState<any[]>([])
  const [jobs, setJobs] = useState<any[]>([])
  const [publicUrl, setPublicUrl] = useState('')
  const [selectedJobId, setSelectedJobId] = useState('')
  const [busyMsg, setBusyMsg] = useState('')
  const [pendingActions, setPendingActions] = useState<Record<string, boolean>>({})
  const pendingRef = useRef<Record<string, boolean>>({})

  const isPending = useCallback((key: string) => !!pendingActions[key], [pendingActions])

  const runAction = useCallback(async (key: string, fn: () => Promise<any>) => {
    if (pendingRef.current[key]) return
    pendingRef.current[key] = true
    setPendingActions((prev) => ({ ...prev, [key]: true }))
    try {
      return await fn()
    } finally {
      delete pendingRef.current[key]
      setPendingActions((prev) => {
        if (!prev[key]) return prev
        const next = { ...prev }
        delete next[key]
        return next
      })
    }
  }, [])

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

  // Studio form (persisted in localStorage)
  const defaultGen = {
    template: 'z-image-turbo',
    account: 'acc1',
    sid: '',
    hardware: 'T4',
    checkpoint: 'v1-5-pruned-emaonly-fp16.safetensors',
    prompt: 'a cozy cyberpunk ramen shop in Tokyo at night, neon reflections, masterpiece, detailed',
    neg_prompt: '',
    width: 1024,
    height: 1024,
    steps: 8,
    cfg: 1.0,
    seed: -1,
    count: 1,
    auto_stop: false,
  }
  const [gen, setGen] = useState(() => {
    try {
      const saved = localStorage.getItem('colabui_studio_gen_v1')
      if (saved) {
        return { ...defaultGen, ...JSON.parse(saved) }
      }
    } catch {
      // ignore corrupted storage
    }
    return defaultGen
  })
  useEffect(() => {
    try {
      localStorage.setItem('colabui_studio_gen_v1', JSON.stringify(gen))
    } catch {
      // ignore storage quota errors
    }
  }, [gen])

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
    return runAction('refresh:models', async () => {
      const qs = force ? '?refresh=1' : ''
      const [mRes, umRes, qRes] = await Promise.all([
        api(`/api/drive/models${qs}`).catch(() => null),
        api(`/api/user/models${qs}`).catch(() => null),
        api(`/api/drive/quota${qs}`).catch(() => null),
      ])
      if (mRes) {
        setModels(mRes)
        const ckpts = mRes.checkpoints || []
        if (ckpts.length > 0) {
          setGen((g) => (ckpts.some((c) => c.name === g.checkpoint) ? g : { ...g, checkpoint: ckpts[0].name }))
        }
      }
      if (umRes) setUserModels(umRes)
      if (qRes) setQuota(qRes)
    })
  }, [runAction])

  const refreshQuotaOnly = useCallback(async () => {
    return runAction('refresh:quota', async () => {
      setBusyMsg('正在刷新 Drive 配额...')
      try {
        const qRes = await api('/api/drive/quota?refresh=1')
        if (qRes) setQuota(qRes)
      } catch {}
      finally {
        setBusyMsg('')
      }
    })
  }, [runAction])

  const refreshAllAccounts = useCallback(async () => {
    return runAction('accounts:refresh_all', async () => {
      setBusyMsg('正在刷新全部账号状态...')
      try {
        const res = await api('/api/accounts?refresh=1')
        setAccounts(res.accounts || [])
      } catch (err) {
        alert(err.message)
      } finally {
        setBusyMsg('')
      }
    })
  }, [runAction])

  const refreshSingleAccount = useCallback(async (accName) => {
    return runAction(`acc:refresh:${accName}`, async () => {
      setBusyMsg(`正在刷新 ${accName} 状态...`)
      try {
        const st = await api(`/api/accounts/${encodeURIComponent(accName)}/refresh`, { method: 'POST' })
        setAccounts((prev) => prev.map((a) => (a.name === accName ? st : a)))
      } catch (err) {
        alert(err.message)
      } finally {
        setBusyMsg('')
      }
    })
  }, [runAction])

  const refreshOutputsOnly = useCallback(async () => {
    return runAction('refresh:outputs', async () => {
      setBusyMsg('正在刷新成品图库...')
      try {
        const list = await api('/api/drive/outputs?refresh=1')
        if (Array.isArray(list)) setOutputs(list)
      } catch {}
      finally {
        setBusyMsg('')
      }
    })
  }, [runAction])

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
      const [accRes, qRes, mRes, umRes, oRes, jRes, stRes] = await Promise.all([
        api(`/api/accounts${forceAcc ? '?refresh=1' : ''}`),
        api('/api/drive/quota').catch(() => null),
        api('/api/drive/models').catch(() => ({})),
        api('/api/user/models').catch(() => ({})),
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
      if (umRes) setUserModels(umRes)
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
    const scope = window.location.pathname.startsWith('/admin') ? 'admin' : 'console'
    api(`/api/auth/me?scope=${scope}`)
      .then((res) => {
        setAuth({
          loading: false,
          authenticated: !!res.authenticated,
          googleOAuthEnabled: !!res.google_oauth_enabled,
          authProvider: res.auth_provider || '',
          username: res.username || '',
          email: res.email || '',
          name: res.name || '',
          avatarUrl: res.avatar_url || '',
          role: res.role || '',
          activeAccount: res.active_account || 'acc1',
        })
      })
      .catch(() =>
        setAuth({
          loading: false,
          authenticated: false,
          googleOAuthEnabled: false,
          authProvider: '',
          username: '',
          email: '',
          name: '',
          avatarUrl: '',
          role: '',
          activeAccount: 'acc1',
        })
      )
  }, [])

  useEffect(() => {
    if (auth.authenticated && !window.location.pathname.startsWith('/admin')) loadAll(false)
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
    const hasRunning = jobs.some((j) => j.status === 'running' || j.status === 'queued')
    if (!hasRunning) return
    const t = setInterval(async () => {
      try {
        const list = await api('/api/jobs')
        setJobs(list)
        if (!list.some((j) => j.status === 'running' || j.status === 'queued')) {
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
    return runAction('auth:login', async () => {
      setLoginErr('')
      try {
        const res = await api('/api/auth/login', { method: 'POST', body: JSON.stringify(loginForm) })
        setAuth({ loading: false, authenticated: true, username: res.username, activeAccount: res.active_account || 'acc1' })
        setLoginForm((f) => ({ ...f, password: '' }))
      } catch (err) {
        setLoginErr(err.message)
      }
    })
  }

  async function onLogout() {
    return runAction('auth:logout', async () => {
      const scope = window.location.pathname.startsWith('/admin') ? 'admin' : 'console'
      await api(`/api/auth/logout?scope=${scope}`, { method: 'POST' })
      setAuth({ loading: false, authenticated: false, username: '', activeAccount: 'acc1' })
    })
  }

  async function onSwitchAccount(acc) {
    return runAction(`acc:switch:${acc}`, async () => {
      try {
        await api('/api/accounts/switch', { method: 'POST', body: JSON.stringify({ account: acc }) })
        setAuth((a) => ({ ...a, activeAccount: acc }))
        setGen((g) => ({ ...g, account: acc }))
        setDl((d) => ({ ...d, account: acc }))
      } catch (err) {
        alert(err.message)
      }
    })
  }

  async function onStartRuntime(acc, gpu) {
    return runAction(`acc:start:${acc}`, async () => {
      setBusyMsg(`正在为 ${acc} 启动 ${gpu} 运行时...`)
      try {
        await api(`/api/accounts/${acc}/start`, { method: 'POST', body: JSON.stringify({ session: 'studio', gpu }) })
        await loadAll(true)
      } catch (err) {
        alert(err.message)
      } finally {
        setBusyMsg('')
      }
    })
  }

  async function onStopAll(acc) {
    return runAction(`acc:stopall:${acc}`, async () => {
      setBusyMsg(`正在释放 ${acc} 所有会话...`)
      try {
        await api(`/api/accounts/${acc}/stop`, { method: 'POST' })
        await loadAll(true)
      } catch (err) {
        alert(err.message)
      } finally {
        setBusyMsg('')
      }
    })
  }

  async function onGenerate(e) {
    e.preventDefault()
    return runAction('job:generate', async () => {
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
            count: Math.max(1, Math.min(50, Number(gen.count) || 1)),
          }),
        })
        const created = Array.isArray(j?.jobs) ? j.jobs : [j]
        setJobs((prev) => [...created, ...prev])
        if (created[0]?.id) setSelectedJobId(created[0].id)
      } catch (err) {
        alert(err.message)
      }
    })
  }

  async function onDownloadModel(e) {
    e.preventDefault()
    return runAction('job:download', async () => {
      try {
        const j = await api('/api/user/models/download', { method: 'POST', body: JSON.stringify(dl) })
        setJobs((prev) => [j, ...prev])
        setSelectedJobId(j.id)
        setDl((d) => ({ ...d, url: '', filename: '' }))
      } catch (err) {
        alert(err.message)
      }
    })
  }

  async function onImportMasterModel(m) {
    if (!m?.id) return
    return runAction(`model:import:${m.id}`, async () => {
      try {
        const j = await api('/api/user/models/import-master', {
          method: 'POST',
          body: JSON.stringify({
            file_id: m.id,
            category: m.category,
            filename: m.name,
            size_bytes: m.size_bytes || 0,
          }),
        })
        setJobs((prev) => [j, ...prev])
        setSelectedJobId(j.id)
      } catch (err) {
        alert(err.message)
      }
    })
  }

  async function onCancelJob(jobId) {
    if (!jobId) return
    return runAction(`job:cancel:${jobId}`, async () => {
      try {
        const j = await api(`/api/jobs/${encodeURIComponent(jobId)}/cancel`, { method: 'POST' })
        setJobs((prev) => prev.map((x) => (x.id === jobId ? j : x)))
      } catch (err) {
        alert(err.message)
      }
    })
  }

  async function onDeleteJob(jobId) {
    if (!jobId) return
    return runAction(`job:del:${jobId}`, async () => {
      try {
        await api(`/api/jobs/${encodeURIComponent(jobId)}`, { method: 'DELETE' })
        setJobs((prev) => prev.filter((x) => x.id !== jobId))
      } catch (err) {
        alert(err.message)
      }
    })
  }

  async function onClearFinishedJobs(type = '') {
    return runAction('jobs:clear_dl', async () => {
      try {
        await api('/api/jobs/clear-finished', {
          method: 'POST',
          body: JSON.stringify({ type }),
        })
        setJobs((prev) =>
          prev.filter((j) => {
            const finished = j.status === 'succeeded' || j.status === 'failed' || j.status === 'canceled'
            const typeMatch = !type || j.type === type
            return !(finished && typeMatch)
          }),
        )
      } catch (err) {
        alert(err.message)
      }
    })
  }

  async function onClearFailedJobs(type = '') {
    return runAction('jobs:clear_failed', async () => {
      try {
        await api('/api/jobs/clear-failed', {
          method: 'POST',
          body: JSON.stringify({ type }),
        })
        setJobs((prev) =>
          prev.filter((j) => {
            const typeMatch = !type || j.type === type
            return !(j.status === 'failed' && typeMatch)
          }),
        )
      } catch (err) {
        alert(err.message)
      }
    })
  }

  async function onClearQueuedJobs(type = '') {
    return runAction('jobs:clear_queued', async () => {
      try {
        await api('/api/jobs/clear-queued', {
          method: 'POST',
          body: JSON.stringify({ type }),
        })
        setJobs((prev) =>
          prev.filter((j) => {
            const typeMatch = !type || j.type === type
            return !(j.status === 'queued' && typeMatch)
          }),
        )
      } catch (err) {
        alert(err.message)
      }
    })
  }

  async function onConfirmRename(e) {
    e.preventDefault()
    if (!renameTarget) return
    return runAction('modal:rename', async () => {
      setModelOpErr('')
      setBusyMsg(`正在重命名 ${renameTarget.name}...`)
      try {
        await api(`/api/user/models/${renameTarget.id}/rename`, {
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
    })
  }

  async function onConfirmMove(e) {
    e.preventDefault()
    if (!moveTarget) return
    return runAction('modal:move', async () => {
      setModelOpErr('')
      setBusyMsg(`正在移动 ${moveTarget.name} 到 models/${moveCategory}...`)
      try {
        await api(`/api/user/models/${moveTarget.id}/move`, {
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
    })
  }

  async function onDeleteModel(m) {
    if (!confirm(`确定永久删除 Google Drive 中的模型文件？\n\nmodels/${m.category}/${m.name} (${fmtBytes(m.size_bytes)})\n\n删除后将立即释放 Drive 空间且无法恢复。`)) {
      return
    }
    return runAction(`model:del:${m.id}`, async () => {
      setBusyMsg(`正在删除 ${m.name}...`)
      try {
        await api(`/api/user/models/${m.id}`, { method: 'DELETE' })
        await refreshModelsAndQuota()
      } catch (err) {
        alert(err.message)
      } finally {
        setBusyMsg('')
      }
    })
  }

  async function onStartOAuth() {
    return runAction('oauth:start', async () => {
      setOauthMsg('正在请求 Google 授权链接...')
      setOauthUrl('')
      try {
        const res = await api('/api/accounts/oauth/start', { method: 'POST', body: JSON.stringify({ account: oauthAcc }) })
        setOauthUrl(res.url)
        setOauthMsg('请打开链接登录对应 Google 账号，并将授权码尽快粘贴到下方')
      } catch (err) {
        setOauthMsg(err.message)
      }
    })
  }

  async function onCompleteOAuth() {
    return runAction('oauth:complete', async () => {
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
    })
  }

  async function onChangePassword(e) {
    e.preventDefault()
    return runAction('modal:pw', async () => {
      setPwMsg('')
      try {
        await api('/api/auth/password', { method: 'POST', body: JSON.stringify(pwForm) })
        setPwMsg('密码修改成功')
        setPwForm({ old_password: '', new_password: '' })
        setTimeout(() => setPwModal(false), 800)
      } catch (err) {
        setPwMsg(err.message)
      }
    })
  }

  async function onSaveConfig(e) {
    e.preventDefault()
    return runAction('modal:cfg', async () => {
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
    })
  }

  async function onCreateSession(acc) {
    return runAction(`acc:createsess:${acc}`, async () => {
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
    })
  }

  async function onDeleteSession(acc, s) {
    const label = s.orphan ? s.endpoint : s.name
    if (!confirm(`确定删除 ${acc} 的会话 [${label}] (${s.hardware}) 吗？`)) return
    return runAction(`sess:del:${acc}/${label}`, async () => {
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
    })
  }

  async function onInstallWhisperEnv(acc, sid) {
    return runAction(`sess:whisper:${acc}/${sid}`, async () => {
      setBusyMsg(`正在向会话 ${acc}/${sid} 下发 Whisper 环境安装...`)
      try {
        await api(`/api/whisper/session/${encodeURIComponent(acc)}/${encodeURIComponent(sid)}/setup`, {
          method: 'POST',
          body: JSON.stringify({ install_deps: true, model: '' }),
        })
      } catch (_) {
        // Error is recorded in session Whisper logs
      } finally {
        setBusyMsg('')
      }
    })
  }

  async function onStartComfyUI(acc, sid) {
    return runAction(`sess:comfy:${acc}/${sid}`, async () => {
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
    })
  }

  async function onStopComfyUI(acc, sid) {
    return runAction(`sess:comfy:${acc}/${sid}`, async () => {
      setBusyMsg(`正在关闭会话 ${acc}/${sid} 的 ComfyUI...`)
      try {
        await api(`/api/accounts/${acc}/sessions/${encodeURIComponent(sid)}/comfyui/stop`, { method: 'POST' })
        await loadAll(false)
      } catch (err) {
        alert(err.message)
      } finally {
        setBusyMsg('')
      }
    })
  }

  async function onStartSessionTunnel(acc, sid) {
    return runAction(`sess:tunnel:${acc}/${sid}`, async () => {
      setBusyMsg(`正在开启会话 ${acc}/${sid} 转发...`)
      try {
        await api(`/api/accounts/${acc}/sessions/${encodeURIComponent(sid)}/tunnel/start`, { method: 'POST' })
        await loadAll(false)
      } catch (err) {
        alert(err.message)
      } finally {
        setBusyMsg('')
      }
    })
  }

  async function onEnqueueSync(items, actionKey = 'sync:enqueue_batch') {
    if (!syncSessionKey) {
      alert('请先在右侧选择一个 Go Agent 在线的会话')
      return
    }
    if (!items || items.length === 0) {
      alert('请先勾选要同步的模型文件')
      return
    }
    return runAction(actionKey, async () => {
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
    })
  }

  async function onPushSessionModels(items, actionKey = 'sync:push_batch') {
    if (!syncSessionKey) {
      alert('请先在右侧选择一个 Go Agent 在线的会话')
      return
    }
    if (!items || items.length === 0) return
    return runAction(actionKey, async () => {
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
    })
  }

  async function onCancelSyncTask(taskId) {
    return runAction(`sync:cancel:${taskId}`, async () => {
      try {
        await api(`/api/sync/tasks/${encodeURIComponent(taskId)}/cancel`, { method: 'POST' })
        await loadSyncTasks()
      } catch (err) {
        alert(err.message)
      }
    })
  }

  async function onClearSyncTasks() {
    return runAction('sync:clear', async () => {
      try {
        await api('/api/sync/tasks/clear', { method: 'POST' })
        await loadSyncTasks()
      } catch (err) {
        alert(err.message)
      }
    })
  }

  async function onDeleteSessionModel(cat, filename) {
    if (!syncSessionKey) return
    if (!confirm(`确定从会话 ${syncSessionKey} 中删除 models/${cat}/${filename} 吗？（不影响主仓 Google Drive）`)) return
    return runAction(`sync:del:${cat}/${filename}`, async () => {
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
    })
  }

  async function onStopSessionTunnel(acc, sid) {
    return runAction(`sess:tunnel:${acc}/${sid}`, async () => {
      setBusyMsg(`正在关闭会话 ${acc}/${sid} 转发...`)
      try {
        await api(`/api/accounts/${acc}/sessions/${encodeURIComponent(sid)}/tunnel/stop`, { method: 'POST' })
        await loadAll(false)
      } catch (err) {
        alert(err.message)
      } finally {
        setBusyMsg('')
      }
    })
  }

  async function onToggleKeepalive(acc, sid, enabled) {
    return runAction(`sess:keepalive:${acc}/${sid}`, async () => {
      try {
        await api(`/api/accounts/${encodeURIComponent(acc)}/sessions/${encodeURIComponent(sid)}/keepalive`, {
          method: 'POST',
          body: JSON.stringify({ enabled }),
        })
        await loadAll(false)
      } catch (err) {
        alert(err.message)
      }
    })
  }

  async function onToggleOutputSync(acc, sid, enabled) {
    return runAction(`sess:outsync:${acc}/${sid}`, async () => {
      try {
        await api(`/api/accounts/${acc}/sessions/${encodeURIComponent(sid)}/output-sync`, {
          method: 'POST',
          body: JSON.stringify({ enabled }),
        })
        await loadAll(false)
      } catch (err) {
        alert(err.message)
      }
    })
  }

  async function onSyncOutputsNow(acc, sid) {
    return runAction(`sess:outnow:${acc}/${sid}`, async () => {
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
    })
  }

  const isAdminRoute = window.location.pathname.startsWith('/admin')

  if (auth.loading) return <div className="login-wrap">加载中...</div>

  if (isAdminRoute && !auth.authenticated) {
    return (
      <div className="login-wrap">
        <form className="login-card" onSubmit={onLogin}>
          <h1>ColabUI Admin</h1>
          <div className="field">
            <label>管理员用户名</label>
            <input
              value={loginForm.username}
              onChange={(e) => setLoginForm({ ...loginForm, username: e.target.value })}
              autoComplete="username"
              required
            />
          </div>
          <div className="field">
            <label>管理员密码</label>
            <input
              type="password"
              value={loginForm.password}
              onChange={(e) => setLoginForm({ ...loginForm, password: e.target.value })}
              autoComplete="current-password"
              required
            />
          </div>
          {loginErr && <div className="err-text">{loginErr}</div>}
          <button className="btn btn-primary" style={{ width: '100%', marginTop: 14 }} type="submit" disabled={isPending('auth:login')}>
            {isPending('auth:login') ? '登录中...' : '登录管理后台'}
          </button>
          <div style={{ textAlign: 'center', marginTop: 12 }}>
            <a href="/console" style={{ fontSize: 12.5, color: 'var(--muted)' }}>前往用户控制台 /console</a>
          </div>
        </form>
      </div>
    )
  }

  if (isAdminRoute && auth.authenticated) {
    return (
      <AdminPanel
        auth={auth}
        theme={theme}
        setTheme={setTheme}
        onLogout={onLogout}
      />
    )
  }

  if (!auth.authenticated) {
    return (
      <div className="login-wrap">
        <div className="login-card">
          <h1>ColabUI Studio</h1>

          {auth.googleOAuthEnabled ? (
            <div style={{ marginTop: 16 }}>
              <a
                href="/auth/google/login"
                className="btn btn-primary"
                style={{ width: '100%', display: 'flex', alignItems: 'center', justifyContent: 'center', gap: 8, textDecoration: 'none', boxSizing: 'border-box' }}
              >
                <svg width="16" height="16" viewBox="0 0 24 24" fill="currentColor"><path d="M21.35 11.1h-9.18v2.98h5.27c-.23 1.24-.92 2.29-1.96 2.99v2.48h3.17c1.86-1.71 2.93-4.23 2.93-7.21 0-.69-.06-1.36-.23-1.24z"/><path d="M12.17 22c2.65 0 4.88-.88 6.51-2.38l-3.17-2.48c-.88.59-2 .94-3.34.94-2.57 0-4.74-1.73-5.52-4.06H3.38v2.56C5 19.8 8.33 22 12.17 22z"/><path d="M6.65 14.02a5.88 5.88 0 0 1 0-3.74V7.72H3.38a9.98 9.98 0 0 0 0 8.86l3.27-2.56z"/><path d="M12.17 6.22c1.44 0 2.74.5 3.76 1.47l2.82-2.82C17.04 3.28 14.82 2.3 12.17 2.3 8.33 2.3 5 4.5 3.38 7.72l3.27 2.56c.78-2.33 2.95-4.06 5.52-4.06z"/></svg>
                <span>使用 Google 账号登录</span>
              </a>
            </div>
          ) : (
            <div style={{ fontSize: 13, color: 'var(--muted)', marginTop: 12 }}>
              Google 登录尚未配置，请使用 <a href="/admin">/admin</a> 本地管理员入口。
            </div>
          )}
        </div>
      </div>
    )
  }

  const activeJob = jobs.find((j) => j.id === selectedJobId) || jobs[0]
  const latestDlJob = jobs.find((j) => j.type === 'download')
  const ckptList = models.checkpoints || []

  // /console strictly shows the user's own personal model library (no admin role branching)
  const activeModelsMap = userModels
  const allModels = MODEL_CATEGORIES.flatMap((cat) => (activeModelsMap[cat] || []).map((m) => ({ ...m, category: cat })))
  const filteredModels = allModels.filter((m) => {
    if (modelCatFilter !== 'all' && m.category !== modelCatFilter) return false
    if (modelSearch.trim() && !m.name.toLowerCase().includes(modelSearch.trim().toLowerCase())) return false
    return true
  })
  const totalModelBytes = allModels.reduce((s, m) => s + (m.size_bytes || 0), 0)
  const activeSyncCount = syncTasks.filter((t) => t.status === 'running' || t.status === 'pending').length
  const quotaPct = quota && quota.limit_bytes > 0 ? Math.min(100, (quota.used_bytes * 100) / quota.limit_bytes) : 0
  const tabMeta = {
    models: { title: 'Drive 模型仓', subtitle: `${allModels.length} · ${fmtBytes(totalModelBytes)}` },
    sync: { title: '模型与工作流同步', subtitle: '' },
    accounts: { title: '账号与 Colab 会话', subtitle: `${accounts.length}` },
    settings: { title: '个人设置与账号绑定', subtitle: '' },
    studio: { title: '文生图与任务', subtitle: '' },
    gallery: { title: '成品图库', subtitle: `${outputs.length}` },
  }[tab] || { title: 'ColabUI Studio', subtitle: '' }

  const switchTab = (next) => {
    setTab(next)
    setSidebarOpen(false)
    const targetPath = TAB_TO_PATH[next]
    if (targetPath && window.location.pathname !== targetPath) {
      window.history.pushState({ tab: next }, '', targetPath)
    }
    if (next === 'sync') {
      loadSyncTasks()
      if (syncSessionKey) loadSessionModels(syncSessionKey)
    }
  }

  return (
    <div className="app-shell">
      <div className={`sidebar-overlay ${sidebarOpen ? 'open' : ''}`} onClick={() => setSidebarOpen(false)} />

      <aside className={`sidebar ${sidebarOpen ? 'open' : ''}`}>
        <div className="sidebar-head">
          <div className="brand-mark">
            <span className="brand-dot">C</span>
            <span>ColabUI</span>
          </div>
          <button
            className="foot-btn"
            style={{ padding: '5px 8px' }}
            title={theme === 'dark' ? '切换到浅色模式' : '切换到深色模式'}
            onClick={() => setTheme((t) => (t === 'dark' ? 'light' : 'dark'))}
          >
            {theme === 'dark' ? '☀️' : '🌙'}
          </button>
        </div>

        <nav className="sidebar-nav">
          <div className="nav-group-label">公共</div>
          <button className={`nav-item ${tab === 'settings' ? 'active' : ''}`} onClick={() => switchTab('settings')}>
            <span className="nav-item-left">
              <svg className="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8"><path d="M20 21v-2a4 4 0 0 0-4-4H8a4 4 0 0 0-4 4v2" /><circle cx="12" cy="7" r="4" /></svg>
              <span>个人设置</span>
            </span>
          </button>

          <button className={`nav-item ${tab === 'accounts' ? 'active' : ''}`} onClick={() => switchTab('accounts')}>
            <span className="nav-item-left">
              <svg className="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8"><rect x="2" y="3" width="20" height="14" rx="2" /><path d="M8 21h8M12 17v4" /></svg>
              <span>账号与会话</span>
            </span>
            <span className="nav-count">{accounts.length}</span>
          </button>

          <button className={`nav-item ${tab === 'models' ? 'active' : ''}`} onClick={() => switchTab('models')}>
            <span className="nav-item-left">
              <svg className="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8"><path d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z" /></svg>
              <span>Drive 模型仓</span>
            </span>
            <span className="nav-count">{allModels.length}</span>
          </button>

          <div className="nav-group-label">ComfyUI</div>

          <button className={`nav-item ${tab === 'sync' ? 'active' : ''}`} onClick={() => switchTab('sync')}>
            <span className="nav-item-left">
              <svg className="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8"><path d="M17 2l4 4-4 4" /><path d="M3 11v-1a4 4 0 0 1 4-4h14" /><path d="M7 22l-4-4 4-4" /><path d="M21 13v1a4 4 0 0 1-4 4H3" /></svg>
              <span>模型与工作流同步</span>
            </span>
            {activeSyncCount > 0 && <span className="badge badge-amber">{activeSyncCount}</span>}
          </button>

          <button className={`nav-item ${tab === 'studio' ? 'active' : ''}`} onClick={() => switchTab('studio')}>
            <span className="nav-item-left">
              <svg className="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8"><path d="M12 3l1.9 5.8L20 11l-6.1 2.2L12 19l-1.9-5.8L4 11l6.1-2.2z" /></svg>
              <span>文生图 / 任务</span>
            </span>
          </button>

          <button className={`nav-item ${tab === 'gallery' ? 'active' : ''}`} onClick={() => switchTab('gallery')}>
            <span className="nav-item-left">
              <svg className="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8"><rect x="3" y="3" width="18" height="18" rx="2" /><circle cx="8.5" cy="8.5" r="1.5" /><path d="M21 15l-5-5L5 21" /></svg>
              <span>成品图库</span>
            </span>
            <span className="nav-count">{outputs.length}</span>
          </button>

          <div className="nav-group-label">Faster-Whisper</div>
          <button className={`nav-item ${tab === 'whisper-create' ? 'active' : ''}`} onClick={() => switchTab('whisper-create')}>
            <span className="nav-item-left">
              <svg className="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8"><path d="M12 1a3 3 0 0 0-3 3v8a3 3 0 0 0 6 0V4a3 3 0 0 0-3-3z" /><path d="M19 10v2a7 7 0 0 1-14 0v-2" /><line x1="12" y1="19" x2="12" y2="23" /><line x1="8" y1="23" x2="16" y2="23" /></svg>
              <span>新建任务</span>
            </span>
          </button>

          <button className={`nav-item ${tab === 'whisper-tasks' ? 'active' : ''}`} onClick={() => switchTab('whisper-tasks')}>
            <span className="nav-item-left">
              <svg className="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8"><path d="M9 11l3 3L22 4" /><path d="M21 12v7a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11" /></svg>
              <span>任务列表</span>
            </span>
          </button>

          <button className={`nav-item ${tab === 'whisper-models' ? 'active' : ''}`} onClick={() => switchTab('whisper-models')}>
            <span className="nav-item-left">
              <svg className="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8"><path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4" /><polyline points="7 10 12 15 17 10" /><line x1="12" y1="15" x2="12" y2="3" /></svg>
              <span>模型导入</span>
            </span>
          </button>
        </nav>

        <div className="sidebar-foot">
          {quota && (
            <div className="quota-box" title="点击刷新 Drive 主仓配额" onClick={refreshQuotaOnly}>
              <div className="quota-row">
                <span>Drive 主仓</span>
                <span>{fmtBytes(quota.used_bytes)} / {fmtBytes(quota.limit_bytes)}</span>
              </div>
              <div className="quota-bar">
                <div className="quota-fill" style={{ width: `${Math.max(2, quotaPct)}%` }} />
              </div>
            </div>
          )}

          <select
            style={{ padding: '7px 10px', fontSize: 13 }}
            value={auth.activeAccount}
            onChange={(e) => onSwitchAccount(e.target.value)}
            title="当前算力账号"
          >
            {accounts.map((a) => (
              <option key={a.name} value={a.name}>
                {a.name} · {a.sessions?.length || 0} 活跃会话
              </option>
            ))}
          </select>

          <div className="foot-actions">
            <button
              className="foot-btn"
              onClick={() => {
                setCfgPublicUrl(publicUrl || window.location.origin)
                setCfgMsg('')
                setCfgModal(true)
              }}
            >
              转发设置
            </button>
            <button className="foot-btn" onClick={() => { setPwMsg(''); setPwModal(true) }}>
              修改密码
            </button>
          </div>
          <button className="foot-btn foot-btn-danger" style={{ width: '100%' }} onClick={onLogout} disabled={isPending('auth:logout')}>
            {isPending('auth:logout') ? '退出中...' : '退出登录'}
          </button>
        </div>
      </aside>

      <div className="main-area">
        <header className="main-header">
          <div className="main-title">
            <button className="menu-btn" onClick={() => setSidebarOpen((o) => !o)} aria-label="菜单">
              ☰
            </button>
            <span>{tabMeta.title}</span>
            {tabMeta.subtitle && (
              <span className="main-title-sub" style={{ fontSize: 12.5, fontWeight: 400, color: 'var(--muted)' }}>{tabMeta.subtitle}</span>
            )}
          </div>
          {busyMsg && <span className="badge badge-amber">{busyMsg}</span>}
        </header>

        <main className="container">
        {tab === 'models' && (
          <ModelsTab
            mode="user"
            models={activeModelsMap}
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
            masterModels={models}
            onImportMasterModel={onImportMasterModel}
            accounts={accounts}
            dl={dl}
            setDl={setDl}
            onDownloadModel={onDownloadModel}
            latestDlJob={latestDlJob}
            dlJobs={jobs.filter((j) => j.type === 'download')}
            onCancelJob={onCancelJob}
            onDeleteJob={onDeleteJob}
            onClearFinishedJobs={onClearFinishedJobs}
            isPending={isPending}
          />
        )}

        {tab === 'sync' && (
          <SyncTab
            accounts={accounts}
            allModels={allModels}
            masterModels={models}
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
            isPending={isPending}
          />
        )}

        {tab === 'studio' && (
          <StudioTab
            accounts={accounts}
            gen={gen}
            setGen={setGen}
            onGenerate={onGenerate}
            jobs={jobs}
            onCancelJob={onCancelJob}
            onDeleteJob={onDeleteJob}
            onClearFinishedJobs={onClearFinishedJobs}
            onClearFailedJobs={onClearFailedJobs}
            onClearQueuedJobs={onClearQueuedJobs}
            isPending={isPending}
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
            onOpenOAuth={() => {
              if (auth.authMode === 'google') {
                switchTab('settings')
                return
              }
              setOauthAcc(`acc${accounts.length + 1}`); setOauthUrl(''); setOauthCode(''); setOauthMsg(''); setOauthModal(true)
            }}
            onGoSettings={() => switchTab('settings')}
            onSwitchAccount={onSwitchAccount}
            onStopAll={onStopAll}
            onCreateSession={onCreateSession}
            onInstallWhisperEnv={onInstallWhisperEnv}
            onStartComfyUI={onStartComfyUI}
            onStopComfyUI={onStopComfyUI}
            onStartSessionTunnel={onStartSessionTunnel}
            onStopSessionTunnel={onStopSessionTunnel}
            onToggleOutputSync={onToggleOutputSync}
            onSyncOutputsNow={onSyncOutputsNow}
            onToggleKeepalive={onToggleKeepalive}
            onDeleteSession={onDeleteSession}
            onCancelJob={onCancelJob}
            isPending={isPending}
          />
        )}

        {tab === 'gallery' && (
          <GalleryTab
            auth={auth}
            outputs={outputs}
            refreshOutputsOnly={refreshOutputsOnly}
            onSelectLightbox={setLightbox}
            onGoSettings={() => switchTab('settings')}
            isPending={isPending}
          />
        )}

        {tab === 'settings' && (
          <SettingsTab auth={auth} onLogout={onLogout} />
        )}

        {tab.startsWith('whisper-') && (
          <WhisperTab
            accounts={accounts}
            userWhisperModels={userModels.whisper || []}
            section={tab.replace('whisper-', '') as 'create' | 'tasks' | 'models'}
            onSwitchSection={(sec) => switchTab(`whisper-${sec}`)}
          />
        )}
        </main>
      </div>

      <Modals
        isPending={isPending}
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

