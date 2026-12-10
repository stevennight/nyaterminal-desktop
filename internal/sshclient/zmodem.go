package sshclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nyaterminal/nyaterminal-desktop/internal/zmodemproto"
)

type ZmodemStatus struct {
	SessionID    string `json:"sessionId"`
	ConnectionID string `json:"connectionId,omitempty"`
	Mode         string `json:"mode,omitempty"`
	Direction    string `json:"direction,omitempty"`
	Name         string `json:"name,omitempty"`
	Status       string `json:"status,omitempty"`
	BytesDone    int64  `json:"bytesDone,omitempty"`
	TotalBytes   int64  `json:"totalBytes,omitempty"`
	Message      string `json:"message"`
	Active       bool   `json:"active"`
}

type ZmodemSendFile struct {
	Path string
	Name string
	Size int64
}

type ZmodemReceiveFile interface {
	io.Writer
	Finish() error
	Cancel() error
}

type ZmodemHandler interface {
	BeginZmodemDownload(ctx context.Context, sessionID, name string, size int64) (ZmodemReceiveFile, error)
	ChooseZmodemUpload(ctx context.Context, sessionID string) ([]ZmodemSendFile, error)
	NotifyZmodemStatus(status ZmodemStatus)
}

type backendZmodemDetector = zmodemproto.HeaderDetector

type zmodemTransfer struct {
	session           *terminalSession
	handler           ZmodemHandler
	mode              zmodemproto.Mode
	receiver          *zmodemproto.Receiver
	sender            *zmodemproto.Sender
	receiveFile       ZmodemReceiveFile
	receiveName       string
	receiveSize       int64
	received          int64
	receiveInput      []byte
	receiveWarnings   []string
	sendFiles         []ZmodemSendFile
	sendIndex         int
	sendFile          *os.File
	sendBytesDone     int64
	sendInput         []byte
	sendSkipped       []string
	completedTrailing []byte
	lastStatusAt      time.Time
}

const (
	zmodemCancelDrainWindow    = 400 * time.Millisecond
	zmodemCancelMaxDrainWindow = 1500 * time.Millisecond
	zmodemPostOOWindow         = 400 * time.Millisecond
)

var terminalRestoreSequences = [][]byte{
	[]byte("\x1b[?1049l"),
	[]byte("\x1b[?1047l"),
	[]byte("\x1b[?47l"),
	[]byte("\x1b[?25h"),
}

func (s *terminalSession) handleOutput(data []byte) error {
	s.zmodemMu.Lock()
	defer s.zmodemMu.Unlock()
	if s.shouldDiscardOutput() {
		if restore := extractTerminalRestoreSequences(data); len(restore) > 0 {
			if err := s.sendTerminal(restore); err != nil {
				return err
			}
		}
		s.extendDiscardWindowIfProtocol(data)
		return nil
	}
	if s.zmodem != nil {
		return s.zmodem.consume(data)
	}
	return s.handleNormalOutput(data)
}

func (s *terminalSession) handleNormalOutput(data []byte) error {
	data = s.consumePostReceiveOO(data)
	if len(data) == 0 {
		return nil
	}
	handler := s.currentZmodemHandler()
	if handler == nil {
		return s.sendTerminal(data)
	}
	detection := s.detector.Consume(data)
	if len(detection.Terminal) > 0 {
		if err := s.sendTerminal(detection.Terminal); err != nil {
			return err
		}
	}
	if detection.Mode == "" {
		return nil
	}
	s.detector.Reset()
	transfer := &zmodemTransfer{
		session: s,
		handler: handler,
		mode:    detection.Mode,
	}
	s.zmodem = transfer
	if detection.Mode == zmodemproto.ModeReceive {
		transfer.receiver = zmodemproto.NewReceiver()
		transfer.notify("检测到远端 sz，正在接收文件", true)
		return transfer.consume(detection.Protocol)
	}
	transfer.sender = zmodemproto.NewSender(false)
	transfer.notify("检测到远端 rz，请选择要发送的文件", true)
	dialogCtx, cancelDialog := s.sessionContext()
	files, err := handler.ChooseZmodemUpload(dialogCtx, s.id)
	cancelDialog()
	if s.isClosed() {
		transfer.cancelLocal()
		s.zmodem = nil
		return nil
	}
	if err != nil || len(files) == 0 {
		transfer.cancelLocal()
		s.zmodem = nil
		s.startDiscardWindow()
		_ = s.writeRemoteCancel()
		if err != nil {
			transfer.notify(err.Error(), false)
			return nil
		}
		transfer.notify("ZMODEM 传输已取消", false)
		return nil
	}
	transfer.sendFiles = files
	if err := transfer.startCurrentFile(); err != nil {
		transfer.fail(err)
		return nil
	}
	return transfer.consume(detection.Protocol)
}

func (s *terminalSession) currentZmodemHandler() ZmodemHandler {
	if s == nil || s.manager == nil {
		return nil
	}
	s.manager.mu.RLock()
	defer s.manager.mu.RUnlock()
	return s.manager.zmodemHandler
}

func (s *terminalSession) sendTerminal(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	copyOfData := append([]byte(nil), data...)
	select {
	case <-s.done:
		return io.ErrClosedPipe
	case s.output <- copyOfData:
		return nil
	}
}

func (s *terminalSession) writeRemote(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	select {
	case <-s.done:
		return io.ErrClosedPipe
	default:
	}
	_, err := s.stdin.Write(data)
	return err
}

func (s *terminalSession) writeRemoteCancel() error {
	return s.writeRemote(bytesRepeat(0x18, 8))
}

func (s *terminalSession) cancelZmodem() error {
	s.zmodemMu.Lock()
	defer s.zmodemMu.Unlock()
	if s.zmodem == nil {
		return nil
	}
	s.startDiscardWindow()
	active := s.zmodem.hasActiveTransfer()
	name, done, total, direction := s.zmodem.currentTransferSnapshot()
	s.zmodem.cancelLocal()
	if active && name != "" {
		s.zmodem.notifyTransferWithDirection("cancelled", "ZMODEM 传输已取消", false, name, done, total, direction)
	}
	s.zmodem.notify("ZMODEM 传输已取消", false)
	s.zmodem = nil
	s.detector.Reset()
	return s.writeRemoteCancel()
}

func (z *zmodemTransfer) consume(data []byte) error {
	if z.mode == zmodemproto.ModeReceive {
		return z.receiverConsume(data)
	}
	return z.senderConsume(data)
}

func (z *zmodemTransfer) receiverConsume(data []byte) error {
	z.receiveInput = append(z.receiveInput, data...)
	for z.receiver != nil && len(z.receiveInput) > 0 {
		consumed, err := z.receiver.FeedIncoming(z.receiveInput)
		if consumed > 0 {
			z.receiveInput = z.receiveInput[consumed:]
		}
		if err != nil {
			z.fail(err)
			return nil
		}
		progress, err := z.flushReceiver()
		if err != nil {
			z.fail(err)
			return nil
		}
		if consumed == 0 && !progress {
			break
		}
	}
	if z.receiver != nil {
		if _, err := z.flushReceiver(); err != nil {
			z.fail(err)
			return nil
		}
	}
	if len(z.completedTrailing) > 0 {
		trailing := z.completedTrailing
		z.completedTrailing = nil
		return z.session.handleNormalOutput(trailing)
	}
	return nil
}

func (z *zmodemTransfer) flushReceiver() (bool, error) {
	if z.receiver == nil {
		return false, nil
	}
	progress := false
	for z.receiver != nil {
		localProgress := false
		for data := z.receiver.DrainFile(); len(data) > 0; data = z.receiver.DrainFile() {
			progress = true
			localProgress = true
			if z.receiveFile != nil {
				if _, err := z.receiveFile.Write(data); err != nil {
					return progress, err
				}
				z.received += int64(len(data))
				z.progressReceive()
			}
		}
		for event := z.receiver.PollEvent(); event != ""; event = z.receiver.PollEvent() {
			progress = true
			localProgress = true
			switch event {
			case zmodemproto.ReceiverFileStart:
				name := safeZmodemFilename(decodeProtocolFilename(z.receiver.FileName()))
				z.receiveName = name
				z.receiveSize = z.receiver.FileSize()
				z.received = 0
				dialogCtx, cancelDialog := z.session.sessionContext()
				file, err := z.handler.BeginZmodemDownload(dialogCtx, z.session.id, name, z.receiveSize)
				cancelDialog()
				if err != nil || file == nil {
					if err == nil {
						err = errors.New("已取消 ZMODEM 接收")
					}
					return progress, err
				}
				z.receiveFile = file
				z.notifyTransfer("running", fmt.Sprintf("正在接收 %s · 0%%", z.receiveName), true, z.receiveName, 0, z.receiveSize)
				z.notify(fmt.Sprintf("正在接收 %s · 0%%", z.receiveName), true)
			case zmodemproto.ReceiverFileComplete:
				if z.receiveFile != nil {
					if err := z.receiveFile.Finish(); err != nil {
						return progress, err
					}
					z.receiveFile = nil
				}
				warning := zmodemReceiveSizeWarning(z.receiveName, z.receiveSize, z.received)
				if warning != "" {
					z.receiveWarnings = append(z.receiveWarnings, warning)
				}
				message := zmodemReceiveCompleteMessage(z.receiveName, warning)
				z.notifyTransfer("completed", message, true, z.receiveName, z.received, z.received)
				z.notify(message, true)
			case zmodemproto.ReceiverSessionComplete:
				if outgoing := z.receiver.DrainOutgoing(); len(outgoing) > 0 {
					if err := z.session.writeRemote(outgoing); err != nil {
						return progress, err
					}
				}
				trailing := append([]byte(nil), z.receiveInput...)
				z.cancelLocal()
				message := "ZMODEM 接收完成"
				if len(z.receiveWarnings) > 0 {
					message += "（警告：" + strings.Join(z.receiveWarnings, "；") + "）"
				}
				z.notify(message, false)
				z.session.zmodem = nil
				z.session.detector.Reset()
				z.session.beginPostReceiveOO()
				z.completedTrailing = trailing
				return true, nil
			}
		}
		if outgoing := z.receiver.DrainOutgoing(); len(outgoing) > 0 {
			progress = true
			localProgress = true
			if err := z.session.writeRemote(outgoing); err != nil {
				return progress, err
			}
		}
		if !localProgress {
			break
		}
	}
	return progress, nil
}

func (z *zmodemTransfer) senderConsume(data []byte) error {
	if z.sender == nil {
		return nil
	}
	z.sendInput = append(z.sendInput, data...)
	for z.sender != nil && len(z.sendInput) > 0 {
		consumed, err := z.sender.FeedIncoming(z.sendInput)
		if consumed > 0 {
			z.sendInput = z.sendInput[consumed:]
		}
		if err != nil {
			z.fail(err)
			return nil
		}
		progressed, err := z.flushSender()
		if err != nil {
			z.fail(err)
			return nil
		}
		if consumed == 0 && !progressed {
			break
		}
	}
	if z.sender != nil {
		if _, err := z.flushSender(); err != nil {
			z.fail(err)
			return nil
		}
	}
	if len(z.completedTrailing) > 0 {
		trailing := z.completedTrailing
		z.completedTrailing = nil
		return z.session.handleNormalOutput(trailing)
	}
	return nil
}

func (z *zmodemTransfer) flushSender() (bool, error) {
	if z.sender == nil {
		return false, nil
	}
	progress := false
	for z.sender != nil {
		localProgress := false
		if outgoing := z.sender.DrainOutgoing(); len(outgoing) > 0 {
			progress = true
			localProgress = true
			if err := z.session.writeRemote(outgoing); err != nil {
				return progress, err
			}
		}
		for request := z.sender.PollFile(); request != nil; request = z.sender.PollFile() {
			progress = true
			localProgress = true
			if z.sendFile == nil {
				if err := z.openCurrentSendFile(); err != nil {
					return progress, err
				}
			}
			chunk := make([]byte, request.Len)
			n, err := z.sendFile.ReadAt(chunk, request.Offset)
			if err != nil && !errors.Is(err, io.EOF) {
				return progress, err
			}
			if n <= 0 {
				return progress, io.ErrUnexpectedEOF
			}
			chunk = chunk[:n]
			if err := z.sender.FeedFile(chunk); err != nil {
				return progress, err
			}
			z.progressSend(request.Offset + int64(n))
			if outgoing := z.sender.DrainOutgoing(); len(outgoing) > 0 {
				if err := z.session.writeRemote(outgoing); err != nil {
					return progress, err
				}
			}
		}
		for event := z.sender.PollEvent(); event != ""; event = z.sender.PollEvent() {
			progress = true
			localProgress = true
			switch event {
			case zmodemproto.SenderFileComplete:
				current := z.currentSendFile()
				z.sendBytesDone = current.Size
				z.closeSendFile()
				z.notifyTransfer("completed", fmt.Sprintf("已发送 %s", current.Name), true, current.Name, current.Size, current.Size)
				z.notify(fmt.Sprintf("已发送 %s", current.Name), true)
				z.sendIndex++
				if z.sendIndex < len(z.sendFiles) {
					if err := z.startCurrentFile(); err != nil {
						return progress, err
					}
				} else if err := z.sender.FinishSession(); err != nil {
					return progress, err
				}
			case zmodemproto.SenderFileSkipped:
				current := z.currentSendFile()
				z.closeSendFile()
				skipMsg := fmt.Sprintf("远端已跳过 %s（文件已存在或被拒绝）", current.Name)
				z.sendSkipped = append(z.sendSkipped, current.Name)
				z.notifyTransfer("cancelled", skipMsg, true, current.Name, z.sendBytesDone, current.Size)
				z.notify(skipMsg, true)
				z.sendIndex++
				if z.sendIndex < len(z.sendFiles) {
					if err := z.startCurrentFile(); err != nil {
						return progress, err
					}
				} else if err := z.sender.FinishSession(); err != nil {
					return progress, err
				}
			case zmodemproto.SenderSessionComplete:
				if outgoing := z.sender.DrainOutgoing(); len(outgoing) > 0 {
					if err := z.session.writeRemote(outgoing); err != nil {
						return progress, err
					}
				}
				trailing := trimZmodemHexTrailer(z.sendInput)
				skipped := append([]string(nil), z.sendSkipped...)
				z.cancelLocal()
				message := "ZMODEM 发送完成"
				if len(skipped) > 0 {
					message = fmt.Sprintf("ZMODEM 会话结束（远端已跳过：%s）", strings.Join(skipped, "、"))
				}
				z.notify(message, false)
				z.session.zmodem = nil
				z.session.detector.Reset()
				z.completedTrailing = trailing
				return true, nil
			}
		}
		if !localProgress {
			break
		}
	}
	return progress, nil
}

func (z *zmodemTransfer) startCurrentFile() error {
	file := z.currentSendFile()
	if file.Path == "" {
		return errors.New("ZMODEM send file not found")
	}
	if err := z.openCurrentSendFile(); err != nil {
		return err
	}
	z.sendBytesDone = 0
	name := encodeProtocolFilename(safeZmodemFilename(file.Name))
	if err := z.sender.StartFile(name, file.Size); err != nil {
		return err
	}
	z.notifyTransfer("running", fmt.Sprintf("正在发送 %s · 0%%", file.Name), true, file.Name, 0, file.Size)
	z.notify(fmt.Sprintf("正在发送 %s · 0%%", file.Name), true)
	return nil
}

func (z *zmodemTransfer) currentSendFile() ZmodemSendFile {
	if z.sendIndex < 0 || z.sendIndex >= len(z.sendFiles) {
		return ZmodemSendFile{}
	}
	return z.sendFiles[z.sendIndex]
}

func (z *zmodemTransfer) openCurrentSendFile() error {
	if z.sendFile != nil {
		return nil
	}
	file := z.currentSendFile()
	handle, err := os.Open(file.Path)
	if err != nil {
		return err
	}
	z.sendFile = handle
	return nil
}

func (z *zmodemTransfer) closeSendFile() {
	if z.sendFile != nil {
		_ = z.sendFile.Close()
		z.sendFile = nil
	}
}

func (z *zmodemTransfer) cancelLocal() {
	if z.receiveFile != nil {
		_ = z.receiveFile.Cancel()
		z.receiveFile = nil
	}
	z.closeSendFile()
	z.receiver = nil
	z.sender = nil
	z.receiveInput = nil
	z.sendInput = nil
}

func (z *zmodemTransfer) fail(err error) {
	active := z.hasActiveTransfer()
	name, done, total, direction := z.currentTransferSnapshot()
	z.cancelLocal()
	z.session.startDiscardWindow()
	if active && name != "" {
		z.notifyTransferWithDirection("failed", err.Error(), false, name, done, total, direction)
	}
	z.notify(err.Error(), false)
	z.session.zmodem = nil
	z.session.detector.Reset()
	if !errors.Is(err, zmodemproto.ErrRemoteAborted) {
		_ = z.session.writeRemoteCancel()
	}
}

func (z *zmodemTransfer) notify(message string, active bool) {
	if z.handler != nil {
		z.handler.NotifyZmodemStatus(ZmodemStatus{
			SessionID:    z.session.id,
			ConnectionID: z.session.connectionID,
			Mode:         "zmodem",
			Message:      message,
			Active:       active,
		})
	}
}

func (z *zmodemTransfer) notifyTransfer(status, message string, active bool, name string, done, total int64) {
	z.notifyTransferWithDirection(status, message, active, name, done, total, z.direction())
}

func (z *zmodemTransfer) notifyTransferWithDirection(status, message string, active bool, name string, done, total int64, direction string) {
	if z.handler != nil {
		z.handler.NotifyZmodemStatus(ZmodemStatus{
			SessionID:    z.session.id,
			ConnectionID: z.session.connectionID,
			Mode:         "zmodem",
			Direction:    direction,
			Name:         name,
			Status:       status,
			BytesDone:    done,
			TotalBytes:   total,
			Message:      message,
			Active:       active,
		})
	}
}

func (z *zmodemTransfer) progressReceive() {
	if time.Since(z.lastStatusAt) < 250*time.Millisecond {
		return
	}
	z.lastStatusAt = time.Now()
	z.notifyTransfer("running", fmt.Sprintf("正在接收 %s · %s", z.receiveName, formatZmodemProgress(z.received, z.receiveSize)), true, z.receiveName, z.received, z.receiveSize)
	z.notify(fmt.Sprintf("正在接收 %s · %s", z.receiveName, formatZmodemProgress(z.received, z.receiveSize)), true)
}

func (z *zmodemTransfer) progressSend(done int64) {
	if time.Since(z.lastStatusAt) < 250*time.Millisecond {
		return
	}
	z.lastStatusAt = time.Now()
	z.sendBytesDone = done
	file := z.currentSendFile()
	z.notifyTransfer("running", fmt.Sprintf("正在发送 %s · %s", file.Name, formatZmodemProgress(done, file.Size)), true, file.Name, done, file.Size)
	z.notify(fmt.Sprintf("正在发送 %s · %s", file.Name, formatZmodemProgress(done, file.Size)), true)
}

func (z *zmodemTransfer) currentTransferSnapshot() (name string, done int64, total int64, direction string) {
	if z.mode == zmodemproto.ModeReceive {
		return z.receiveName, z.received, z.receiveSize, "download"
	}
	file := z.currentSendFile()
	if file.Path == "" {
		return "", 0, 0, "upload"
	}
	done = z.sendBytesDone
	if done > file.Size {
		done = file.Size
	}
	return file.Name, done, file.Size, "upload"
}

func (z *zmodemTransfer) direction() string {
	if z.mode == zmodemproto.ModeReceive {
		return "download"
	}
	return "upload"
}

func (z *zmodemTransfer) hasActiveTransfer() bool {
	if z.mode == zmodemproto.ModeReceive {
		return z.receiveFile != nil
	}
	return z.sendFile != nil
}

func safeZmodemFilename(value string) string {
	name := filepath.Base(strings.ReplaceAll(value, "\\", "/"))
	name = strings.ReplaceAll(name, "\x00", "")
	if name == "" || name == "." || name == ".." {
		return "transfer.bin"
	}
	return name
}

func encodeProtocolFilename(value string) string {
	return value
}

func decodeProtocolFilename(value string) string {
	return strings.ToValidUTF8(value, "")
}

func formatZmodemProgress(done, total int64) string {
	if total <= 0 {
		return formatZmodemSize(done)
	}
	percent := done * 100 / total
	if percent > 100 {
		percent = 100
	}
	return fmt.Sprintf("%d%% · %s / %s", percent, formatZmodemSize(done), formatZmodemSize(total))
}

func zmodemReceiveSizeWarning(name string, announced, actual int64) string {
	if announced > 0 && announced != actual {
		return fmt.Sprintf("%s 大小与发送端声明不一致：声明 %s，实际 %s",
			name, formatZmodemSize(announced), formatZmodemSize(actual))
	}
	return ""
}

func zmodemReceiveCompleteMessage(name, warning string) string {
	if warning != "" {
		return fmt.Sprintf("已接收 %s（警告：%s）", name, warning)
	}
	return fmt.Sprintf("已接收 %s", name)
}

func formatZmodemSize(value int64) string {
	const unit = 1024
	if value < unit {
		return fmt.Sprintf("%d B", value)
	}
	if value < unit*unit {
		return fmt.Sprintf("%.1f KB", float64(value)/unit)
	}
	if value < unit*unit*unit {
		return fmt.Sprintf("%.1f MB", float64(value)/(unit*unit))
	}
	return fmt.Sprintf("%.1f GB", float64(value)/(unit*unit*unit))
}

func bytesRepeat(value byte, count int) []byte {
	result := make([]byte, count)
	for index := range result {
		result[index] = value
	}
	return result
}

func (s *terminalSession) shouldDiscardOutput() bool {
	return !s.zmodemDiscardUntil.IsZero() && time.Now().Before(s.zmodemDiscardUntil)
}

func (s *terminalSession) startDiscardWindow() {
	now := time.Now()
	s.zmodemDiscardUntil = now.Add(zmodemCancelDrainWindow)
	s.zmodemDiscardCap = now.Add(zmodemCancelMaxDrainWindow)
}

func (s *terminalSession) extendDiscardWindowIfProtocol(data []byte) {
	if bytes.IndexByte(data, zmodemproto.ZDLE) < 0 {
		return
	}
	now := time.Now()
	if !s.zmodemDiscardCap.IsZero() && !now.Before(s.zmodemDiscardCap) {
		return
	}
	next := now.Add(zmodemCancelDrainWindow)
	if !s.zmodemDiscardCap.IsZero() && next.After(s.zmodemDiscardCap) {
		next = s.zmodemDiscardCap
	}
	s.zmodemDiscardUntil = next
}

func (s *terminalSession) onUserTerminalInput() {
	s.zmodemMu.Lock()
	if s.zmodem == nil {
		s.zmodemDiscardUntil = time.Time{}
		s.zmodemDiscardCap = time.Time{}
	}
	s.zmodemMu.Unlock()
}

func (s *terminalSession) beginPostReceiveOO() {
	s.zmodemPostOO = 1
	s.zmodemPostOOUntil = time.Now().Add(zmodemPostOOWindow)
}

func (s *terminalSession) consumePostReceiveOO(data []byte) []byte {
	if s.zmodemPostOO == 0 {
		return data
	}
	if time.Now().After(s.zmodemPostOOUntil) {
		wasHoldingO := s.zmodemPostOO == 2
		s.zmodemPostOO = 0
		s.zmodemPostOOUntil = time.Time{}
		if wasHoldingO {
			return append([]byte{'O'}, data...)
		}
		return data
	}
	idx := 0
	for idx < len(data) && s.zmodemPostOO != 0 {
		b := data[idx]
		switch s.zmodemPostOO {
		case 1:
			if isZmodemHexTrailerByte(b) {
				idx++
				continue
			}
			if b == 'O' {
				s.zmodemPostOO = 2
				idx++
				continue
			}
			s.zmodemPostOO = 0
			s.zmodemPostOOUntil = time.Time{}
		case 2:
			s.zmodemPostOO = 0
			s.zmodemPostOOUntil = time.Time{}
			if b == 'O' {
				idx++
				continue
			}
			return append([]byte{'O'}, data[idx:]...)
		}
	}
	return data[idx:]
}

func (s *terminalSession) isClosed() bool {
	if s == nil || s.done == nil {
		return false
	}
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *terminalSession) sessionContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	if s == nil || s.done == nil {
		return ctx, cancel
	}
	go func() {
		select {
		case <-s.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

func trimZmodemHexTrailer(data []byte) []byte {
	idx := 0
	for idx < len(data) && isZmodemHexTrailerByte(data[idx]) {
		idx++
	}
	return append([]byte(nil), data[idx:]...)
}

func isZmodemHexTrailerByte(b byte) bool {
	return b == '\r' || b == '\n' || b == 0x8d || b == 0x8a || b == zmodemproto.XON
}

func extractTerminalRestoreSequences(data []byte) []byte {
	if bytes.IndexByte(data, 0x1b) < 0 {
		return nil
	}
	var out []byte
	for i := 0; i < len(data); {
		matched := false
		if data[i] == 0x1b {
			for _, seq := range terminalRestoreSequences {
				if bytes.HasPrefix(data[i:], seq) {
					out = append(out, seq...)
					i += len(seq)
					matched = true
					break
				}
			}
		}
		if !matched {
			i++
		}
	}
	return out
}
