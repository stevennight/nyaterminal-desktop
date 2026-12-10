import { Receiver, ReceiverEvent, Sender, SenderEvent } from 'zmodem2'
import { api } from './bridge'

type Callbacks = {
  toTerminal: (data: Uint8Array) => void
  send: (data: Uint8Array) => void
  waitForSendBuffer?: () => Promise<void>
  onStatus: (message: string) => void
  onActive?: (active: boolean) => void
  onTransferActivity?: () => void
}

const decoder = new TextDecoder('latin1')
const encoder = new TextEncoder()
const receiveHeaderPrefix = encoder.encode('**\x18B00')
const sendHeaderPrefix = encoder.encode('**\x18B01')
const fileSelectionCancelDelayMs = 150
const progressStatusIntervalMs = 250
const zmodemYieldEveryBytes = 512 * 1024
const receiveWriteBatchBytes = 512 * 1024
const zmodemCancelSuppressMs = 400
const zmodemCancelMaxSuppressMs = 1500
const terminalRestorePatterns = [
  encoder.encode('\x1b[?1049l'),
  encoder.encode('\x1b[?1047l'),
  encoder.encode('\x1b[?47l'),
  encoder.encode('\x1b[?25h'),
]

// zmodem2 deliberately exposes protocol state machines rather than terminal
// detection. This adapter keeps the protocol isolated from the terminal and
// only switches modes after a valid hex ZMODEM header prefix is observed.
export class ZmodemAdapter {
  private receiver?: Receiver
  private sender?: Sender
  private detector = new ZmodemHeaderDetector()
  private receiveName = ''
  private receiveHandle = ''
  private receiveSize = 0
  private receivedBytes = 0
  private receiveQueue = Promise.resolve()
  private receiveBatch: Uint8Array[] = []
  private receiveBatchBytes = 0
  private receiveGeneration = 0
  private receiveWarnings: string[] = []
  private receiverFlush = Promise.resolve()
  private receiverInput = new Uint8Array()
  private senderInput = new Uint8Array()
  private protocolDiscardUntil = 0
  private protocolDiscardCap = 0
  private sendFiles: File[] = []
  private sendIndex = 0
  private selectingFile = false
  private senderFlush = Promise.resolve()
  private lastStatusAt = 0

  constructor(private callbacks: Callbacks) {}

  consume(data: Uint8Array) {
    if (this.shouldDiscardProtocolInput()) {
      const restore = extractTerminalRestoreBytes(data)
      if (restore.length) this.callbacks.toTerminal(restore)
      if (data.includes(0x18) && Date.now() < this.protocolDiscardCap) {
        this.protocolDiscardUntil = Math.min(this.protocolDiscardCap, Date.now() + zmodemCancelSuppressMs)
      }
      this.callbacks.onTransferActivity?.()
      return
    }
    if (this.receiver) {
      this.consumeReceiver(data)
      return
    }
    if (this.sender) {
      this.consumeSender(data)
      return
    }
    const detection = this.detector.consume(data)
    if (detection.terminal.length) this.callbacks.toTerminal(detection.terminal)
    if (!detection.mode || !detection.protocol) {
      return
    }
    const protocolData = detection.protocol
    if (detection.mode === 'receive') {
      this.protocolDiscardUntil = 0
      this.receiveWarnings = []
      this.setStatus('检测到远端 sz，正在接收文件')
      this.callbacks.onActive?.(true)
      this.receiver = new Receiver()
      this.consumeReceiver(protocolData)
    } else {
      this.protocolDiscardUntil = 0
      this.selectFiles(protocolData)
    }
  }

  private consumeReceiver(data: Uint8Array) {
    if (!this.receiver) return
    this.receiverInput = concatBytes(this.receiverInput, data)
    this.receiverFlush = this.receiverFlush
      .then(() => this.flushReceiverInput())
      .catch(error => this.failReceive(error))
  }

  private async flushReceiverInput() {
    let bytesSinceYield = 0
    while (this.receiver && this.receiverInput.length) {
      const receiver = this.receiver
      const consumed = receiver.feedIncoming(this.receiverInput)
      if (consumed > 0) {
        this.receiverInput = this.receiverInput.slice(consumed)
        bytesSinceYield += consumed
      }
      const progressed = await this.flushReceiverState()
      if (consumed === 0 && !progressed) break
      bytesSinceYield = await this.maybeYieldReceiver(bytesSinceYield)
    }
    await this.flushReceiverState()
  }

  private async flushReceiverState() {
    const receiver = this.receiver
    if (!receiver) return false
    let progress = false
    while (true) {
      let localProgress = false
      let outgoing = receiver.drainOutgoing()
      while (outgoing.length) {
        progress = true
        localProgress = true
        this.callbacks.send(outgoing)
        this.callbacks.onTransferActivity?.()
        outgoing = receiver.drainOutgoing()
      }
      for (let event = receiver.pollEvent(); event; event = receiver.pollEvent()) {
        progress = true
        localProgress = true
        if (event === ReceiverEvent.FileStart) {
          this.receiveName = safeFilename(decodeProtocolFilename(receiver.getFileName()))
          this.receiveSize = receiver.getFileSize()
          this.receivedBytes = 0
          this.receiveGeneration++
          this.receiveQueue = Promise.resolve()
          this.receiveBatch = []
          this.receiveBatchBytes = 0
          this.receiveHandle = await api.BeginZmodemReceive(this.receiveName, this.receiveSize)
          if (!this.receiveHandle) throw new Error('已取消 ZMODEM 接收')
        } else if (event === ReceiverEvent.FileComplete) {
          const generation = this.receiveGeneration
          await this.flushReceiveBatch()
          await this.receiveQueue
          if (this.receiver !== receiver || this.receiveGeneration !== generation || !this.receiveHandle) {
            return progress
          }
          if (this.receiveHandle) await api.FinishZmodemReceive(this.receiveHandle)
          this.receiveHandle = ''
          const warning = zmodemReceiveSizeWarning(
            this.receiveName, this.receiveSize, this.receivedBytes
          )
          if (warning) this.receiveWarnings.push(warning)
          this.setStatus(zmodemReceiveCompleteMessage(this.receiveName, warning))
        } else if (event === ReceiverEvent.SessionComplete) {
          let finalOut = receiver.drainOutgoing()
          while (finalOut.length) {
            this.callbacks.send(finalOut)
            this.callbacks.onTransferActivity?.()
            finalOut = receiver.drainOutgoing()
          }
          const trailing = trimHexTrailerAndOO(this.receiverInput)
          this.receiverInput = new Uint8Array()
          this.receiver = undefined
          this.callbacks.onActive?.(false)
          const warning = this.receiveWarnings.length
            ? `（警告：${this.receiveWarnings.join('；')}）`
            : ''
          this.setStatus(`ZMODEM 接收完成${warning}`)
          this.receiveWarnings = []
          if (trailing.length) this.consume(trailing)
          return progress
        }
      }
      for (let fileData = receiver.drainFile(); fileData.length; fileData = receiver.drainFile()) {
        progress = true
        localProgress = true
        this.queueReceiveData(fileData)
        if (this.receiveBatchBytes >= receiveWriteBatchBytes) await this.flushReceiveBatch()
      }
      outgoing = receiver.drainOutgoing()
      while (outgoing.length) {
        progress = true
        localProgress = true
        this.callbacks.send(outgoing)
        this.callbacks.onTransferActivity?.()
        outgoing = receiver.drainOutgoing()
      }
      if (!this.receiver || !localProgress) break
    }
    return progress
  }

  private queueReceiveData(data: Uint8Array) {
    if (!data.length || !this.receiveHandle) return
    const chunk = data.slice()
    this.receivedBytes += chunk.length
    this.receiveBatch.push(chunk)
    this.receiveBatchBytes += chunk.length
    this.setProgressStatus(
      `正在接收 ${this.receiveName} · ${formatProgress(this.receivedBytes, this.receiveSize)}`
    )
  }

  private async flushReceiveBatch() {
    if (!this.receiveHandle || this.receiveBatchBytes === 0) return
    const handle = this.receiveHandle
    const generation = this.receiveGeneration
    const batch = concatChunks(this.receiveBatch, this.receiveBatchBytes)
    this.receiveBatch = []
    this.receiveBatchBytes = 0
    this.receiveQueue = this.receiveQueue.then(async () => {
      if (this.receiveGeneration !== generation) return
      const encoded = await encodeBase64(batch)
      if (this.receiveGeneration !== generation) return
      await api.WriteZmodemReceiveBase64(handle, encoded)
    })
    try {
      await this.receiveQueue
    } catch (error) {
      if (this.receiveGeneration !== generation) return
      throw error
    }
  }

  private async failReceive(error: unknown) {
    this.receiveGeneration++
    this.receiveQueue = this.receiveQueue.catch(() => undefined).then(() => undefined)
    if (this.receiveHandle) await api.CancelZmodemReceive(this.receiveHandle).catch(() => undefined)
    this.receiveHandle = ''
    this.receiveBatch = []
    this.receiveBatchBytes = 0
    this.receiveWarnings = []
    this.receiverInput = new Uint8Array()
    this.receiver = undefined
    this.callbacks.onActive?.(false)
    this.setStatus(String(error))
  }

  private selectFiles(initialData: Uint8Array) {
    if (this.selectingFile) return
    this.selectingFile = true
    this.setStatus('检测到远端 rz，请选择要发送的文件')
    const input = document.createElement('input')
    input.type = 'file'
    input.multiple = true
    input.hidden = true
    document.body.appendChild(input)
    let settled = false
    let focusCancelTimer = 0
    const clearFocusCancelTimer = () => {
      if (!focusCancelTimer) return
      window.clearTimeout(focusCancelTimer)
      focusCancelTimer = 0
    }
    const settle = (handler: () => void) => {
      if (settled) return
      settled = true
      clearFocusCancelTimer()
      window.removeEventListener('focus', onFocus)
      this.selectingFile = false
      input.remove()
      handler()
    }
    const cancelSelection = () => settle(() => { void this.cancel() })
    const onFocus = () => {
      window.removeEventListener('focus', onFocus)
      focusCancelTimer = window.setTimeout(() => {
        focusCancelTimer = 0
        if (!settled && !(input.files?.length ?? 0)) cancelSelection()
      }, fileSelectionCancelDelayMs)
    }
    input.onchange = () => {
      const files = Array.from(input.files ?? [])
      if (!files.length) {
        cancelSelection()
        return
      }
      settle(() => {
        this.sendFiles = files
        this.senderInput = new Uint8Array()
        this.sender = new Sender(false)
        this.callbacks.onActive?.(true)
        this.startCurrentFile()
        this.consumeSender(initialData)
      })
    }
    input.oncancel = cancelSelection
    window.addEventListener('focus', onFocus)
    input.click()
  }

  private consumeSender(data: Uint8Array) {
    if (!this.sender) return
    this.senderInput = concatBytes(this.senderInput, data)
    this.queueSenderFlush()
  }

  private queueSenderFlush() {
    this.senderFlush = this.senderFlush
      .then(() => this.flushSenderLoop())
      .catch(error => {
        this.sender = undefined
        this.senderInput = new Uint8Array()
        this.callbacks.onActive?.(false)
        this.setStatus(String(error))
      })
  }

  private async flushSenderLoop() {
    while (this.sender) {
      let consumed = 0
      if (this.senderInput.length) {
        consumed = this.sender.feedIncoming(this.senderInput)
        if (consumed > 0) {
          this.senderInput = this.senderInput.slice(consumed)
        }
      }
      const progressed = await this.flushSender()
      if (!this.sender || (consumed === 0 && !progressed)) break
    }
  }

  private async flushSender(): Promise<boolean> {
    const sender = this.sender
    if (!sender) return false
    let progressed = false
    let bytesSinceYield = 0
    let outgoing = sender.drainOutgoing()
    if (outgoing.length) {
      progressed = true
      this.callbacks.send(outgoing)
      bytesSinceYield += outgoing.length
      this.callbacks.onTransferActivity?.()
    }
    for (let request = sender.pollFile(); request; request = sender.pollFile()) {
      progressed = true
      const file = this.sendFiles[this.sendIndex]
      const chunk = new Uint8Array(await file.slice(request.offset, request.offset + request.len).arrayBuffer())
      sender.feedFile(chunk)
      this.setProgressStatus(
        `正在发送 ${file.name} · ${formatProgress(request.offset + chunk.length, file.size)}`
      )
      outgoing = sender.drainOutgoing()
      if (outgoing.length) {
        this.callbacks.send(outgoing)
        bytesSinceYield += outgoing.length
        this.callbacks.onTransferActivity?.()
      }
      bytesSinceYield = await this.maybeYieldSender(bytesSinceYield)
      if (this.sender !== sender) return progressed
    }
    for (let event = sender.pollEvent(); event; event = sender.pollEvent()) {
      progressed = true
      if (event === SenderEvent.FileComplete) {
        this.setStatus(`已发送 ${this.sendFiles[this.sendIndex].name}`)
        this.sendIndex++
        if (this.sendIndex < this.sendFiles.length) this.startCurrentFile()
        else sender.finishSession()
      } else if (event === SenderEvent.SessionComplete) {
        outgoing = sender.drainOutgoing()
        if (outgoing.length) {
          this.callbacks.send(outgoing)
          this.callbacks.onTransferActivity?.()
        }
        const trailing = trimHexTrailer(this.senderInput)
        this.senderInput = new Uint8Array()
        this.sender = undefined
        this.sendFiles = []
        this.sendIndex = 0
        this.callbacks.onActive?.(false)
        this.setStatus('ZMODEM 发送完成')
        if (trailing.length) this.consume(trailing)
        return true
      }
    }
    outgoing = sender.drainOutgoing()
    if (outgoing.length) {
      progressed = true
      this.callbacks.send(outgoing)
      bytesSinceYield += outgoing.length
      this.callbacks.onTransferActivity?.()
    }
    await this.maybeYieldSender(bytesSinceYield)
    return progressed
  }

  private startCurrentFile() {
    const file = this.sendFiles[this.sendIndex]
    this.sender?.startFile(encodeProtocolFilename(safeFilename(file.name)), file.size)
  }

  async cancel() {
    this.selectingFile = false
    const handle = this.receiveHandle
    this.receiveGeneration++
    const now = Date.now()
    this.protocolDiscardUntil = now + zmodemCancelSuppressMs
    this.protocolDiscardCap = now + zmodemCancelMaxSuppressMs
    this.callbacks.send(new Uint8Array(8).fill(0x18))
    this.receiver = undefined
    this.sender = undefined
    this.receiveHandle = ''
    this.receiveBatch = []
    this.receiveBatchBytes = 0
    this.receiveWarnings = []
    this.receiverInput = new Uint8Array()
    this.senderInput = new Uint8Array()
    this.receiveQueue = this.receiveQueue.catch(() => undefined).then(() => undefined)
    this.sendFiles = []
    this.sendIndex = 0
    this.detector.reset()
    this.callbacks.onActive?.(false)
    if (handle) await api.CancelZmodemReceive(handle).catch(() => undefined)
    this.setStatus('ZMODEM 传输已取消')
  }

  private setStatus(message: string) {
    this.lastStatusAt = Date.now()
    this.callbacks.onTransferActivity?.()
    this.callbacks.onStatus(message)
  }

  private setProgressStatus(message: string) {
    const now = Date.now()
    this.callbacks.onTransferActivity?.()
    if (now - this.lastStatusAt < progressStatusIntervalMs) return
    this.lastStatusAt = now
    this.callbacks.onStatus(message)
  }

  private async maybeYieldSender(bytesSinceYield: number) {
    if (bytesSinceYield < zmodemYieldEveryBytes) return bytesSinceYield
    await this.callbacks.waitForSendBuffer?.()
    await yieldToBrowser()
    this.callbacks.onTransferActivity?.()
    return 0
  }

  private async maybeYieldReceiver(bytesSinceYield: number) {
    if (bytesSinceYield < zmodemYieldEveryBytes) return bytesSinceYield
    await this.flushReceiveBatch()
    await yieldToBrowser()
    this.callbacks.onTransferActivity?.()
    return 0
  }

  private shouldDiscardProtocolInput() {
    return Date.now() < this.protocolDiscardUntil
  }
}

function detectHeader(data: Uint8Array): { type: 'receive' | 'send'; offset: number } | undefined {
  const text = decoder.decode(data)
  // Hex ZMODEM headers begin with "** ZDLE B". ZRQINIT (00) means the
  // remote is sending; ZRINIT (01) means the remote is ready to receive.
  const receive = text.indexOf('**\x18B00')
  const send = text.indexOf('**\x18B01')
  if (receive >= 0 && (send < 0 || receive < send)) return { type: 'receive', offset: receive }
  if (send >= 0) return { type: 'send', offset: send }
  return undefined
}

export class ZmodemHeaderDetector {
  private buffer = new Uint8Array()

  consume(data: Uint8Array): {
    terminal: Uint8Array
    mode?: 'receive' | 'send'
    protocol?: Uint8Array
  } {
    this.buffer = concatBytes(this.buffer, data)
    const header = detectHeader(this.buffer)
    if (header) {
      const terminal = this.buffer.slice(0, header.offset)
      const protocol = this.buffer.slice(header.offset)
      this.buffer = new Uint8Array()
      return { terminal, mode: header.type, protocol }
    }
    const retain = longestHeaderPrefixSuffix(this.buffer)
    if (retain === 0) {
      const terminal = this.buffer
      this.buffer = new Uint8Array()
      return { terminal }
    }
    if (this.buffer.length <= retain) return { terminal: new Uint8Array() }
    const terminal = this.buffer.slice(0, this.buffer.length - retain)
    this.buffer = this.buffer.slice(-retain)
    return { terminal }
  }

  reset() {
    this.buffer = new Uint8Array()
  }

  flush() {
    const terminal = this.buffer
    this.buffer = new Uint8Array()
    return terminal
  }
}

function safeFilename(value: string) {
  const name = value.replaceAll('\\', '/').split('/').at(-1)?.replaceAll('\0', '') ?? ''
  return name === '.' || name === '..' || name === '' ? 'transfer.bin' : name
}

function concatBytes(left: Uint8Array, right: Uint8Array) {
  const result = new Uint8Array(left.length + right.length)
  result.set(left)
  result.set(right, left.length)
  return result
}

function concatChunks(chunks: Uint8Array[], totalLength: number) {
  const result = new Uint8Array(totalLength)
  let offset = 0
  for (const chunk of chunks) {
    result.set(chunk, offset)
    offset += chunk.length
  }
  return result
}

function encodeProtocolFilename(value: string) {
  const bytes = encoder.encode(value)
  let result = ''
  for (const byte of bytes) result += String.fromCharCode(byte)
  return result
}

function decodeProtocolFilename(value: string) {
  const bytes = new Uint8Array(Array.from(value, char => char.charCodeAt(0) & 0xff))
  const decoded = new TextDecoder('utf-8', { fatal: false }).decode(bytes)
  return decoded.includes('\uFFFD') ? value : decoded
}

function encodeBase64(data: Uint8Array) {
  if (typeof FileReader !== 'undefined' && typeof Blob !== 'undefined') {
    return new Promise<string>((resolve, reject) => {
      const reader = new FileReader()
      reader.onload = () => {
        const result = typeof reader.result === 'string' ? reader.result : ''
        const comma = result.indexOf(',')
        resolve(comma >= 0 ? result.slice(comma + 1) : result)
      }
      reader.onerror = () => reject(reader.error ?? new Error('ZMODEM encode failed'))
      reader.onabort = () => reject(new Error('ZMODEM encode aborted'))
      reader.readAsDataURL(new Blob([data]))
    })
  }
  return Promise.resolve(encodeBase64Sync(data))
}

function encodeBase64Sync(data: Uint8Array) {
  const chunkSize = 0x8000
  let binary = ''
  for (let offset = 0; offset < data.length; offset += chunkSize) {
    binary += String.fromCharCode(...data.subarray(offset, offset + chunkSize))
  }
  return btoa(binary)
}

function longestHeaderPrefixSuffix(buffer: Uint8Array) {
  const patterns = [receiveHeaderPrefix, sendHeaderPrefix]
  const maxLength = Math.min(buffer.length, receiveHeaderPrefix.length - 1)
  for (let retain = maxLength; retain > 0; retain--) {
    if (patterns.some(pattern => matchesPrefix(buffer, retain, pattern))) return retain
  }
  return 0
}

function matchesPrefix(buffer: Uint8Array, length: number, pattern: Uint8Array) {
  if (length > pattern.length) return false
  const offset = buffer.length - length
  for (let index = 0; index < length; index++) {
    if (buffer[offset + index] !== pattern[index]) return false
  }
  return true
}

function yieldToBrowser() {
  return new Promise<void>(resolve => window.setTimeout(resolve, 0))
}

function formatProgress(done: number, total: number) {
  if (total <= 0) return `${formatSize(done)}`
  return `${Math.min(100, Math.floor(done * 100 / total))}% · ${formatSize(done)} / ${formatSize(total)}`
}

function zmodemReceiveSizeWarning(name: string, announced: number, actual: number) {
  if (announced > 0 && announced !== actual) {
    return `${name} 大小与发送端声明不一致：声明 ${formatSize(announced)}，实际 ${formatSize(actual)}`
  }
  return ''
}

function zmodemReceiveCompleteMessage(name: string, warning: string) {
  if (warning) return `已接收 ${name}（警告：${warning}）`
  return `已接收 ${name}`
}

function formatSize(value: number) {
  if (value < 1024) return `${value} B`
  if (value < 1024 ** 2) return `${(value / 1024).toFixed(1)} KB`
  if (value < 1024 ** 3) return `${(value / 1024 ** 2).toFixed(1)} MB`
  return `${(value / 1024 ** 3).toFixed(1)} GB`
}

function isHexTrailerByte(byte: number) {
  return byte === 0x0d || byte === 0x0a || byte === 0x8d || byte === 0x8a || byte === 0x11
}

function trimHexTrailer(data: Uint8Array) {
  let index = 0
  while (index < data.length && isHexTrailerByte(data[index])) index++
  return data.slice(index)
}

function trimHexTrailerAndOO(data: Uint8Array) {
  const trimmed = trimHexTrailer(data)
  if (trimmed.length >= 2 && trimmed[0] === 0x4f && trimmed[1] === 0x4f) {
    return trimmed.slice(2)
  }
  return trimmed
}

function extractTerminalRestoreBytes(data: Uint8Array) {
  if (!data.includes(0x1b)) return new Uint8Array()
  const chunks: Uint8Array[] = []
  let total = 0
  for (let i = 0; i < data.length;) {
    let matched: Uint8Array | undefined
    if (data[i] === 0x1b) {
      matched = terminalRestorePatterns.find(pattern =>
        i + pattern.length <= data.length &&
        pattern.every((value, idx) => data[i + idx] === value)
      )
    }
    if (matched) {
      chunks.push(matched)
      total += matched.length
      i += matched.length
    } else {
      i++
    }
  }
  return total ? concatChunks(chunks, total) : new Uint8Array()
}
