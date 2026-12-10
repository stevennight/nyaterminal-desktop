package sshclient

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nyaterminal/nyaterminal-desktop/internal/zmodemproto"
)

func TestHandleOutputDropsDataDuringZmodemCancelDrainWindow(t *testing.T) {
	session := &terminalSession{
		output: make(chan []byte, 1),
		done:   make(chan struct{}),
	}
	session.zmodemDiscardUntil = time.Now().Add(time.Second)

	if err := session.handleOutput([]byte("residual zmodem bytes")); err != nil {
		t.Fatal(err)
	}
	select {
	case data := <-session.output:
		t.Fatalf("unexpected terminal output: %q", data)
	default:
	}
}

func TestHandleOutputAllowsDataAfterZmodemCancelDrainWindow(t *testing.T) {
	session := &terminalSession{
		output: make(chan []byte, 1),
		done:   make(chan struct{}),
	}
	session.zmodemDiscardUntil = time.Now().Add(-time.Second)

	if err := session.handleOutput([]byte("prompt$ ")); err != nil {
		t.Fatal(err)
	}
	select {
	case data := <-session.output:
		if string(data) != "prompt$ " {
			t.Fatalf("unexpected terminal output: %q", data)
		}
	default:
		t.Fatal("expected terminal output after drain window")
	}
}

func TestZmodemReceiveSizeWarning(t *testing.T) {
	if warning := zmodemReceiveSizeWarning("demo.bin", 3, 7); warning !=
		"demo.bin 大小与发送端声明不一致：声明 3 B，实际 7 B" {
		t.Fatalf("unexpected warning: %q", warning)
	}
	if warning := zmodemReceiveSizeWarning("demo.bin", 7, 7); warning != "" {
		t.Fatalf("unexpected matching-size warning: %q", warning)
	}
	if warning := zmodemReceiveSizeWarning("demo.bin", 0, 7); warning != "" {
		t.Fatalf("unexpected unknown-size warning: %q", warning)
	}
}

func TestDiscardWindowPreservesTerminalRestoreAndClearsOnUserInput(t *testing.T) {
	session := &terminalSession{
		output: make(chan []byte, 4),
		done:   make(chan struct{}),
	}
	session.startDiscardWindow()
	if err := session.handleOutput([]byte("garbage\x1b[?1049l\x1b[?25hmore")); err != nil {
		t.Fatal(err)
	}
	select {
	case restored := <-session.output:
		if string(restored) != "\x1b[?1049l\x1b[?25h" {
			t.Fatalf("unexpected restored sequence: %q", restored)
		}
	default:
		t.Fatal("expected alternate-screen restore sequences during discard window")
	}

	session.onUserTerminalInput()
	if err := session.handleOutput([]byte("prompt$ ")); err != nil {
		t.Fatal(err)
	}
	select {
	case data := <-session.output:
		if string(data) != "prompt$ " {
			t.Fatalf("unexpected terminal output: %q", data)
		}
	default:
		t.Fatal("expected terminal output after user input cleared discard window")
	}
}

type stubWriteCloser struct {
	bytes.Buffer
}

func (s *stubWriteCloser) Close() error { return nil }

type memReceiveFile struct {
	bytes.Buffer
	finished  bool
	cancelled bool
}

func (m *memReceiveFile) Finish() error {
	m.finished = true
	return nil
}

func (m *memReceiveFile) Cancel() error {
	m.cancelled = true
	return nil
}

type stubZmodemHandler struct {
	recvFile  *memReceiveFile
	sendFiles []ZmodemSendFile
	statuses  []ZmodemStatus
}

func (h *stubZmodemHandler) BeginZmodemDownload(context.Context, string, string, int64) (ZmodemReceiveFile, error) {
	return h.recvFile, nil
}

func (h *stubZmodemHandler) ChooseZmodemUpload(context.Context, string) ([]ZmodemSendFile, error) {
	return h.sendFiles, nil
}

func (h *stubZmodemHandler) NotifyZmodemStatus(status ZmodemStatus) {
	h.statuses = append(h.statuses, status)
}

func TestSzReceiveSendsZfinAbsorbsOOAndForwardsTrailingPrompt(t *testing.T) {
	stdin := &stubWriteCloser{}
	recvFile := &memReceiveFile{}
	handler := &stubZmodemHandler{recvFile: recvFile}
	manager := &Manager{zmodemHandler: handler}
	session := &terminalSession{
		manager:      manager,
		id:           "sess-sz",
		connectionID: "conn-1",
		stdin:        stdin,
		output:       make(chan []byte, 16),
		done:         make(chan struct{}),
	}

	remoteSender := zmodemproto.NewSender(true)
	payload := []byte("hello from remote sz")
	if err := remoteSender.StartFile("hello.txt", int64(len(payload))); err != nil {
		t.Fatal(err)
	}

	// Remote enters transfer screen before starting sz.
	initial := append([]byte("\x1b[?1049hStarting sz...\r\n"), remoteSender.DrainOutgoing()...)
	if err := session.handleOutput(initial); err != nil {
		t.Fatal(err)
	}

	var senderDone bool
	for step := 0; step < 50 && !senderDone; step++ {
		if stdin.Len() > 0 {
			toRemote := append([]byte(nil), stdin.Bytes()...)
			stdin.Reset()
			if _, err := remoteSender.FeedIncoming(toRemote); err != nil {
				t.Fatal(err)
			}
		}
		for req := remoteSender.PollFile(); req != nil; req = remoteSender.PollFile() {
			end := int(req.Offset) + req.Len
			if end > len(payload) {
				end = len(payload)
			}
			if err := remoteSender.FeedFile(payload[req.Offset:end]); err != nil {
				t.Fatal(err)
			}
		}
		for ev := remoteSender.PollEvent(); ev != ""; ev = remoteSender.PollEvent() {
			switch ev {
			case zmodemproto.SenderFileComplete:
				if err := remoteSender.FinishSession(); err != nil {
					t.Fatal(err)
				}
			case zmodemproto.SenderSessionComplete:
				senderDone = true
			}
		}
		if out := remoteSender.DrainOutgoing(); len(out) > 0 {
			if senderDone && bytes.Equal(out, []byte("OO")) {
				// Remote sz writes OO followed immediately by alternate-screen exit & prompt.
				out = append(out, []byte("\x1b[?1049l[user@host ~]$ ")...)
			}
			if err := session.handleOutput(out); err != nil {
				t.Fatal(err)
			}
		}
	}

	if !senderDone {
		t.Fatal("remote sz never received ZFIN from client")
	}
	if session.zmodem != nil {
		t.Fatal("session remained stuck in zmodem mode after sz completed")
	}
	if !recvFile.finished || !bytes.Equal(recvFile.Bytes(), payload) {
		t.Fatalf("received file mismatch: finished=%v got=%q", recvFile.finished, recvFile.Bytes())
	}

	var termOut bytes.Buffer
	for len(session.output) > 0 {
		termOut.Write(<-session.output)
	}
	if !bytes.Contains(termOut.Bytes(), []byte("\x1b[?1049l[user@host ~]$ ")) {
		t.Fatalf("terminal did not receive post-sz screen restore and prompt: %q", termOut.String())
	}
	if bytes.Contains(termOut.Bytes(), []byte("OO[user@host")) {
		t.Fatalf("raw OO leaked into terminal prompt: %q", termOut.String())
	}
}

func TestRzSendHandlesCoalescedPacketsZskipAndTrailingPrompt(t *testing.T) {
	localPath := filepath.Join(t.TempDir(), "upload.txt")
	payload := []byte("hello from local rz upload")
	if err := os.WriteFile(localPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	stdin := &stubWriteCloser{}
	handler := &stubZmodemHandler{
		sendFiles: []ZmodemSendFile{
			{Path: localPath, Name: "skipped.txt", Size: int64(len(payload))},
			{Path: localPath, Name: "upload.txt", Size: int64(len(payload))},
		},
	}
	manager := &Manager{zmodemHandler: handler}
	session := &terminalSession{
		manager:      manager,
		id:           "sess-rz",
		connectionID: "conn-1",
		stdin:        stdin,
		output:       make(chan []byte, 16),
		done:         make(chan struct{}),
	}

	remoteReceiver := zmodemproto.NewReceiver()
	// Start rz with alternate screen + ZRINIT.
	startChunk := append([]byte("\x1b[?1049hrz waiting\r\n"), remoteReceiver.DrainOutgoing()...)
	if err := session.handleOutput(startChunk); err != nil {
		t.Fatal(err)
	}

	// First file: simulate remote rz rejecting existing file with ZSKIP + ZRINIT coalesced in one packet!
	zfile1 := append([]byte(nil), stdin.Bytes()...)
	stdin.Reset()
	if len(zfile1) == 0 {
		t.Fatal("expected first ZFILE from sender")
	}
	coalescedSkip := append(
		zmodemproto.NewHeader(zmodemproto.EncodingZHEX, zmodemproto.FrameZSKIP).Encode(),
		zmodemproto.NewHeader(zmodemproto.EncodingZHEX, zmodemproto.FrameZRINIT).Encode()...,
	)
	if err := session.handleOutput(coalescedSkip); err != nil {
		t.Fatal(err)
	}

	// Second file should now be sent to remoteReceiver until ZFIN + OO completes.
	var received bytes.Buffer
	var remoteDone bool
	for step := 0; step < 50 && !remoteDone; step++ {
		if stdin.Len() == 0 {
			break
		}
		fromClient := append([]byte(nil), stdin.Bytes()...)
		stdin.Reset()
		if _, err := remoteReceiver.FeedIncoming(fromClient); err != nil {
			t.Fatal(err)
		}
		for chunk := remoteReceiver.DrainFile(); len(chunk) > 0; chunk = remoteReceiver.DrainFile() {
			received.Write(chunk)
		}
		for ev := remoteReceiver.PollEvent(); ev != ""; ev = remoteReceiver.PollEvent() {
			if ev == zmodemproto.ReceiverSessionComplete {
				remoteDone = true
			}
		}
		if reply := remoteReceiver.DrainOutgoing(); len(reply) > 0 {
			if remoteDone {
				// Coalesce remote ZFIN with alternate screen restore and shell prompt!
				reply = append(reply, []byte("\x1b[?1049l[user@host ~]$ ")...)
			}
			if err := session.handleOutput(reply); err != nil {
				t.Fatal(err)
			}
		}
	}

	if !remoteDone {
		t.Fatal("remote rz session did not complete")
	}
	if session.zmodem != nil {
		t.Fatal("session remained stuck in zmodem mode after rz completed")
	}
	if !bytes.Equal(received.Bytes(), payload) {
		t.Fatalf("uploaded payload = %q, want %q", received.Bytes(), payload)
	}
	if !bytes.Equal(stdin.Bytes(), []byte("OO")) {
		t.Fatalf("expected final OO written to remote rz, got %q", stdin.Bytes())
	}

	var termOut bytes.Buffer
	for len(session.output) > 0 {
		termOut.Write(<-session.output)
	}
	if !bytes.Contains(termOut.Bytes(), []byte("\x1b[?1049l[user@host ~]$ ")) {
		t.Fatalf("terminal did not receive post-rz screen restore and prompt: %q", termOut.String())
	}
}
