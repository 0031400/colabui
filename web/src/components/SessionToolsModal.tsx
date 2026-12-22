import React, { useCallback, useEffect, useRef, useState } from 'react'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'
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

// Strip real ANSI escapes and bare "[32m"/"[0m" codes + normalize tqdm \r overwrites
function cleanAnsi(raw: string): string {
  if (!raw) return ''
  return raw
    .replace(/\r\n/g, '\n')
    .split('\n')
    .map((line) => {
      const idx = line.lastIndexOf('\r')
      if (idx >= 0) line = line.slice(idx + 1)
      return line
        .replace(/\x1b\[[0-9;?]*[ -/]*[@-~]/g, '')
        .replace(/\x1b\][^\x07]*\x07/g, '')
        .replace(/\[[0-9]{1,3}(?:;[0-9]{1,3})*m/g, '')
    })
    .join('\n')
}

function colorizeLogLine(line: string, key: string | number) {
  let color = 'inherit'
  if (line.includes('[ERROR]') || line.includes('Traceback') || line.includes('Exception')) {
    color = '#fca5a5'
  } else if (line.includes('[WARNING]') || line.includes('WARNING')) {
    color = '#fcd34d'
  } else if (line.includes('[INFO]')) {
    color = '#86efac'
  }
  return <div key={key} style={{ color }}>{line || '\u00A0'}</div>
}

export default function SessionToolsModal({ session, onClose }) {
  const { account, sid, initialTab = 'logs' } = session || {}
  const [tab, setTab] = useState(initialTab)

  // Logs state
  const [logSource, setLogSource] = useState('all')
  const [liveRefresh, setLiveRefresh] = useState(true)
  const [autoScroll, setAutoScroll] = useState(true)
  const [serverLogs, setServerLogs] = useState([])
  const [remoteLogText, setRemoteLogText] = useState('')
  const [logLoading, setLogLoading] = useState(false)
  const [logErr, setLogErr] = useState('')
  const [logWsStatus, setLogWsStatus] = useState<'idle' | 'connecting' | 'connected' | 'closed'>('idle')
  const logBoxRef = useRef<HTMLDivElement | null>(null)

  // Interactive PTY WebShell state
  const termWrapRef = useRef<HTMLDivElement | null>(null)
  const termRef = useRef<Terminal | null>(null)
  const wsRef = useRef<WebSocket | null>(null)
  const fitRef = useRef<FitAddon | null>(null)
  const [ptyStatus, setPtyStatus] = useState<'idle' | 'connecting' | 'connected' | 'closed'>('idle')
  const [ptyNonce, setPtyNonce] = useState(0)

  // File Manager state
  const [fsPath, setFsPath] = useState('/content')
  const [fsParent, setFsParent] = useState('/')
  const [fsItems, setFsItems] = useState([])
  const [fsLoading, setFsLoading] = useState(false)
  const [fsErr, setFsErr] = useState('')
  const [fsBusy, setFsBusy] = useState('')
  const [editFile, setEditFile] = useState(null)
  const uploadInputRef = useRef<HTMLInputElement | null>(null)

  const base = `/api/accounts/${encodeURIComponent(account)}/sessions/${encodeURIComponent(sid)}`

  const fetchLogs = useCallback(async (quiet = false) => {
    if (!account || !sid) return
    if (!quiet) setLogLoading(true)
    setLogErr('')
    try {
      const res = await api(`${base}/logs?source=${encodeURIComponent(logSource)}&limit=300`)
      setServerLogs(Array.isArray(res?.entries) ? res.entries : [])
      setRemoteLogText(typeof res?.remote_content === 'string' ? cleanAnsi(res.remote_content) : '')
    } catch (err) {
      setLogErr(err.message)
    } finally {
      if (!quiet) setLogLoading(false)
    }
  }, [account, sid, base, logSource])

  useEffect(() => {
    if (tab !== 'logs') return
    if (!liveRefresh) {
      setLogWsStatus('idle')
      fetchLogs(false)
      return
    }
    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
    const wsUrl = `${proto}//${window.location.host}${base}/logs/ws?source=${encodeURIComponent(logSource)}`
    setLogWsStatus('connecting')
    setLogErr('')
    const ws = new WebSocket(wsUrl)
    ws.onopen = () => setLogWsStatus('connected')
    ws.onmessage = (ev) => {
      try {
        const msg = JSON.parse(String(ev.data))
        if (msg.type === 'init') {
          setServerLogs(Array.isArray(msg.entries) ? msg.entries : [])
        } else if (msg.type === 'entry' && msg.entry) {
          setServerLogs((prev) => [...prev.slice(-999), msg.entry])
        } else if (msg.type === 'remote_init') {
          const lines = Array.isArray(msg.lines) ? msg.lines.map(cleanAnsi) : []
          setRemoteLogText(lines.join('\n'))
        } else if (msg.type === 'remote_append') {
          const add = Array.isArray(msg.lines) ? msg.lines.map(cleanAnsi) : []
          if (add.length > 0) {
            setRemoteLogText((prev) => {
              const combined = prev ? `${prev}\n${add.join('\n')}` : add.join('\n')
              const arr = combined.split('\n')
              return arr.length > 1000 ? arr.slice(arr.length - 1000).join('\n') : combined
            })
          }
        }
      } catch {}
    }
    ws.onerror = () => setLogWsStatus('closed')
    ws.onclose = () => setLogWsStatus('closed')
    return () => {
      try { ws.close() } catch {}
    }
  }, [tab, liveRefresh, logSource, base, fetchLogs])

  useEffect(() => {
    if (tab === 'logs' && autoScroll && logBoxRef.current) {
      logBoxRef.current.scrollTop = logBoxRef.current.scrollHeight
    }
  }, [tab, autoScroll, serverLogs, remoteLogText])

  // Real interactive xterm.js PTY WebSocket lifecycle
  useEffect(() => {
    if (tab !== 'shell' || !termWrapRef.current) return

    const term = new Terminal({
      cursorBlink: true,
      fontSize: 13,
      fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace',
      theme: {
        background: '#141414',
        foreground: '#e5e7eb',
        cursor: '#4ade80',
      },
      convertEol: false,
      scrollback: 5000,
    })
    const fitAddon = new FitAddon()
    term.loadAddon(fitAddon)
    term.open(termWrapRef.current)
    fitAddon.fit()
    term.focus()

    termRef.current = term
    fitRef.current = fitAddon

    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
    const wsUrl = `${proto}//${window.location.host}${base}/shell/ws?cols=${term.cols}&rows=${term.rows}`
    setPtyStatus('connecting')
    term.writeln(`\x1b[90m正在连接 ${account}/${sid} 交互式终端...\x1b[0m`)

    const ws = new WebSocket(wsUrl)
    ws.binaryType = 'arraybuffer'
    wsRef.current = ws

    ws.onopen = () => {
      setPtyStatus('connected')
      term.focus()
    }
    ws.onmessage = (ev) => {
      if (ev.data instanceof ArrayBuffer) {
        term.write(new Uint8Array(ev.data))
      } else {
        term.write(String(ev.data))
      }
    }
    ws.onerror = () => {
      setPtyStatus('closed')
      term.writeln('\r\n\x1b[31m[WebSocket 连接出错]\x1b[0m')
    }
    ws.onclose = () => {
      setPtyStatus('closed')
      term.writeln('\r\n\x1b[90m[终端连接已关闭]\x1b[0m')
    }

    const onDataDisp = term.onData((data) => {
      if (ws.readyState === WebSocket.OPEN) {
        ws.send(data)
      }
    })
    const onResize = () => {
      try {
        fitAddon.fit()
        if (ws.readyState === WebSocket.OPEN) {
          ws.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }))
        }
      } catch {}
    }
    window.addEventListener('resize', onResize)
    const ro = new ResizeObserver(onResize)
    ro.observe(termWrapRef.current)

    return () => {
      window.removeEventListener('resize', onResize)
      ro.disconnect()
      onDataDisp.dispose()
      try { ws.close() } catch {}
      term.dispose()
      termRef.current = null
      wsRef.current = null
      fitRef.current = null
    }
  }, [tab, ptyNonce, account, sid, base])

  async function onClearLogs() {
    if (!confirm('确认清空该会话的服务端日志记录？')) return
    try {
      await api(`${base}/logs`, { method: 'DELETE' })
      setServerLogs([])
    } catch (err) {
      setLogErr(err.message)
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

  const remoteLines = remoteLogText ? remoteLogText.split('\n') : []

  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div
        className="modal"
        style={{ width: 'min(1080px, 96vw)', maxWidth: 1080, height: 'min(84vh, 800px)', display: 'flex', flexDirection: 'column', gap: 12 }}
        onClick={(e) => e.stopPropagation()}
      >
        <div className="modal-head">
          <div className="toolbar" style={{ gap: 12 }}>
            <h3 style={{ margin: 0, fontSize: 15 }}><code>{account}/{sid}</code></h3>
            <div className="seg-group">
              <button className={`seg-btn ${tab === 'logs' ? 'active' : ''}`} onClick={() => setTab('logs')}>日志</button>
              <button className={`seg-btn ${tab === 'shell' ? 'active' : ''}`} onClick={() => setTab('shell')}>WebShell</button>
              <button className={`seg-btn ${tab === 'files' ? 'active' : ''}`} onClick={() => setTab('files')}>文件管理</button>
            </div>
          </div>
          <button className="btn btn-sm btn-ghost" onClick={onClose}>关闭</button>
        </div>

        {tab === 'logs' && (
          <div style={{ flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column', gap: 10 }}>
            <div className="flex-between">
              <div className="seg-group">
                {[
                  { k: 'all', label: '全部' },
                  { k: 'comfyui', label: 'ComfyUI' },
                  { k: 'whisper', label: 'Whisper' },
                  { k: 'agent', label: 'Agent' },
                  { k: 'server', label: '服务端' },
                ].map((s) => (
                  <button
                    key={s.k}
                    className={`seg-btn ${logSource === s.k ? 'active' : ''}`}
                    onClick={() => setLogSource(s.k)}
                  >
                    {s.label}
                  </button>
                ))}
              </div>
              <div className="toolbar">
                {liveRefresh && (
                  <span className={`badge ${logWsStatus === 'connected' ? 'badge-green' : logWsStatus === 'connecting' ? 'badge-amber' : ''}`}>
                    {logWsStatus === 'connected' ? 'WS 实时推送' : logWsStatus === 'connecting' ? 'WS 连接中...' : 'WS 已断开'}
                  </span>
                )}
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
              {(logSource === 'all' || logSource === 'server' || logSource === 'whisper' || logSource === 'comfyui') && (
                serverLogs.length === 0 ? (
                  logSource === 'comfyui' ? null : (
                    <div style={{ color: '#94a3b8' }}>
                      {logSource === 'whisper' ? '暂无 Whisper 日志' : '暂无服务端会话日志'}
                    </div>
                  )
                ) : (
                  serverLogs.map((e, i) => (
                    <div key={`s-${i}`}>
                      <span style={{ color: '#94a3b8' }}>{e.ts}</span>{' '}
                      <span style={{ color: '#60a5fa' }}>[{e.source}]</span>{' '}
                      <span>{e.line}</span>
                    </div>
                  ))
                )
              )}
              {(logSource === 'comfyui' || logSource === 'agent') && (
                remoteLines.length > 0 ? (
                  <>
                    {logSource === 'comfyui' && serverLogs.length > 0 && (
                      <div style={{ color: '#fbbf24', marginTop: 12, marginBottom: 4 }}>--- ComfyUI 运行日志 (/tmp/comfyui.log) ---</div>
                    )}
                    {remoteLines.map((ln, i) => colorizeLogLine(ln, `r-${i}`))}
                  </>
                ) : (
                  logSource === 'comfyui' && serverLogs.length > 0
                    ? null
                    : <div style={{ color: '#94a3b8' }}>日志文件为空或暂不存在</div>
                )
              )}
              {logSource === 'all' && remoteLines.length > 0 && (
                <>
                  <div style={{ color: '#fbbf24', marginTop: 12, marginBottom: 4 }}>--- ComfyUI 最近日志 (/tmp/comfyui.log) ---</div>
                  {remoteLines.map((ln, i) => colorizeLogLine(ln, `ar-${i}`))}
                </>
              )}
            </div>
          </div>
        )}

        {tab === 'shell' && (
          <div style={{ flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column', gap: 8 }}>
            <div className="flex-between">
              <div className="toolbar" style={{ fontSize: 12, color: 'var(--muted)' }}>
                <span className={`badge ${ptyStatus === 'connected' ? 'badge-green' : ptyStatus === 'connecting' ? 'badge-amber' : ''}`}>
                  {ptyStatus === 'connected' ? '交互式 PTY 已连接' : ptyStatus === 'connecting' ? '连接中...' : '已断开'}
                </span>
                <span>支持 vim / top / htop / Ctrl+C / Tab 补全 / 方向键</span>
              </div>
              <button className="btn btn-sm" onClick={() => setPtyNonce((n) => n + 1)}>
                重新连接
              </button>
            </div>
            <div
              ref={termWrapRef}
              onClick={() => termRef.current?.focus()}
              style={{
                flex: 1,
                minHeight: 0,
                background: '#141414',
                borderRadius: 10,
                padding: 8,
                overflow: 'hidden',
              }}
            />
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
            <div className="toolbar">
              <button className="btn btn-sm" disabled={fsLoading || fsPath === '/'} onClick={() => loadDir(fsParent)}>↑ 上级</button>
              <input
                value={fsPath}
                onChange={(e) => setFsPath(e.target.value)}
                onKeyDown={(e) => { if (e.key === 'Enter') loadDir(fsPath) }}
                style={{ flex: 1, minWidth: 180, height: 29, fontFamily: 'monospace', fontSize: 12.5, padding: '0 10px', borderRadius: 8 }}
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
