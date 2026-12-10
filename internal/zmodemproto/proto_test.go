package zmodemproto

import (
	"bytes"
	"errors"
	"testing"
)

func TestHeaderDetectorSplitReceive(t *testing.T) {
	var detector HeaderDetector
	first := detector.Consume([]byte("prompt\r\n**\x18"))
	if first.Mode != "" || string(first.Terminal) != "prompt\r\n" {
		t.Fatalf("unexpected first detection: %#v", first)
	}
	second := detector.Consume([]byte("B00payload"))
	if second.Mode != ModeReceive {
		t.Fatalf("mode = %q, want %q", second.Mode, ModeReceive)
	}
	if string(second.Terminal) != "" {
		t.Fatalf("terminal = %q", second.Terminal)
	}
	if !bytes.HasPrefix(second.Protocol, []byte("**\x18B00")) {
		t.Fatalf("protocol did not retain header: %q", second.Protocol)
	}
}

func TestSenderReceiverRoundTrip(t *testing.T) {
	sender := NewSender(true)
	receiver := NewReceiver()
	payload := bytes.Repeat([]byte("zmodem-data-"), 2048)
	name := "NHK发音词典 物书堂.zip"
	var received []byte
	var receiverStarted, receiverCompleted, receiverSessionDone bool
	var senderFileDone, senderSessionDone bool
	var sawOverAndOut bool
	var receiverName string

	if err := sender.StartFile(name, int64(len(payload))); err != nil {
		t.Fatal(err)
	}

	for step := 0; step < 10000; step++ {
		if request := sender.PollFile(); request != nil {
			end := int(request.Offset) + request.Len
			if end > len(payload) {
				end = len(payload)
			}
			if err := sender.FeedFile(payload[request.Offset:end]); err != nil {
				t.Fatal(err)
			}
		}
		if outgoing := sender.DrainOutgoing(); len(outgoing) > 0 {
			if senderSessionDone && bytes.Equal(outgoing, []byte("OO")) {
				sawOverAndOut = true
			} else if _, err := receiver.FeedIncoming(outgoing); err != nil {
				t.Fatal(err)
			}
		}
		if data := receiver.DrainFile(); len(data) > 0 {
			received = append(received, data...)
		}
		for event := receiver.PollEvent(); event != ""; event = receiver.PollEvent() {
			switch event {
			case ReceiverFileStart:
				receiverStarted = true
				receiverName = receiver.FileName()
			case ReceiverFileComplete:
				receiverCompleted = true
			case ReceiverSessionComplete:
				receiverSessionDone = true
			}
		}
		if outgoing := receiver.DrainOutgoing(); len(outgoing) > 0 {
			if _, err := sender.FeedIncoming(outgoing); err != nil {
				t.Fatal(err)
			}
		}
		for event := sender.PollEvent(); event != ""; event = sender.PollEvent() {
			switch event {
			case SenderFileComplete:
				senderFileDone = true
				if err := sender.FinishSession(); err != nil {
					t.Fatal(err)
				}
			case SenderSessionComplete:
				senderSessionDone = true
			}
		}
		if receiverSessionDone && senderSessionDone && sawOverAndOut {
			if !bytes.Equal(received, payload) {
				t.Fatalf("received payload mismatch: got %d bytes, want %d", len(received), len(payload))
			}
			if receiverName != name {
				t.Fatalf("receiver name = %q, want %q", receiverName, name)
			}
			if !receiverStarted || !receiverCompleted || !senderFileDone {
				t.Fatalf("missing events: start=%v receiverComplete=%v senderFileDone=%v",
					receiverStarted, receiverCompleted, senderFileDone)
			}
			return
		}
	}
	t.Fatal("round trip did not complete full ZFIN + OO handshake")
}

func TestSenderHandlesZskipAndCompletesSession(t *testing.T) {
	sender := NewSender(false)
	_ = sender.DrainOutgoing()
	zrinit := createZrinit(SubpacketMaxSize, ZrinitCANFDX|ZrinitCANOVIO|ZrinitCANFC32).Encode()
	if _, err := sender.FeedIncoming(zrinit); err != nil {
		t.Fatal(err)
	}
	if err := sender.StartFile("existing.txt", 16); err != nil {
		t.Fatal(err)
	}
	if zfile := sender.DrainOutgoing(); len(zfile) == 0 {
		t.Fatal("expected ZFILE outgoing bytes")
	}

	zskip := NewHeader(EncodingZHEX, FrameZSKIP).Encode()
	if _, err := sender.FeedIncoming(zskip); err != nil {
		t.Fatal(err)
	}
	if got := sender.PollEvent(); got != SenderFileSkipped {
		t.Fatalf("PollEvent() = %q, want %q", got, SenderFileSkipped)
	}
	if err := sender.FinishSession(); err != nil {
		t.Fatal(err)
	}
	if zfin := sender.DrainOutgoing(); len(zfin) == 0 {
		t.Fatal("expected ZFIN after FinishSession")
	}
	if _, err := sender.FeedIncoming(NewHeader(EncodingZHEX, FrameZFIN).Encode()); err != nil {
		t.Fatal(err)
	}
	if got := sender.PollEvent(); got != SenderSessionComplete {
		t.Fatalf("PollEvent() = %q, want %q", got, SenderSessionComplete)
	}
	if oo := sender.DrainOutgoing(); !bytes.Equal(oo, []byte("OO")) {
		t.Fatalf("DrainOutgoing() = %q, want OO", oo)
	}
}

func TestReceiverHandlesImmediateZfinAtSessionBegin(t *testing.T) {
	receiver := NewReceiver()
	_ = receiver.DrainOutgoing()
	if _, err := receiver.FeedIncoming(NewHeader(EncodingZHEX, FrameZFIN).Encode()); err != nil {
		t.Fatal(err)
	}
	if got := receiver.PollEvent(); got != ReceiverSessionComplete {
		t.Fatalf("PollEvent() = %q, want %q", got, ReceiverSessionComplete)
	}
	if reply := receiver.DrainOutgoing(); len(reply) == 0 {
		t.Fatal("expected ZFIN reply from receiver")
	}
}

func TestRemoteCanSequenceAbortsTransfer(t *testing.T) {
	sender := NewSender(false)
	_, err := sender.FeedIncoming(bytes.Repeat([]byte{ZDLE}, 5))
	if !errors.Is(err, ErrRemoteAborted) {
		t.Fatalf("expected ErrRemoteAborted, got %v", err)
	}
}

func TestUnzdleHandlesHighControlBytes(t *testing.T) {
	for raw := byte(0x80); raw <= 0x9f; raw++ {
		escaped := raw ^ 0x40
		if got := unzdle(escaped); got != raw {
			t.Fatalf("unzdle(0x%02x) = 0x%02x, want 0x%02x", escaped, got, raw)
		}
	}
}
