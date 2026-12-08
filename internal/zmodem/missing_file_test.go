package zmodem

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestAPeerThatGivesUpBeforeAFile: the bytes a real sz writes for a file it
// cannot open (captured from lrzsz 0.12.20 over a pty) are an announcement, one
// line of plain text, then ten CAN characters. Read as noise, the cancel left a
// receiver waiting for a file that was never coming — the sz that hung.
func TestAPeerThatGivesUpBeforeAFile(t *testing.T) {
	stream := append([]byte("rz\r**\x18B00000000000000\r\x8a\x11"), []byte("sz: cannot open nosuchfile.bin: No such file or directory\n")...)
	stream = append(stream, bytes.Repeat([]byte{0x18}, 10)...)
	stream = append(stream, []byte("\b\b\b\b")...)

	pipe := newMemPipe()
	pipe.Write(stream)
	pipe.Close()
	var out bytes.Buffer
	var noise []byte
	rcv := &Receiver{In: pipe, Out: &out, Dir: t.TempDir()}
	rcv.OnNoise = func(b []byte) { noise = append(noise, b...) }
	done := make(chan error, 1)
	go func() {
		_, err := rcv.Receive()
		done <- err
	}()
	select {
	case err := <-done:
		if !strings.Contains(string(noise), "cannot open") {
			t.Fatalf("the peer's reason was swallowed: %q", noise)
		}
		if !errors.Is(err, ErrCanceled) {
			t.Fatalf("want a cancel, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the receiver waits for a file the peer said it could not open")
	}
}
