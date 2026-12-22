import React, { useCallback, useEffect, useRef, useState } from 'react'
import { api, fmtBytes } from '../api'

const QUICK_PATHS = [
  { label: '/content', path: '/content' },
  { label: 'ComfyUI', path: '/content/ComfyUI' },
  { label: 'input', path: '/content/ComfyUI/input' },
  { label: 'output', path: '/content/ComfyUI/output' },
  { label: 'models', path: '/content/ComfyUI/models' },
  { label: 'custom_nodes', path: '/content/ComfyUI/custom_nodes' },
  { label: 'workflows', path: '/content/ComfyUI/user/default/workflows' },
]

const QUICK_CMDS = [
  'ls -la',
  'nvidia-smi',
  'df -h /content',
  'ps -ef | grep -E "python|colab-agent" | grep -v grep',
  'tail -n 30 /tmp/comfyui.log',
]

export default function SessionToolsModal({ session, onClose }) {
  const { account, sid, initialTab = 'logs' } = session || {}
  const [tab, setTab] = useState(initialTab)

  // Logs state
  const [logSource, setLogSource] = useState('all') // all | server | comfyui | agent
  const [liveRefresh, setLiveRefresh] = useState(true)
  const [autoScroll, setAutoScroll] = useState(true)
  const [serverLogs, setServerLogs] = useState([])
  const [remoteLogText, setRemoteLogText] = useState('')
  const [logLoading, setLogLoading] = useState(false)
  const [logErr, setLogErr] = useState('')
  const logBoxRef = useRef(null)

  // WebShell state
  const [cwd, setCwd] = useState('/content')
  const [cmdInput, setCmdInput] = useState('')
  const [shellBusy, setShellBusy] = useState(false)
  const [shellHistory, setShellHistory] = useState([])
  const [cmdHistory, setCmdHistory] = useState([])
  const [histIdx, setHistIdx] = useState(-1)
  const shellEndRef = useRef(null)

  // File Manager state
  const [fsPath, setFsPath] = useState('/content')
  const [fsParent, setFsParent] = useState('/')
  const [fsItems, setFsItems] = useState([])
  const [fsLoading, setFsLoading] = useState(false)
  const [fsErr, setFsErr] = useState('')
  const [fsBusy, setFsBusy] = useState('')
  const [editFile, setEditFile] = useState(null) // { path, content, truncated }
  const uploadInputRef = useRef(null)

  const base = `/api/accounts/${encodeURIComponent(account)}/sessions/${encodeURIComponent(sid)}`

  const fetchLogs = useCallback(async (quiet = false) => {
    if (!account || !sid) return
    if (!quiet) setLogLoading(true)
    setLogErr('')
    try {
      const res = await api(`${base}/logs?source=${encodeURIComponent(logSource)}&limit=300`)
      setServerLogs(Array.isArray(res?.entries) ? res.entries : [])
      setRemoteLogText(typeof res?.remote_content === 'string' ? res.remote_content : '')
    } catch (err) {
      setLogErr(err.message)
    } finally {
      if (!quiet) setLogLoading(false)
    }
  }, [account, sid, base, logSource])

  useEffect(() => {
    if (tab !== 'logs') return
    fetchLogs(false)
    if (!liveRefresh) return
    const t = setInterval(() => fetchLogs(true), 2500)
    return () => clearInterval(t)
  }, [tab, liveRefresh, fetchLogs])

  useEffect(() => {
    if (tab === 'logs' && autoScroll && logBoxRef.current) {
      logBoxRef.current.scrollTop = logBoxRef.current.scrollHeight
    }
  }, [tab, autoScroll, serverLogs, remoteLogText])

  useEffect(() => {
    if (tab === 'shell' && shellEndRef.current) {
      shellEndRef.current.scrollIntoView({ behavior: 'smooth' })
    }
  }, [tab, shellHistory])

  async function onClearLogs() {
    if (!confirm('确认清空该会话的服务端日志记录？')) return
    try {
      await api(`${base}/logs`, { method: 'DELETE' })
      setServerLogs([])
    } catch (err) {
      setLogErr(err.message)
    }
  }

  async function runShell(rawCmd?: string) {
    const cmd = (rawCmd ?? cmdInput).trim()
    if (!cmd || shellBusy) return
    setShellBusy(true)
    setCmdInput('')
    setCmdHistory((prev) => [cmd, ...prev.slice(0, 49)])
    setHistIdx(-1)
    try {
      const res = await api(`${base}/shell/exec`, {
        method: 'POST',
        body: JSON.stringify({ cmd, cwd }),
      })
      const nextCwd = res?.cwd || cwd
      setCwd(nextCwd)
      setShellHistory((prev) => [
        ...prev,
        {
          id: Date.now() + Math.random(),
          cwd,
          cmd,
          stdout: res?.stdout || '',
          stderr: res?.stderr || '',
          exit_code: res?.exit_code ?? 0,
        },
      ])
    } catch (err) {
      setShellHistory((prev) => [
        ...prev,
        { id: Date.now() + Math.random(), cwd, cmd, stdout: '', stderr: err.message, exit_code: -1 },
      ])
    } finally {
      setShellBusy(false)
    }
  }

  const loadDir = useCallback(async (dirPath) => {
    if (!account || !sid) return
    setFsLoading(true)
    setFsErr('')
    try {
      const res = await api(`${base}/fs/list?path=${encodeURIComponent(dirPath)}`)
      setFsPath(res?.path || dirPath)
      setFsParent(res?.parent || '/')
      setFsItems(Array.isArray(res?.items) ? res.items : [])
    } catch (err) {
      setFsErr(err.message)
    } finally {
      setFsLoading(false)
    }
  }, [account, sid, base])

  useEffect(() => {
    if (tab === 'files') {
      loadDir(fsPath)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tab])

  async function openTextFile(filePath) {
    setFsBusy(`读取 ${filePath}...`)
    setFsErr('')
    try {
      const res = await api(`${base}/fs/read?path=${encodeURIComponent(filePath)}`)
      setEditFile({ path: res?.path || filePath, content: res?.content || '', truncated: !!res?.truncated })
    } catch (err) {
      setFsErr(err.message)
    } finally {
      setFsBusy('')
    }
  }

  async function saveTextFile() {
    if (!editFile) return
    setFsBusy('保存中...')
    setFsErr('')
    try {
      await api(`${base}/fs/write`, {
        method: 'POST',
        body: JSON.stringify({ path: editFile.path, content: editFile.content }),
      })
      setEditFile(null)
      await loadDir(fsPath)
    } catch (err) {
      setFsErr(err.message)
    } finally {
      setFsBusy('')
    }
  }

  async function onMkdir() {
    const name = prompt('输入新建文件夹名称：')
    if (!name || !name.trim()) return
    const target = `${fsPath.replace(/\/$/, '')}/${name.trim()}`
    setFsBusy('创建目录中...')
    setFsErr('')
    try {
      await api(`${base}/fs/mkdir`, { method: 'POST', body: JSON.stringify({ path: target }) })
      await loadDir(fsPath)
    } catch (err) {
      setFsErr(err.message)
    } finally {
      setFsBusy('')
    }
  }

  async function onDeleteItem(item) {
    if (!confirm(`确认删除「${item.name}」${item.is_dir ? '（含目录下所有文件）' : ''}？`)) return
    setFsBusy(`删除 ${item.name}...`)
    setFsErr('')
    try {
      await api(`${base}/fs/delete`, { method: 'DELETE', body: JSON.stringify({ path: item.path }) })
      await loadDir(fsPath)
    } catch (err) {
      setFsErr(err.message)
    } finally {
      setFsBusy('')
    }
  }

  async function onUploadFile(e) {
    const file = e.target.files?.[0]
    e.target.value = ''
    if (!file) return
    if (file.size > 20 * 1024 * 1024) {
      setFsErr('文件超过 20 MB 限制，请通过 Drive 同步或 WebShell 拉取')
      return
    }
    setFsBusy(`上传 ${file.name}...`)
    setFsErr('')
    try {
      const dataUrl = await new Promise((resolve, reject) => {
        const reader = new FileReader()
        reader.onload = () => resolve(reader.result)
        reader.onerror = () => reject(new Error('读取本地文件失败'))
        reader.readAsDataURL(file)
      })
      const base64 = String(dataUrl).split(',')[1] || ''
      const target = `${fsPath.replace(/\/$/, '')}/${file.name}`
      await api(`${base}/fs/upload`, {
        method: 'POST',
        body: JSON.stringify({ path: target, data_base64: base64 }),
      })
      await loadDir(fsPath)
    } catch (err) {
      setFsErr(err.message)
    } finally {
      setFsBusy('')
    }
  }

  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div
        className="modal"
        style={{ width: 'min(1040px, 95vw)', maxWidth: 1040, height: 'min(82vh, 780px)', display: 'flex', flexDirection: 'column', gap: 12 }}
        onClick={(e) => e.stopPropagation()}
      >
        <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap', gap: 8 }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 12, flexWrap: 'wrap' }}>
            <h3 style={{ margin: 0 }}>会话工作台：<code>{account}/{sid}</code></h3>
            <div className="pill-bar" style={{ marginBottom: 0 }}>
              <button className={`pill ${tab === 'logs' ? 'active' : ''}`} onClick={() => setTab('logs')}>日志</button>
              <button className={`pill ${tab === 'shell' ? 'active' : ''}`} onClick={() => setTab('shell')}>WebShell</button>
              <button className={`pill ${tab === 'files' ? 'active' : ''}`} onClick={() => setTab('files')}>文件管理</button>
            </div>
          </div>
          <button className="btn btn-sm" onClick={onClose}>关闭</button>
        </div>

        {tab === 'logs' && (
          <div style={{ flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column', gap: 8 }}>
            <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap', gap: 8 }}>
              <div className="pill-bar" style={{ marginBottom: 0 }}>
                {[
                  { k: 'all', label: '全部记录' },
                  { k: 'comfyui', label: 'ComfyUI 日志' },
                  { k: 'agent', label: 'Agent 日志' },
                  { k: 'server', label: '服务端日志' },
                ].map((s) => (
                  <button
                    key={s.k}
                    className={`pill ${logSource === s.k ? 'active' : ''}`}
                    onClick={() => setLogSource(s.k)}
                  >
                    {s.label}
                  </button>
                ))}
              </div>
              <div style={{ display: 'flex', gap: 10, alignItems: 'center', flexWrap: 'wrap' }}>
                <label style={{ display: 'inline-flex', alignItems: 'center', gap: 4, fontSize: 12, cursor: 'pointer' }}>
                  <input type="checkbox" style={{ width: 14, height: 14 }} checked={liveRefresh} onChange={(e) => setLiveRefresh(e.target.checked)} />
                  实时更新
                </label>
                <label style={{ display: 'inline-flex', alignItems: 'center', gap: 4, fontSize: 12, cursor: 'pointer' }}>
                  <input type="checkbox" style={{ width: 14, height: 14 }} checked={autoScroll} onChange={(e) => setAutoScroll(e.target.checked)} />
                  自动滚底
                </label>
                <button className="btn btn-sm" disabled={logLoading} onClick={() => fetchLogs(false)}>
                  {logLoading ? '刷新中...' : '刷新'}
                </button>
                <button className="btn btn-sm btn-danger" onClick={onClearLogs}>清空记录</button>
              </div>
            </div>
            {logErr && <div className="err-text" style={{ margin: 0 }}>{logErr}</div>}
            <div
              ref={logBoxRef}
              style={{
                flex: 1,
                minHeight: 0,
                overflow: 'auto',
                background: 'var(--log-bg)',
                color: 'var(--log-text)',
                borderRadius: 10,
                padding: 12,
                fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace',
                fontSize: 12,
                lineHeight: 1.55,
                whiteSpace: 'pre-wrap',
                wordBreak: 'break-all',
              }}
            >
              {(logSource === 'all' || logSource === 'server') && (
                serverLogs.length === 0 ? (
                  <div style={{ color: '#94a3b8' }}>暂无服务端会话日志</div>
                ) : (
                  serverLogs.map((e, i) => (
                    <div key={i}>
                      <span style={{ color: '#94a3b8' }}>{e.ts}</span>{' '}
                      <span style={{ color: '#60a5fa' }}>[{e.source}]</span>{' '}
                      <span>{e.line}</span>
                    </div>
                  ))
                )
              )}
              {(logSource === 'comfyui' || logSource === 'agent') && (
                remoteLogText ? remoteLogText : <div style={{ color: '#94a3b8' }}>日志文件为空或暂不存在</div>
              )}
              {logSource === 'all' && remoteLogText && (
                <>
                  <div style={{ color: '#fbbf24', marginTop: 12, marginBottom: 4 }}>--- ComfyUI 最近日志 (/tmp/comfyui.log) ---</div>
                  <div>{remoteLogText}</div>
                </>
              )}
            </div>
          </div>
        )}

        {tab === 'shell' && (
          <div style={{ flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column', gap: 8 }}>
            <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap', alignItems: 'center' }}>
              {QUICK_CMDS.map((c) => (
                <button key={c} className="btn btn-sm" disabled={shellBusy} onClick={() => runShell(c)}>
                  {c}
                </button>
              ))}
              <button className="btn btn-sm" style={{ marginLeft: 'auto' }} onClick={() => setShellHistory([])}>清屏</button>
            </div>
            <div
              style={{
                flex: 1,
                minHeight: 0,
                overflow: 'auto',
                background: 'var(--log-bg)',
                color: 'var(--log-text)',
                borderRadius: 10,
                padding: 12,
                fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace',
                fontSize: 12.5,
                lineHeight: 1.5,
                whiteSpace: 'pre-wrap',
                wordBreak: 'break-all',
              }}
            >
              <div style={{ color: '#94a3b8', marginBottom: 8 }}>
                通过 Go Agent 隧道执行 bash 命令（单条超时 60s，支持 cd 切换目录与 ↑/↓ 历史命令）。
              </div>
              {shellHistory.map((h) => (
                <div key={h.id} style={{ marginBottom: 10 }}>
                  <div>
                    <span style={{ color: '#4ade80' }}>root@{account}/{sid}:{h.cwd}$</span>{' '}
                    <span style={{ color: '#f8fafc', fontWeight: 600 }}>{h.cmd}</span>
                  </div>
                  {h.stdout && <div>{h.stdout}</div>}
                  {h.stderr && <div style={{ color: '#f87171' }}>{h.stderr}</div>}
                  {h.exit_code !== 0 && (
                    <div style={{ color: '#fbbf24', fontSize: 11 }}>[exit {h.exit_code}]</div>
                  )}
                </div>
              ))}
              {shellBusy && <div style={{ color: '#60a5fa' }}>执行中...</div>}
              <div ref={shellEndRef} />
            </div>
            <form
              style={{ display: 'flex', gap: 8, alignItems: 'center' }}
              onSubmit={(e) => {
                e.preventDefault()
                runShell()
              }}
            >
              <span style={{ fontFamily: 'monospace', fontSize: 12, color: 'var(--muted)', whiteSpace: 'nowrap' }}>
                {cwd}$
              </span>
              <input
                value={cmdInput}
                disabled={shellBusy}
                onChange={(e) => setCmdInput(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'ArrowUp' && cmdHistory.length > 0) {
                    e.preventDefault()
                    const ni = Math.min(cmdHistory.length - 1, histIdx + 1)
                    setHistIdx(ni)
                    setCmdInput(cmdHistory[ni])
                  } else if (e.key === 'ArrowDown') {
                    e.preventDefault()
                    const ni = histIdx - 1
                    setHistIdx(ni)
                    setCmdInput(ni >= 0 ? cmdHistory[ni] : '')
                  }
                }}
                placeholder="输入 shell 命令后按回车..."
                style={{ fontFamily: 'monospace', fontSize: 13 }}
                autoFocus
              />
              <button type="submit" className="btn btn-sm btn-primary" disabled={shellBusy || !cmdInput.trim()}>
                {shellBusy ? '执行中...' : '执行'}
              </button>
            </form>
          </div>
        )}

        {tab === 'files' && (
          <div style={{ flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column', gap: 8 }}>
            <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap', alignItems: 'center' }}>
              {QUICK_PATHS.map((q) => (
                <button key={q.path} className={`btn btn-sm ${fsPath === q.path ? 'btn-primary' : ''}`} onClick={() => loadDir(q.path)}>
                  {q.label}
                </button>
              ))}
            </div>
            <div className="row" style={{ gap: 8, alignItems: 'center', flexWrap: 'wrap' }}>
              <button className="btn btn-sm" disabled={fsLoading || fsPath === '/'} onClick={() => loadDir(fsParent)}>↑ 上级</button>
              <input
                value={fsPath}
                onChange={(e) => setFsPath(e.target.value)}
                onKeyDown={(e) => { if (e.key === 'Enter') loadDir(fsPath) }}
                style={{ flex: 1, minWidth: 180, fontFamily: 'monospace', fontSize: 12.5, padding: '6px 10px' }}
              />
              <button className="btn btn-sm" disabled={fsLoading} onClick={() => loadDir(fsPath)}>
                {fsLoading ? '加载中...' : '刷新'}
              </button>
              <button className="btn btn-sm" disabled={!!fsBusy} onClick={onMkdir}>新建目录</button>
              <button className="btn btn-sm btn-primary" disabled={!!fsBusy} onClick={() => uploadInputRef.current?.click()}>
                上传文件
              </button>
              <input ref={uploadInputRef} type="file" style={{ display: 'none' }} onChange={onUploadFile} />
            </div>

            {fsBusy && <div style={{ fontSize: 12, color: 'var(--accent)' }}>{fsBusy}</div>}
            {fsErr && <div className="err-text" style={{ margin: 0 }}>{fsErr}</div>}

            {editFile ? (
              <div style={{ flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column', gap: 8 }}>
                <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center' }}>
                  <code style={{ fontSize: 12.5 }}>{editFile.path}</code>
                  <div style={{ display: 'flex', gap: 6 }}>
                    <button className="btn btn-sm" onClick={() => setEditFile(null)}>返回列表</button>
                    {!editFile.truncated && (
                      <button className="btn btn-sm btn-primary" disabled={!!fsBusy} onClick={saveTextFile}>
                        {fsBusy ? '保存中...' : '保存'}
                      </button>
                    )}
                  </div>
                </div>
                {editFile.truncated && (
                  <div style={{ fontSize: 12, color: 'var(--amber-fg)' }}>文件超过 512 KB，仅预览前 512 KB（只读）。</div>
                )}
                <textarea
                  value={editFile.content}
                  readOnly={editFile.truncated}
                  onChange={(e) => setEditFile({ ...editFile, content: e.target.value })}
                  style={{ flex: 1, fontFamily: 'monospace', fontSize: 12.5, lineHeight: 1.5, resize: 'none' }}
                />
              </div>
            ) : (
              <div style={{ flex: 1, minHeight: 0, overflow: 'auto', border: '1px solid var(--border)', borderRadius: 10 }}>
                {fsLoading ? (
                  <div style={{ padding: 20, textAlign: 'center', color: 'var(--muted)', fontSize: 13 }}>正在读取目录...</div>
                ) : fsItems.length === 0 ? (
                  <div style={{ padding: 20, textAlign: 'center', color: 'var(--muted)', fontSize: 13 }}>目录为空</div>
                ) : (
                  fsItems.map((it) => (
                    <div className="file-row" key={it.path} style={{ padding: '8px 12px', margin: 0, borderRadius: 0, border: 'none', borderBottom: '1px solid var(--border-subtle)' }}>
                      <div className="file-info" style={{ cursor: 'pointer' }} onClick={() => (it.is_dir ? loadDir(it.path) : openTextFile(it.path))}>
                        <div className="file-name" style={{ fontSize: 13 }}>
                          {it.is_dir ? '📁 ' : '📄 '}
                          <span>{it.name}</span>
                        </div>
                        <div className="file-sub">
                          <span>{it.is_dir ? '目录' : fmtBytes(it.size)}</span>
                          <span>{it.mod_time}</span>
                        </div>
                      </div>
                      <div className="file-actions" style={{ display: 'flex', gap: 6 }}>
                        {it.is_dir ? (
                          <button className="btn btn-sm" onClick={() => loadDir(it.path)}>打开</button>
                        ) : (
                          <>
                            <button className="btn btn-sm" onClick={() => openTextFile(it.path)}>预览/编辑</button>
                            <a className="btn btn-sm" href={`${base}/fs/download?path=${encodeURIComponent(it.path)}`} style={{ textDecoration: 'none' }}>下载</a>
                          </>
                        )}
                        <button className="btn btn-sm btn-danger" disabled={!!fsBusy} onClick={() => onDeleteItem(it)}>删除</button>
                      </div>
                    </div>
                  ))
                )}
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  )
}
