package main

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ykfq/goterm/internal/encode"
	"github.com/ykfq/goterm/internal/sshtest"
	"github.com/ykfq/goterm/internal/sshtest/lrzsz"
	"github.com/ykfq/goterm/internal/sshx"
	"github.com/ykfq/goterm/internal/zmodem"
)

// lrzszServer starts the fake SSH host whose shell answers rz/sz, and returns
// its address and the directory both ends share.
func lrzszServer(t *testing.T) (host string, port int, dir string) {
	t.Helper()
	dir = t.TempDir()
	srv, err := sshtest.New(sshtest.Options{
		User:     "tester",
		Password: "lrzsz-pass",
		Shell:    lrzsz.Shell{Dir: dir}.Run,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	h, p, err := net.SplitHostPort(srv.Addr())
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	return h, n, dir
}

// dialLrzsz connects a session to the fake host.
func dialLrzsz(t *testing.T, host string, port int) *sshx.Session {
	t.Helper()
	app, err := NewApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close() })
	sess, err := app.mgr.Connect(sshx.Config{
		Host: host, Port: port, User: "tester", Password: "lrzsz-pass",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close() })
	return sess
}

// drain keeps the terminal side reading: the filter draws into that stream, and
// an unread pipe would stall the session.
func drain(conn interface{ Read([]byte) (int, error) }) *syncBuffer {
	var mu syncBuffer
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := conn.Read(buf)
			if n > 0 {
				mu.Write(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	return &mu
}

// TestLrzszUpload goes `rz` on the remote, picks the file through the chooser,
// and checks the bytes land on the peer.
func TestLrzszUpload(t *testing.T) {
	host, port, dir := lrzszServer(t)
	source := filepath.Join(t.TempDir(), "upload.txt")
	payload := bytes.Repeat([]byte("lrzsz upload "), 700)
	if err := os.WriteFile(source, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	sess := dialLrzsz(t, host, port)
	conn, err := newTransferConn(sess, encode.UTF8, fixedChooser{dir: dir, upload: []string{source}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	screen := drain(conn)

	if _, err := conn.Write([]byte("rz\r")); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "upload.txt")
	deadline := time.Now().Add(30 * time.Second)
	lastReport := time.Now()
	for time.Now().Before(deadline) {
		got, err := os.ReadFile(target)
		if err == nil && bytes.Equal(got, payload) {
			waitTransferEnd(t, sess)
			time.Sleep(100 * time.Millisecond)
			out := string(screen.Bytes())
			if !strings.Contains(out, "Sent 1 file/directory") || !strings.Contains(out, "- upload.txt") {
				t.Fatalf("the finished upload does not name the file: %q", lastBytes(out, 300))
			}
			return
		}
		if time.Since(lastReport) > 2*time.Second {
			lastReport = time.Now()
			t.Logf("waiting: session %s, queue %d, screen %q", sess.Info().Status, sess.OutputQueueDepth(), screen.Bytes())
		}
		time.Sleep(50 * time.Millisecond)
	}
	got, err := os.ReadFile(target)
	sessInfo := sess.Info()
	t.Fatalf("upload did not arrive: %d bytes, err %v, want %d; terminal saw %q; session %+v",
		len(got), err, len(payload), screen.Bytes(), sessInfo)
}

// TestLrzszDownload goes `sz` on the remote and checks the file arrives in the
// folder the chooser picked.
func TestLrzszDownload(t *testing.T) {
	host, port, dir := lrzszServer(t)
	payload := bytes.Repeat([]byte("lrzsz download "), 700)
	if err := os.WriteFile(filepath.Join(dir, "remote.bin"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	downloads := t.TempDir()

	sess := dialLrzsz(t, host, port)
	conn, err := newTransferConn(sess, encode.UTF8, fixedChooser{dir: downloads})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	screen := drain(conn)

	if _, err := conn.Write([]byte("sz remote.bin\r")); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(downloads, "remote.bin")
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		got, err := os.ReadFile(target)
		if err == nil && bytes.Equal(got, payload) {
			waitTransferEnd(t, sess)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	got, err := os.ReadFile(target)
	t.Fatalf("download did not arrive: %d bytes, err %v, want %d; terminal saw %q",
		len(got), err, len(payload), screen.Bytes())
}

var _ = errors.New
var _ = zmodem.ErrCanceled

// TestLrzszCancelReleasesTheRemote is the "sz got stuck" regression. Dismissing
// the folder dialog has to say so on the wire: a remote sz left waiting for the
// ZRINIT that never comes keeps its shell behind it with the terminal in raw
// mode, so Ctrl+C and Enter both land in a protocol read and only closing the
// tab got out.
func TestLrzszCancelReleasesTheRemote(t *testing.T) {
	host, port, dir := lrzszServer(t)
	if err := os.WriteFile(filepath.Join(dir, "give.txt"), []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	sess := dialLrzsz(t, host, port)
	conn, err := newTransferConn(sess, encode.UTF8, fixedChooser{dir: dir, refuse: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	screen := drain(conn)
	// The highlight layer decorates what the shell prints, so the test reads
	// the screen the way a person would: the words, without the colour codes.
	plain := func() string { return stripPasteControl(string(screen.Bytes())) }

	if _, err := conn.Write([]byte("sz give.txt\r")); err != nil {
		t.Fatal(err)
	}
	if !waitFor(t, 20*time.Second, func() bool { return strings.Contains(plain(), "canceled") }) {
		t.Fatalf("the canceled download was never reported on the wire: screen=%q", plain())
	}

	// The prompt is the proof that matters: the remote's sz exited instead of
	// waiting, so the shell behind it takes commands again. Wait for the exit
	// before typing at it — a key typed while sz still owns the tty is read as
	// protocol, which is exactly the bug this test is about.
	if !waitFor(t, 20*time.Second, func() bool { return strings.Contains(plain(), "sz done") }) {
		t.Fatalf("the remote's sz never left the protocol after the cancel: screen=%q", plain())
	}
	if _, err := conn.Write([]byte("ping\r")); err != nil {
		t.Fatal(err)
	}
	if !waitFor(t, 20*time.Second, func() bool { return strings.Contains(plain(), "unknown command") }) {
		t.Fatalf("the session stayed behind a canceled sz: screen=%q", plain())
	}
}

// waitFor polls cond until it holds or the wait runs out.
func waitFor(t *testing.T, wait time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return cond()
}

// TestZmodemCancelIsTheCharactersLRZSZHears: the cancel is ten CAN characters
// and ten backspaces, which is what lrzsz itself writes when it gives up.
//
// ZABORT and ZFIN were the obvious choice, and against a real `sz` still waiting
// for a receiver they did nothing: measured with lrzsz 0.12.20 it re-sent its
// ZRQINIT every second and never read them as an abort. The CAN characters stop
// it at once, and the parser here reads them back the same way.
func TestZmodemCancelIsTheCharactersLRZSZHears(t *testing.T) {
	cancel := zmodem.Cancel()
	if len(cancel) < 10 {
		t.Fatalf("cancel is %d bytes: %q", len(cancel), cancel)
	}
	for i := 0; i < 10; i++ {
		if cancel[i] != 0x18 {
			t.Fatalf("cancel byte %d is %#x, want CAN (0x18): %q", i, cancel[i], cancel)
		}
	}
	for i := 10; i < len(cancel); i++ {
		if cancel[i] != 0x08 {
			t.Fatalf("cancel byte %d is %#x, want a backspace: %q", i, cancel[i], cancel)
		}
	}

	// And a peer of ours reads it as a cancel, not as line noise to wait past.
	if _, err := zmodem.NewReader(bytes.NewReader(cancel)).Next(); !errors.Is(err, zmodem.ErrCanceled) {
		t.Fatalf("our own parser made %v of the cancel, want ErrCanceled", err)
	}
}

// TestARealSZAnnouncesADownload: lrzsz's sz opens by printing "rz" and then
// announcing with a ZRQINIT whose four argument bytes are zero. Both captures
// below are from lrzsz 0.12.20 over a pty.
//
// Reading "has arguments" as "an rz waits" is what showed the upload dialog —
// the file-open one — to a user who had just typed sz.
func TestARealSZAnnouncesADownload(t *testing.T) {
	sz := []byte("rz\r**\x18B00000000000000\r\x8a\x11")
	at := bytes.Index(sz, []byte("**"))
	if at < 0 {
		t.Fatalf("no frame in the capture: %q", sz)
	}
	if upload, _ := (&lrzszPeer{stream: bytes.NewReader(nil)}).accept(sz[at:]); upload {
		t.Fatal("a real sz announce was read as an rz: that is the file-open dialog the user got")
	}

	rz := []byte("rz waiting to receive.**\x18B0100000023be50\r\x8a\x11")
	at = bytes.Index(rz, []byte("**"))
	if at < 0 {
		t.Fatalf("no frame in the capture: %q", rz)
	}
	if upload, _ := (&lrzszPeer{stream: bytes.NewReader(nil)}).accept(rz[at:]); !upload {
		t.Fatal("a real rz announce was not read as an upload")
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// TestLrzszUploadSurvivesARigidPeer sends a file bigger than one window to a
// receiver that behaves like lrzsz's rz instead of like our own code: it wants
// the descriptor to declare the size, every window to arrive at the offset it
// asked for, and a ZCRCR for each window before it reads the next.
//
// The mirror-image tests above cannot show any of this, because both halves of
// them are ours. With the frames this code used to write — no offset, a
// descriptor of "0 0", ZCRCG windows acknowledged by a ZACK that real rz never
// sends — the transfer stops after the first window and the file never lands.
func TestLrzszUploadSurvivesARigidPeer(t *testing.T) {
	host, port, dir := lrzszServer(t)
	source := filepath.Join(t.TempDir(), "hundred-k.bin")
	payload := bytes.Repeat([]byte("0123456789abcdef"), 1024*7) // 114688 bytes: four windows
	if err := os.WriteFile(source, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	sess := dialLrzsz(t, host, port)
	conn, err := newTransferConn(sess, encode.UTF8, fixedChooser{dir: dir, upload: []string{source}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	screen := drain(conn)

	if _, err := conn.Write([]byte("rzstrict\r")); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "hundred-k.bin")
	if !waitFor(t, 45*time.Second, func() bool {
		got, err := os.ReadFile(target)
		return err == nil && bytes.Equal(got, payload)
	}) {
		got, _ := os.ReadFile(target)
		t.Fatalf("a rigid rz never took the file: %d of %d bytes; screen=%q",
			len(got), len(payload), plainOf(screen))
	}
}

// plainOf is what the terminal saw, without the colour codes the highlight
// layer injects into the shell's own words.
func plainOf(b *syncBuffer) string {
	s := stripPasteControl(string(b.Bytes()))
	if len(s) > 600 {
		s = s[len(s)-600:]
	}
	return s
}

// A finished transfer must hand the stream back. While it holds it the idle
// keystroke stands down, so a flag left set is a session that can never be kept
// alive again — which is exactly what happened when it was set once, at connect.
func waitTransferEnd(t *testing.T, sess *sshx.Session) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !sess.Transferring() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the session is still marked busy after the transfer ended")
}

// TestLrzszTailAfterATransferStartsNothing: the frame a peer sends once its
// transfer is over is the goodbye, not the start of the next one. Read as one,
// the tail of a finished upload put the "choose a folder to save into" dialog
// back on screen seconds after the upload had reported complete.
func TestLrzszTailAfterATransferStartsNothing(t *testing.T) {
	p := newLrzszPeer(&transferConn{})
	p.quiet = time.Now().Add(settleQuiet) // as run() leaves it after a transfer
	tail := append([]byte{}, hexFrameForTest(zmodem.ZFIN, nil)...)
	if p.feed(tail) {
		t.Fatal("the tail of a finished transfer started a new one")
	}
	if at := zmodem.Scan(tail); at != 0 {
		t.Fatalf("the test's own frame is not a frame: %q", tail)
	}
	if line := drawn(t, p); len(line) != 0 {
		t.Fatalf("protocol bytes reached the terminal: %q", line)
	}
}

// hexFrameForTest writes a frame the way a peer does, so the filter has
// something real to recognise.
func hexFrameForTest(typ byte, args []byte) []byte {
	body := append([]byte{typ}, args...)
	for len(body) < 5 {
		body = append(body, 0)
	}
	crc := zmodem.CRC16(body)
	out := append([]byte("**\x18B"), body...)
	out = append(out, byte(crc>>8), byte(crc), '\r', '\x8a', 0x11)
	return out
}

// TestAFailedUploadKeepsItsExchange: on someone else's server the protocol
// bytes are the only evidence of why a transfer broke, and they never reach the
// screen. A failure writes them under the data directory's logs folder and says
// where, so the next report is a file rather than "it does not work".
func TestAFailedUploadKeepsItsExchange(t *testing.T) {
	t.Setenv("GOTERM_DIR", t.TempDir())
	p := newLrzszPeer(&transferConn{})
	p.traceLine("-> ZFILE \"a.sh\" 12 bytes")
	p.traceLine("<- ZRPOS off=0 n=0 end=\x00")
	p.traceLine("-> ZDATA off=0 n=12 end=h")
	p.traceLine("<- ZRPOS off=0 n=0 end=\x00")

	path, err := p.writeTrace(errors.New("the peer would not take the file"))
	if err != nil {
		t.Fatalf("write the trace: %v", err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the trace is not readable: %v", err)
	}
	for _, want := range []string{"# lrzsz: the peer would not take the file", "ZFILE", "ZDATA", "ZRPOS off=0"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("the trace is missing %q:\n%s", want, body)
		}
	}
	if filepath.Base(filepath.Dir(path)) != "logs" {
		t.Fatalf("the trace went to %s, not the logs folder", path)
	}
	// A second failure starts a fresh record rather than repeating the first.
	if len(p.trace) != 0 {
		t.Fatalf("the trace was kept after being written: %v", p.trace)
	}
}

// TestTypingClearsAFailedTransferHoldOff: after a broken transfer the peer is
// held off so its leftover frames cannot open a file dialog. The user typing is
// the one thing that must end that, or their retry is swallowed.
func TestTypingClearsAFailedTransferHoldOff(t *testing.T) {
	conn := &transferConn{}
	conn.peer = newLrzszPeer(conn)
	inR, inW := io.Pipe()
	conn.inW = inW
	go func() { _, _ = io.Copy(io.Discard, inR) }()

	conn.peer.quiet = time.Now().Add(failedQuiet)
	if _, err := conn.Write([]byte("rz\r")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if at := conn.peer.quietAt(); !at.IsZero() {
		t.Fatalf("typing left the hold-off until %v", at)
	}
}

// TestTheBarSurvivesAGB18030Remote: a bar is this program's own text, and it
// reaches the terminal through the decoder for the remote's charset. Written as
// UTF-8 to a GB18030 session its blocks come back as CJK soup, which looks
// exactly like a transfer with no bar at all.
func TestTheBarSurvivesAGB18030Remote(t *testing.T) {
	host, port, dir := lrzszServer(t)
	payload := bytes.Repeat([]byte("x"), 400000)
	if err := os.WriteFile(filepath.Join(dir, "big.bin"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	downloads := t.TempDir()
	sess := dialLrzsz(t, host, port)
	conn, err := newTransferConn(sess, encode.GB18030, fixedChooser{dir: downloads})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	screen := drain(conn)
	if _, err := conn.Write([]byte("sz big.bin\r")); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(downloads, "big.bin")
	deadline := time.Now().Add(30 * time.Second)
	barDuring := false
	for time.Now().Before(deadline) {
		if bytes.Contains(screen.Bytes(), []byte("\x1b[?25l")) {
			barDuring = true
		}
		if st, err := os.Stat(target); err == nil && st.Size() == int64(len(payload)) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !barDuring {
		t.Fatal("no bar reached the screen while the download was running")
	}
	time.Sleep(200 * time.Millisecond)
	out := string(screen.Bytes())
	if !strings.Contains(out, "Saved 1 file/directory to "+downloads) || !strings.Contains(out, "- big.bin") {
		t.Fatalf("the finished download does not list the file: %q", lastBytes(out, 300))
	}
	if !strings.Contains(out, "█") {
		t.Fatalf("the bar never reached the screen intact: %q", lastBytes(out, 200))
	}
	if strings.Contains(out, "鈻") {
		t.Fatalf("the bar was decoded as if it were remote text: %q", lastBytes(out, 200))
	}
}

// lastBytes is the last n characters of s, for a failure message.
func lastBytes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}

// TestAFarewellIsNotPrinted: sz answers a farewell with the two characters "OO",
// and printed they sat in front of the prompt.
func TestAFarewellIsNotPrinted(t *testing.T) {
	p := newLrzszPeer(&transferConn{})
	p.quiet = time.Now().Add(settleQuiet)
	p.feed([]byte("OO$ "))
	if got := drawn(t, p); got != "$ " {
		t.Fatalf("the farewell was printed: %q", got)
	}
	// Split across two chunks, which is how it arrives on a real session.
	p.quiet = time.Now().Add(settleQuiet)
	if p.feed([]byte("O")) {
		t.Fatal("half a farewell started a transfer")
	}
	p.feed([]byte("O$ "))
	if got := drawn(t, p); got != "$ " {
		t.Fatalf("a farewell split across chunks was printed: %q", got)
	}
}
