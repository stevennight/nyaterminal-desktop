import { useCallback, useEffect, useMemo, useRef, useState, type CSSProperties, type MouseEvent } from 'react'
import { createPortal } from 'react-dom'
import {
  ArrowDownToLine, ArrowLeft, ArrowUpFromLine, Folder, FolderPlus, GripHorizontal, Maximize2,
  Pause, Pencil, Play, RefreshCw, Square, Trash2, X
} from 'lucide-react'
import { api } from './bridge'
import { ContextMenu, type ContextMenuItem } from './ContextMenu'
import { parentRemotePath, resolveRemotePath, resolveRemotePathInput } from './sftpPaths'
import type { Connection, RemoteEntry, SFTPTransfer } from './types'
import { useVerticalSplit } from './useVerticalSplit'

const PANEL_TRANSFER_STORAGE_KEY = 'nyaterminal.sftpPanelTransferHeight'
const PANEL_REMOTE_PATH_STORAGE_PREFIX = 'nyaterminal.sftpRemotePath:'
const PANEL_FILE_MIN_HEIGHT = 220
const PANEL_TRANSFER_MIN_HEIGHT = 120
const PANEL_SPLITTER_HEIGHT = 10
const PANEL_ROW_HEIGHT = 35
const PANEL_VIRTUAL_THRESHOLD = 80
const PANEL_VIRTUAL_OVERSCAN = 12
const PANEL_POLL_ACTIVE_MS = 700
const PANEL_POLL_IDLE_MS = 2500

type ContextMenuState = {
  x: number
  y: number
  items: ContextMenuItem[]
}

type RenameState = {
  entry: RemoteEntry
  value: string
}

export function SftpPanel({ connection, sessionReady = true, onClose, onOpenWorkspace }: {
  connection: Connection
  sessionReady?: boolean
  onClose: () => void
  onOpenWorkspace: () => void
}) {
  const [remotePath, setRemotePath] = useState('')
  const [remotePathDraft, setRemotePathDraft] = useState('')
  const [entries, setEntries] = useState<RemoteEntry[]>([])
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [selected, setSelected] = useState<RemoteEntry>()
  const [transfers, setTransfers] = useState<SFTPTransfer[]>([])
  const [contextMenu, setContextMenu] = useState<ContextMenuState>()
  const [renaming, setRenaming] = useState<RenameState>()
  const [scrollTop, setScrollTop] = useState(0)
  const [viewportHeight, setViewportHeight] = useState(420)
  const fileListRef = useRef<HTMLDivElement | null>(null)
  const requestSeqRef = useRef(0)
  const mountedRef = useRef(true)
  const hasLoadedOnceRef = useRef(false)
  const refreshTransfersRef = useRef<() => void>(() => undefined)
  const {
    containerRef: panelBodyRef,
    height: transferHeight,
    beginResize: beginTransferResize,
  } = useVerticalSplit({
    storageKey: PANEL_TRANSFER_STORAGE_KEY,
    initialHeight: 150,
    minHeight: PANEL_TRANSFER_MIN_HEIGHT,
  })
  const storageKey = `${PANEL_REMOTE_PATH_STORAGE_PREFIX}${connection.id}`

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  useEffect(() => {
    const node = fileListRef.current
    if (!node || typeof ResizeObserver === 'undefined') return
    const syncHeight = () => {
      if (node.clientHeight > 0) setViewportHeight(node.clientHeight)
    }
    syncHeight()
    const observer = new ResizeObserver(syncHeight)
    observer.observe(node)
    return () => observer.disconnect()
  }, [])

  const load = useCallback(async (next = remotePath) => {
    const seq = ++requestSeqRef.current
    setBusy(true)
    setError('')
    try {
      const resolved = next.trim() || '.'
      const listed = await api.ListRemote(connection.id, resolved)
      if (!mountedRef.current || seq !== requestSeqRef.current) {
        return false
      }
      const displayPath = inferCanonicalRemotePath(resolved, listed)
      hasLoadedOnceRef.current = true
      setEntries(listed)
      setRemotePath(displayPath)
      setRemotePathDraft(displayPath)
      setSelected(undefined)
      setContextMenu(undefined)
      setRenaming(undefined)
      setScrollTop(0)
      if (fileListRef.current) fileListRef.current.scrollTop = 0
      try {
        window.localStorage.setItem(storageKey, displayPath)
      } catch {
        // Ignore storage quota failures.
      }
      return true
    } catch (value) {
      if (mountedRef.current && seq === requestSeqRef.current) {
        setError(String(value))
      }
      return false
    } finally {
      if (mountedRef.current && seq === requestSeqRef.current) {
        setBusy(false)
      }
    }
  }, [connection.id, remotePath, storageKey])

  const initializeDirectory = useCallback(async (isCancelled: () => boolean) => {
    let stored = ''
    try {
      stored = window.localStorage.getItem(storageKey)?.trim() ?? ''
    } catch {
      stored = ''
    }
    if (stored) {
      if (isCancelled()) return
      const loaded = await load(stored)
      if (loaded || isCancelled()) {
        return
      }
    }
    try {
      const workingDirectory = await api.GetRemoteWorkingDirectory(connection.id)
      if (isCancelled()) return
      const loaded = await load(workingDirectory || '.')
      if (loaded) return
    } catch {
      if (!isCancelled()) await load('.')
    }
  }, [connection.id, load, storageKey])

  useEffect(() => {
    let cancelled = false
    hasLoadedOnceRef.current = false
    void initializeDirectory(() => cancelled)
    return () => {
      cancelled = true
      requestSeqRef.current++
    }
  }, [connection.id])

  useEffect(() => {
    if (!sessionReady || hasLoadedOnceRef.current) return
    let cancelled = false
    void initializeDirectory(() => cancelled)
    return () => {
      cancelled = true
    }
  }, [sessionReady, initializeDirectory])

  useEffect(() => {
    let disposed = false
    let inFlight = false
    let timer = 0
    const schedule = (delayMs: number) => {
      if (disposed) return
      window.clearTimeout(timer)
      timer = window.setTimeout(run, delayMs)
    }
    const run = () => {
      if (disposed || inFlight) return
      inFlight = true
      void api.ListTransfers()
        .then(values => {
          if (disposed) return
          const next = values
            .filter(value => value.connectionId === connection.id)
            .sort((a, b) => b.createdAt.localeCompare(a.createdAt))
          setTransfers(current => areTransfersEqual(current, next) ? current : next)
          const hasActive = next.some(item => item.status === 'queued' || item.status === 'running')
          schedule(hasActive ? PANEL_POLL_ACTIVE_MS : PANEL_POLL_IDLE_MS)
        })
        .catch(value => {
          if (!disposed) {
            setError(String(value))
            schedule(PANEL_POLL_IDLE_MS)
          }
        })
        .finally(() => {
          inFlight = false
        })
    }
    refreshTransfersRef.current = () => {
      window.clearTimeout(timer)
      run()
    }
    const unsubscribeZmodem = window.runtime?.EventsOn?.('zmodem:status', () => {
      refreshTransfersRef.current()
    })
    run()
    return () => {
      disposed = true
      refreshTransfersRef.current = () => undefined
      window.clearTimeout(timer)
      unsubscribeZmodem?.()
    }
  }, [connection.id])

  const panelStyle = useMemo(() => ({
    ['--panel-transfer-height']: `${transferHeight}px`,
    ['--panel-file-min-height']: `${PANEL_FILE_MIN_HEIGHT}px`,
    ['--panel-transfer-min-height']: `${PANEL_TRANSFER_MIN_HEIGHT}px`,
    ['--panel-splitter-height']: `${PANEL_SPLITTER_HEIGHT}px`,
  }) as CSSProperties, [transferHeight])

  const createDirectory = async (basePath = remotePath) => {
    const name = window.prompt('新建远端目录名称')
    if (!name?.trim()) return
    await api.CreateRemoteDirectory(connection.id, resolveRemotePath(basePath, name.trim()))
    await load()
  }
  const openRenameDialog = (entry = selected) => {
    if (!entry) return
    setContextMenu(undefined)
    setRenaming({ entry, value: entry.name })
  }
  const rename = async () => {
    if (!renaming) return
    const name = renaming.value.trim()
    if (!name || name === renaming.entry.name) {
      setRenaming(undefined)
      return
    }
    await api.RenameRemote(
      connection.id,
      renaming.entry.path,
      resolveRemotePath(parentRemotePath(renaming.entry.path), name),
    )
    await load()
  }
  const remove = async (entry = selected) => {
    if (!entry || !window.confirm(`确定删除 ${entry.name}？`)) return
    await api.DeleteRemote(connection.id, entry.path, entry.isDir)
    await load()
  }
  const download = async (entry = selected) => {
    if (!entry) return
    if (entry.isDir) {
      setError('暂不支持直接下载目录，请进入目录后选择文件下载。')
      return
    }
    await api.DownloadFile(connection.id, entry.path, entry.name)
    refreshTransfersRef.current()
  }
  const copyPath = async (entry = selected) => {
    if (!entry) return
    if (!navigator.clipboard?.writeText) {
      setError('当前环境不支持复制到剪贴板。')
      return
    }
    try {
      await navigator.clipboard.writeText(entry.path)
    } catch {
      setError('复制路径失败，请稍后重试。')
    }
  }
  const showEntryContextMenu = (event: MouseEvent<HTMLDivElement>, entry: RemoteEntry) => {
    event.preventDefault()
    setSelected(entry)
    setContextMenu({
      x: event.clientX,
      y: event.clientY,
      items: [
        {
          label: '重命名',
          onSelect: () => openRenameDialog(entry),
        },
        {
          label: '下载',
          disabled: entry.isDir,
          onSelect: () => download(entry),
        },
        {
          label: entry.isDir ? '复制目录路径' : '复制文件路径',
          onSelect: () => copyPath(entry),
        },
        {
          label: entry.isDir ? '新建子目录' : '新建目录',
          onSelect: () => createDirectory(entry.isDir ? entry.path : remotePath),
        },
        {
          label: '删除',
          danger: true,
          onSelect: () => remove(entry),
        },
      ],
    })
  }

  const parentPath = useMemo(() => parentRemotePath(remotePath || '.'), [remotePath])
  const canNavigateParent = Boolean(remotePath) && parentPath !== remotePath

  const virtualWindow = useMemo(() => {
    if (entries.length <= PANEL_VIRTUAL_THRESHOLD) {
      return { items: entries, topSpacer: 0, bottomSpacer: 0 }
    }
    const startIndex = Math.max(0, Math.floor(scrollTop / PANEL_ROW_HEIGHT) - PANEL_VIRTUAL_OVERSCAN)
    const count = Math.ceil(Math.max(viewportHeight, 260) / PANEL_ROW_HEIGHT) + PANEL_VIRTUAL_OVERSCAN * 2
    const endIndex = Math.min(entries.length, startIndex + count)
    return {
      items: entries.slice(startIndex, endIndex),
      topSpacer: startIndex * PANEL_ROW_HEIGHT,
      bottomSpacer: Math.max(0, (entries.length - endIndex) * PANEL_ROW_HEIGHT),
    }
  }, [entries, scrollTop, viewportHeight])

  return (
    <>
    <aside className="sftp-panel" style={panelStyle}>
      <header>
        <strong>SFTP</strong>
        <div className="icon-actions">
          <button title="返回上级" disabled={!canNavigateParent || busy}
            onClick={() => void load(parentPath)}>
            <ArrowLeft size={16} />
          </button>
          <button title="上传文件" onClick={() => void api.UploadFile(connection.id, remotePath || '.')
            .then(() => refreshTransfersRef.current())
            .catch(value => setError(String(value)))}>
            <ArrowUpFromLine size={16} />
          </button>
          <button title="新建目录" onClick={() => void createDirectory().catch(value => setError(String(value)))}>
            <FolderPlus size={16} />
          </button>
          <button title="重命名" disabled={!selected}
            onClick={() => openRenameDialog()}>
            <Pencil size={15} />
          </button>
          <button title="删除" disabled={!selected}
            onClick={() => void remove().catch(value => setError(String(value)))}>
            <Trash2 size={15} />
          </button>
          <button title="打开双栏 SFTP" onClick={onOpenWorkspace}><Maximize2 size={16} /></button>
          <button title="刷新" disabled={busy} onClick={() => void load()}><RefreshCw size={16} /></button>
          <button title="关闭" onClick={onClose}><X size={16} /></button>
        </div>
      </header>
      <input className="path-input" value={remotePathDraft}
        spellCheck={false}
        autoComplete="off"
        onChange={event => setRemotePathDraft(event.target.value)}
        onKeyDown={event => {
          if (event.key === 'Enter') {
            void load(resolveRemotePathInput(remotePath || '.', remotePathDraft))
          }
        }} />
      {error && <div className="inline-error">{error}</div>}
      <div className="panel-main" ref={panelBodyRef}>
        <div
          className="file-list"
          ref={fileListRef}
          onScroll={event => setScrollTop(event.currentTarget.scrollTop)}
          onClick={event => {
            if (event.target === event.currentTarget) {
              setSelected(undefined)
              setContextMenu(undefined)
            }
          }}>
          {busy && <div className="empty">正在读取目录…</div>}
          {!busy && !entries.length && !error && <div className="empty">当前目录为空</div>}
          {!busy && virtualWindow.topSpacer > 0 && (
            <div style={{ height: virtualWindow.topSpacer, flexShrink: 0 }} aria-hidden="true" />
          )}
          {!busy && virtualWindow.items.map(entry => (
            <div className={`file-row ${selected?.path === entry.path ? 'selected' : ''}`} key={entry.path}
              onClick={() => {
                setSelected(entry)
                setContextMenu(undefined)
              }}
              onContextMenu={event => showEntryContextMenu(event, entry)}
              onDoubleClick={() => !busy && entry.isDir && void load(entry.path)}>
              {entry.isDir ? <Folder size={16} /> : <span className="file-dot" />}
              <span className="file-name">{entry.name}</span>
              <span className="file-size">{entry.isDir ? '' : formatSize(entry.size)}</span>
              {!entry.isDir && (
                <button title="下载" onClick={event => {
                  event.stopPropagation()
                  setSelected(entry)
                  void download(entry).catch(value => setError(String(value)))
                }}>
                  <ArrowDownToLine size={14} />
                </button>
              )}
            </div>
          ))}
          {!busy && virtualWindow.bottomSpacer > 0 && (
            <div style={{ height: virtualWindow.bottomSpacer, flexShrink: 0 }} aria-hidden="true" />
          )}
        </div>
        <div
          className="panel-splitter"
          role="separator"
          aria-orientation="horizontal"
          aria-label="调整文件列表和传输队列高度"
          onPointerDown={beginTransferResize}
        >
          <GripHorizontal size={15} />
        </div>
        <div className="panel-transfer-queue">
          <strong>传输队列</strong>
          {!transfers.length && <span>暂无任务</span>}
          {!!transfers.length && <div className="panel-transfer-list">
            {transfers.map(item => {
              const zmodemSessionId = item.mode === 'zmodem' ? item.sessionId : undefined
              return <div key={item.id} className={`panel-transfer ${item.status}`}>
          <i>{item.direction === 'upload' ? '↑' : '↓'}</i>
          <span className="transfer-mode">{transferModeLabel(item.mode)}</span>
          <span className="panel-transfer-details" title={item.name}>{item.name}</span>
          <small>{transferStatus(item)}</small>
          <div>
            {item.mode === 'sftp' && (item.status === 'running' || item.status === 'queued') &&
              <button title="暂停" onClick={() => void api.PauseSFTPTransfer(item.id).then(() => refreshTransfersRef.current())}>
                <Pause size={12} />
              </button>}
            {item.mode === 'sftp' && (item.status === 'paused' || item.status === 'failed') &&
              <button title="继续" onClick={() => void api.ResumeSFTPTransfer(item.id).then(() => refreshTransfersRef.current())}>
                <Play size={12} />
              </button>}
            {item.mode === 'sftp' && !['completed', 'cancelled'].includes(item.status) &&
              <button title="取消" onClick={() => void api.CancelSFTPTransfer(item.id).then(() => refreshTransfersRef.current())}>
                <Square size={11} />
              </button>}
            {zmodemSessionId &&
              !['completed', 'cancelled', 'failed'].includes(item.status) &&
              <button title="取消" onClick={() => void api.CancelZmodem(zmodemSessionId!).then(() => refreshTransfersRef.current())}>
                <Square size={11} />
              </button>}
          </div>
          </div>
            })}
          </div>}
        </div>
      </div>
    </aside>
    {contextMenu && <ContextMenu
      x={contextMenu.x}
      y={contextMenu.y}
      items={contextMenu.items}
      onClose={() => setContextMenu(undefined)}
    />}
    {renaming && <RenameDialog
      value={renaming.value}
      entry={renaming.entry}
      onChange={value => setRenaming(current => current ? { ...current, value } : current)}
      onClose={() => setRenaming(undefined)}
      onSave={() => void rename().catch(value => setError(String(value)))}
    />}
    </>
  )
}

function RenameDialog({ value, entry, onChange, onClose, onSave }: {
  value: string
  entry: RemoteEntry
  onChange: (value: string) => void
  onClose: () => void
  onSave: () => void
}) {
  const target = modalPortalTarget()
  if (!target) return null
  return createPortal(
    <div className="modal-backdrop" onMouseDown={event => event.target === event.currentTarget && onClose()}>
      <section className="modal" style={{ width: '420px' }}>
        <header><h2>重命名{entry.isDir ? '目录' : '文件'}</h2><button onClick={onClose}><X size={18} /></button></header>
        <div className="modal-body">
          <div className="form-grid rename-tab-form">
            <label className="full">名称
              <input
                autoFocus
                value={value}
                onChange={event => onChange(event.target.value)}
                onKeyDown={event => {
                  if (event.key === 'Enter') onSave()
                }}
              />
            </label>
            <small className="hint full">当前路径：{entry.path}</small>
          </div>
        </div>
        <footer className="modal-actions">
          <button onClick={onClose}>取消</button>
          <button className="primary" onClick={onSave}>保存</button>
        </footer>
      </section>
    </div>,
    target,
  )
}

function transferStatus(item: SFTPTransfer) {
  if (item.status === 'failed') return item.error || '失败'
  const progress = item.totalBytes > 0
    ? `${Math.floor(item.bytesDone * 100 / item.totalBytes)}%`
    : formatSize(item.bytesDone)
  const labels: Record<SFTPTransfer['status'], string> = {
    queued: '等待中', running: '传输中', paused: '已暂停',
    completed: '已完成', failed: '失败', cancelled: '已取消'
  }
  return `${labels[item.status]} · ${progress}`
}

function transferModeLabel(value: SFTPTransfer['mode']) {
  return value === 'zmodem' ? 'ZMODEM' : 'SFTP'
}

function modalPortalTarget() {
  if (typeof document === 'undefined') return null
  return document.querySelector('.app-shell') ?? document.body
}

function formatSize(value: number) {
  if (value < 1024) return `${value} B`
  if (value < 1024 ** 2) return `${(value / 1024).toFixed(1)} KB`
  if (value < 1024 ** 3) return `${(value / 1024 ** 2).toFixed(1)} MB`
  return `${(value / 1024 ** 3).toFixed(1)} GB`
}

function inferCanonicalRemotePath(requested: string, entries: RemoteEntry[]) {
  if (entries.length > 0 && (requested === '.' || requested === '~' || requested.startsWith('~/'))) {
    const inferred = parentRemotePath(entries[0].path)
    if (inferred && inferred !== '.') return inferred
  }
  return requested
}

function areTransfersEqual(left: SFTPTransfer[], right: SFTPTransfer[]) {
  if (left.length !== right.length) return false
  for (let index = 0; index < left.length; index++) {
    const a = left[index]
    const b = right[index]
    if (
      a.id !== b.id ||
      a.status !== b.status ||
      a.bytesDone !== b.bytesDone ||
      a.totalBytes !== b.totalBytes ||
      a.error !== b.error ||
      a.name !== b.name ||
      a.direction !== b.direction ||
      a.mode !== b.mode
    ) {
      return false
    }
  }
  return true
}
