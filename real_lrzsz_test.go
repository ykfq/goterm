package main

// The lrzsz protocol as a real lrzsz speaks it.
//
// Every other test of this code drives our own sender with our own receiver, or
// with fakes written to the same reading of the protocol — and for a year that
// reading was wrong in ways only a peer that does not share them can show:
// six-byte ZRINIT arguments, frame types numbered 2/3/4 instead of 4/10/11,
// header words written big endian, checksums that left out the frame type and
// the subframe's kind byte. Both peers agreed with each other and no real
// `sz` or `rz` would transfer a byte.
//
// These tests run the installed lrzsz against our half over a pty (`script`
// gives the child one and hands us its ends). They skip where lrzsz or script
// is missing, which is every CI image, so they are not the gate — they are the
// check to run on a machine that has the real thing.

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/ykfq/goterm/internal/zmodem"
)

// ptyCmd runs a shell command on a pseudo terminal and returns the ends we
// write to and read from.
func ptyCmd(t *testing.T, dir, command string) (io.WriteCloser, io.ReadCloser) {
	t.Helper()
	if _, err := exec.LookPath("script"); err != nil {
		t.Skip("no script(1) to make a pty")
	}
	cmd := exec.Command("script", "-qfec", command, "/dev/null")
	cmd.Dir = dir
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin: %v", err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Skipf("script: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	return in, out
}

// announce reads until the peer's first frame is in hand and parses it, the way
// the transfer filter does when it decides who is sending.
func announce(t *testing.T, out io.Reader) (io.Reader, *zmodem.Frame) {
	t.Helper()
	buf := make([]byte, 4096)
	seen := []byte{}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		n, err := out.Read(buf)
		seen = append(seen, buf[:n]...)
		if at := bytes.Index(seen, []byte("**\x18")); at >= 0 {
			f, rest, err := zmodem.ParseFirst(seen[at:], out)
			if err != nil {
				t.Fatalf("parse the announce: %v", err)
			}
			return &bufferedStream{head: rest, rest: out}, f
		}
		if err != nil {
			break
		}
	}
	t.Fatalf("the peer never announced: %q", seen)
	return nil, nil
}

// TestRealSZDownloadsToTheChosenFolder runs a real sz against our receiver.
func TestRealSZDownloadsToTheChosenFolder(t *testing.T) {
	if _, err := exec.LookPath("sz"); err != nil {
		t.Skip("no sz")
	}
	// Past one subpacket by a long way: a real sz puts the whole file in one
	// frame of 1024-byte ZCRCG subpackets, and a receiver that stops at the
	// first of them saves 1024 bytes of a file of any size.
	want := variedBytes(320000)
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "give.txt"), want, 0o644); err != nil {
		t.Fatal(err)
	}
	in, out := ptyCmd(t, src, "sz give.txt")
	stream, f := announce(t, out)
	if f.Type != zmodem.ZRQINIT {
		t.Fatalf("sz announced type %d, want ZRQINIT", f.Type)
	}
	if !f.Bare() {
		t.Fatalf("sz's announce carries arguments; it is a download, not a request to send")
	}

	dst := t.TempDir()
	rcv := &zmodem.Receiver{In: stream, Out: in, Dir: dst}
	done := make(chan struct{})
	var names []string
	var err error
	go func() { names, err = rcv.Receive(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("the download never finished: our ZRINIT was not taken by a real sz")
	}
	if err != nil {
		t.Fatalf("receive: %v", err)
	}
	if len(names) != 1 || filepath.Base(names[0]) != "give.txt" {
		t.Fatalf("saved %v, want give.txt", names)
	}
	body, readErr := os.ReadFile(filepath.Join(dst, "give.txt"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(body, want) {
		t.Fatalf("the download holds %d bytes of the %d sent", len(body), len(want))
	}
}

// variedBytes is a payload of every byte value, including the ones ZMODEM has to
// escape (0x18, and XON/XOFF) and the ones a text-shaped test never reaches.
func variedBytes(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte(i * 7)
	}
	return out
}

// TestRealRZTakesAnUpload runs a real rz against our sender.
func TestRealRZTakesAnUpload(t *testing.T) {
	if _, err := exec.LookPath("rz"); err != nil {
		t.Skip("no rz")
	}
	dir := t.TempDir()    // where rz writes
	srcDir := t.TempDir() // where the file to send lives
	// Big enough for many subpackets, and with a timestamp rz has to read out of
	// our descriptor: written in decimal it arrives as 1970-01-01 08:00:15.
	want := variedBytes(200000)
	src := filepath.Join(srcDir, "send.txt")
	if err := os.WriteFile(src, want, 0o644); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2021, 6, 15, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(src, when, when); err != nil {
		t.Fatal(err)
	}
	in, out := ptyCmd(t, dir, "rz")
	stream, f := announce(t, out)
	if f.Type != zmodem.ZRINIT {
		t.Fatalf("rz announced type %d, want ZRINIT", f.Type)
	}

	files, err := zmodem.ReadPaths([]string{src})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		s := &zmodem.Sender{In: stream, Out: in}
		done <- s.SendAfterAsk(files)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("send: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the upload never finished: a real rz would not take our frames")
	}
	body, err := os.ReadFile(filepath.Join(dir, "send.txt"))
	if err != nil {
		t.Fatalf("rz wrote nothing: %v", err)
	}
	if !bytes.Equal(body, want) {
		t.Fatalf("rz wrote %d bytes of the %d sent", len(body), len(want))
	}
	st, err := os.Stat(filepath.Join(dir, "send.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if got := st.ModTime().UTC(); !got.Equal(when) {
		t.Fatalf("rz recorded the mtime as %v, want %v", got, when)
	}
}
