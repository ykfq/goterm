package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mattn/go-runewidth"
	"github.com/trzsz/trzsz-go/trzsz"

	"github.com/ykfq/goterm/internal/appdir"
	"github.com/ykfq/goterm/internal/encode"
	"github.com/ykfq/goterm/internal/highlight"
	"github.com/ykfq/goterm/internal/settings"
	"github.com/ykfq/goterm/internal/sshx"
	"github.com/ykfq/goterm/internal/zmodem"
)

// transferConn sits between the terminal and the SSH session and gives it two
// transfer protocols:
//
//	terminal writes -> inW/inR -> trzsz filter -> SSH
//	SSH -> trzsz filter -> outW/outR -> lrzsz peel-off -> decode -> highlight -> terminal
//
// trzsz (trz/tsz) is trzsz-go's own filter: it sniffs the banner, speaks the
// protocol and draws its progress bar into the stream. lrzsz (rz/sz) is
// GoTerm's own ZMODEM peer (internal/zmodem), because trzsz-go's ZMODEM
// support shells out to a local rz/sz binary that a pure-Go build does not
// have — and when that binary is missing the library silently swallows the
// protocol, losing the download. So the filter is left with ZMODEM disabled
// and our receiver peels ZMODEM frames off the filter's output instead.
// Both protocols ask the same Chooser for folders and files, so a server that
// has only lrzsz gets the same transfer experience as one that has trzsz.
type transferConn struct {
	sess *sshx.Session
	raw  io.ReadCloser

	inR  *io.PipeReader
	inW  *io.PipeWriter
	outR *io.PipeReader
	outW *io.PipeWriter

	peer   *lrzszPeer
	dec    *decodingReader
	enc    encode.Name
	hl     *highlight.Reader
	filter *trzsz.TrzszFilter

	// tick is told when output flows, so the tab bar can mark other tabs.
	tick func()

	chooser Chooser
	// notice reports a transfer problem to the status bar.
	notice func(string)
	// askDownload runs the folder dialog before a typed tsz reaches the shell.
	askDownload func() bool
	// typed is the line being typed, kept to recognise a submitted tsz.
	typed []byte

	// writeMu serializes writes to the session with its close.
	writeMu sync.Mutex

	closeOnce sync.Once
}

// Chooser is the dialog layer transfers need. The app implements it with
// native dialogs; tests implement it with fixed answers.
type Chooser interface {
	// ChooseDownloadFolder returns the folder a download lands in. suggested
	// is where the dialog should open.
	ChooseDownloadFolder(suggested string) (string, error)
	// ChooseUpload returns local paths for an upload. dirOnly asks for a
	// folder instead of files (a recursive send).
	ChooseUpload(dirOnly bool) ([]string, error)
	// DefaultDownloadFolder returns the folder a transfer lands in without
	// asking. It must never open a dialog: the terminal calls it on connect.
	DefaultDownloadFolder() (string, error)
}

// sessionIn is the filter's view of the remote PTY's input: the normal path
// from typed bytes to the server. It is an io.WriteCloser so the filter can
// close it on shutdown; closing only releases this adapter, not the session.
// sessionIn is the session's input, as the filter and the transfer protocols
// write it. mu, when there is one, is the connection's writer lock: closing the
// session takes it too, so a close cannot land in the middle of a write (the
// SSH channel's close and its write are not synchronized with each other).
type sessionIn struct {
	sess *sshx.Session
	mu   *sync.Mutex
}

func (w sessionIn) Write(p []byte) (int, error) {
	if w.mu != nil {
		w.mu.Lock()
		defer w.mu.Unlock()
	}
	if err := w.sess.Write(p); err != nil {
		return 0, err
	}
	return len(p), nil
}
func (sessionIn) Close() error { return nil }

// serverInput is the transfer's path to the server. During a ZMODEM or trzsz
// conversation the peer writes protocol bytes straight to it, and the filter
// must not close it: the session outlives the transfer.
type serverInput struct{ sess *sshx.Session }

func (w serverInput) Write(p []byte) (int, error) {
	if err := w.sess.Write(p); err != nil {
		return 0, err
	}
	return len(p), nil
}
func (serverInput) Close() error { return nil }

// lrzszPeer peels ZMODEM frames off the terminal-bound stream. Between
// transfers it is a pass-through with a few bytes of look-ahead, so a frame
// start split across two reads is still recognised.
type lrzszPeer struct {
	c *transferConn

	mu     sync.Mutex
	carry  []byte // a possible frame start, held back
	relay  []byte // bytes for the terminal, in order
	active bool
	closed bool
	err    error
	done   chan struct{} // closed when a transfer ends
	ready  chan struct{} // nudges Read after feed, transfer end or close
	// stream is the protocol layer's source while a transfer runs. It starts
	// as the filter's output and is wrapped once the opening frame is peeked
	// at, so the peer continues exactly where the peek stopped.
	stream io.Reader

	// progressLen is the last line drawn, for in-place redraw.
	progressLen int
	// barFile, barStart and barDone are the file the bar is showing and what it
	// has moved since the bar appeared: the speed and the time left are read
	// from them, not from the whole transfer.
	barOn    bool
	barFile  int
	barStart time.Time
	barDone  int64
	// barAt is when the line was last drawn: trzsz redraws at most five times a
	// second, and a fast transfer would otherwise re-format it thousands of times.
	barAt time.Time
	// quiet runs until a canceled transfer's goodbye may still arrive. Taking
	// over again inside that window would answer the dead session's ZFIN with a
	// fresh file dialog.
	quiet time.Time
	// noise counts what this transfer relayed of the peer's text, against
	// maxNoise.
	noise int
	// trace is what the last transfer said to its peer and heard back, kept in
	// case it fails: on someone else's server the bytes are the only evidence.
	trace []string
}

func newLrzszPeer(c *transferConn) *lrzszPeer {
	return &lrzszPeer{c: c, done: make(chan struct{}), ready: make(chan struct{}, 1), stream: c.outR}
}

func newTransferConn(s *sshx.Session, enc encode.Name, chooser Chooser) (*transferConn, error) {
	// We are not a Windows console: the bytes on this pipe are the raw PTY
	// stream, so trzsz must use its plain line protocol. Without this the
	// library applies console echo/newline fixups meant for a local ConPTY.
	trzsz.SetAffectedByWindows(false)
	raw, err := s.AttachOutput()
	if err != nil {
		return nil, err
	}
	// The session is *not* in a transfer here: this connection lives for the
	// whole session and only carries transfers between them. Marking it now —
	// which is what this used to do — turns the idle keystroke off for the rest
	// of the tab's life, silently, and that is a session that gets logged out
	// with the feature apparently on. The flag is set from the two places that
	// actually know a transfer is running: trzsz's own callback, and the lrzsz
	// peer when it takes the stream.
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &transferConn{
		sess:    s,
		raw:     raw,
		inR:     inR,
		inW:     inW,
		outR:    outR,
		outW:    outW,
		chooser: chooser,
		enc:     enc,
	}
	// tsz is asked the same folder question sz asks. The question is asked on
	// the way *out* of the terminal — the Enter that submits a `tsz ...` line
	// waits for the answer — because the library decides where a download lands
	// the instant it sees the remote's marker, with no hook in between. Pausing
	// the byte stream instead was measured to break trzsz-go's handshake on some
	// timings, so nothing here touches the protocol.
	filterReady := make(chan struct{})
	var flt *trzsz.TrzszFilter
	c.askDownload = func() bool {
		if chooser == nil {
			return true
		}
		dir, err := chooser.ChooseDownloadFolder("")
		if err != nil || strings.TrimSpace(dir) == "" {
			return false
		}
		select {
		case <-filterReady:
		case <-time.After(2 * time.Second):
		}
		if flt != nil {
			flt.SetDefaultDownloadPath(dir)
		}
		return true
	}
	c.peer = newLrzszPeer(c)
	c.dec = newDecodingReader(c.peer, enc)
	c.hl = highlight.NewReader(c.dec)
	go c.peer.pump()
	// trzsz-go's documented topology: terminal -> inW -> filter -> SSH, and
	// SSH -> filter -> outW -> outR -> terminal. The session has one reader,
	// the filter; the peer peels ZMODEM frames off before the terminal sees
	// them. ZMODEM stays off in the library: it would run a local rz/sz we do
	// not ship, and swallow the protocol when it is missing. The peer handles
	// lrzsz in Go instead.
	c.filter = trzsz.NewTrzszFilter(inR, outW, sessionIn{s, &c.writeMu}, raw, trzsz.TrzszOptions{
		TerminalColumns: 100,
	})
	c.filter.SetTransferStateCallback(func(transferring bool) {
		s.SetTransferring(transferring)
	})
	flt = c.filter
	close(filterReady)
	// trzsz needs a default landing folder before it can accept a tsz, but
	// asking for one here would pop a modal dialog on every connect. Use the
	// configured downloads folder; a transfer only asks the user when it has
	// no default to fall back on.
	if chooser != nil {
		if dir, err := chooser.DefaultDownloadFolder(); err == nil && dir != "" {
			c.filter.SetDefaultDownloadPath(dir)
		}
	}
	return c, nil
}

func (c *transferConn) Read(p []byte) (int, error) {
	n, err := c.hl.Read(p)
	if n > 0 && c.tick != nil {
		c.tick()
	}
	return n, err
}

// SetHighlight turns keyword colouring on or off for this tab without
// rebuilding the terminal or the SSH session.
func (c *transferConn) SetHighlight(on bool) { c.hl.SetEnabled(on) }

// SetWords pushes the user's custom highlight keywords to this tab's stream,
// effective from the next line and without rebuilding anything.
func (c *transferConn) SetWords(words []string) { c.hl.SetWords(words) }

// SetPatterns applies the rules imported from a MobaXterm syntax file.
func (c *transferConn) SetPatterns(rules []settings.PatternRule) { c.hl.SetPatterns(rules) }

// SetEncoding switches the remote-output decoder without rebuilding the
// terminal. A character split across the switch can be lost; the next one
// decodes with the new setting.
func (c *transferConn) SetEncoding(name encode.Name) { c.dec.SetEncoding(name) }

// Write sends terminal input through the trzsz filter, which turns a typed
// `trz`/`tsz` into an upload and otherwise forwards the bytes to SSH.
// Write carries the terminal's keystrokes to the session, with one addition: a
// submitted `tsz ...` line waits here for the folder question, so a trzsz
// download lands where the user said instead of in the folder recorded at
// connect time — the same question sz asks.
//
// Holding the Enter is the only quiet place this fits. trzsz-go picks the
// landing folder the instant the remote's marker arrives, with no hook in
// between, and pausing the byte stream ahead of that marker was measured to
// break its handshake. The keystroke is ours to hold: no protocol is in flight
// while a line sits unsent.
//
// Saying no leaves the command sitting at the prompt unexecuted, which is what
// "no" means for a command line.
func (c *transferConn) Write(p []byte) (int, error) {
	// The user is at the prompt again: whatever a broken transfer's peer is
	// still saying is history, and the next `rz` must be taken.
	if c.peer != nil {
		c.peer.mu.Lock()
		c.peer.quiet = time.Time{}
		c.peer.mu.Unlock()
	}
	if c.askDownload == nil {
		return c.inW.Write(p)
	}
	written := 0
	for len(p) > 0 {
		// Ordinary typing goes through in runs; the bytes below are the ones
		// that change what is standing at the prompt.
		n := bytes.IndexAny(p, "\r\n\x7f\b\x03")
		if n < 0 {
			n = len(p)
		}
		if n > 0 {
			if _, err := c.inW.Write(p[:n]); err != nil {
				return written, err
			}
			c.typed = keepTyping(c.typed, p[:n])
			written += n
			p = p[n:]
			continue
		}
		switch p[0] {
		case '\r', '\n':
			if runsTsz(c.typed) && !c.askDownload() {
				// The Enter is swallowed and the text stays where it is, so
				// the command sits at the prompt exactly as "no" left it.
				written++
				p = p[1:]
				continue
			}
			c.typed = nil
		case 0x7f, 0x08:
			if len(c.typed) > 0 {
				c.typed = c.typed[:len(c.typed)-1]
			}
		case 0x03:
			c.typed = nil
		}
		if _, err := c.inW.Write(p[:1]); err != nil {
			return written, err
		}
		written++
		p = p[1:]
	}
	return written, nil
}

// runsTsz reports whether a submitted line starts a trzsz download. Only the
// first word counts: `cd /tmp && tsz x` is not something to interrupt.
func runsTsz(line []byte) bool {
	fields := bytes.Fields(line)
	if len(fields) == 0 {
		return false
	}
	switch string(fields[0]) {
	case "tsz", "tsz.exe":
		return true
	}
	return false
}

// keepTyping remembers what has been typed since the last newline, bounded so
// a paste cannot grow the buffer without end.
func keepTyping(have, added []byte) []byte {
	keep := append(have, added...)
	const maxTyped = 4096
	if len(keep) > maxTyped {
		keep = keep[len(keep)-maxTyped:]
	}
	return keep
}

func (c *transferConn) Resize(cols, rows int) error {
	c.filter.SetTerminalColumns(int32(cols))
	return c.sess.Resize(cols, rows)
}

func (c *transferConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		_ = c.inW.Close()
		c.filter.Close()
		_ = c.raw.Close()
		_ = c.outW.Close()
		c.peer.Close()
		// The filter's goroutine can still be writing when its input closes, and
		// closing an SSH channel is not synchronized with a write in flight:
		// take the writer lock so the close waits for the write to finish.
		c.writeMu.Lock()
		err = c.sess.Close()
		c.writeMu.Unlock()
	})
	return err
}

// Read is the terminal's source. While a transfer runs the terminal waits:
// pump is the only reader of the filter's output while no transfer runs. It
// keeps ownership across transfers instead of stopping: the peer consumes the
// session through p.session(), which serialises against this loop, so there is
// exactly one reader at any moment and no bytes change hands mid-frame.
func (p *lrzszPeer) pump() {
	buf := make([]byte, 32*1024)
	for {
		p.mu.Lock()
		if p.active {
			done := p.done
			p.mu.Unlock()
			<-done
			continue
		}
		p.mu.Unlock()

		n, err := p.c.outR.Read(buf)
		if n > 0 {
			p.feed(buf[:n])
		}
		if err != nil {
			p.mu.Lock()
			if p.err == nil {
				p.err = err
			}
			p.closed = true
			p.signal()
			p.mu.Unlock()
			return
		}
	}
}

// session is the protocol layer's view of the remote stream while a transfer
// runs. The pump pauses on p.active, so this is the only reader then.
func (p *lrzszPeer) session() io.Reader { return p.stream }

// Read serves the terminal. While a transfer runs the protocol bytes belong to
// the peer, not to the screen — but the progress bar belongs to the screen, so
// what the peer relays is served then too. Blocking here for the whole transfer
// is a bar nobody sees.
func (p *lrzszPeer) Read(b []byte) (int, error) {
	for {
		p.mu.Lock()
		if len(p.relay) > 0 {
			n := copy(b, p.relay)
			p.relay = p.relay[n:]
			p.mu.Unlock()
			return n, nil
		}
		if !p.closed && !p.active {
			ready := p.ready
			p.mu.Unlock()
			<-ready
			continue
		}
		if p.active {
			// A transfer owns the session, but not the terminal: the bar it
			// draws lands in relay, and a reader parked on "the transfer is
			// over" would see none of it until it was — and the final line has
			// drawn over every bar by then.
			done, ready := p.done, p.ready
			p.mu.Unlock()
			select {
			case <-done:
			case <-ready:
			}
			continue
		}
		err := p.err
		if err == nil {
			err = io.EOF
		}
		p.mu.Unlock()
		return 0, err
	}
}

// signal wakes the terminal's Read after a state change. Holding p.mu while
// signalling is the caller's job.
func (p *lrzszPeer) signal() {
	if p.ready != nil {
		select {
		case p.ready <- struct{}{}:
		default:
		}
	}
}

// feed splits one chunk into terminal bytes and protocol bytes. It reports
// whether a transfer took over the stream: once a frame start shows up the
// caller must stop reading, because those bytes belong to the peer.
func (p *lrzszPeer) feed(chunk []byte) bool {
	p.mu.Lock()
	if p.active {
		// A transfer owns the session: these bytes are protocol, and reading
		// them here would take them away from the peer that needs them.
		p.mu.Unlock()
		return true
	}
	joined := append(append([]byte{}, p.carry...), chunk...)
	p.carry = nil
	p.mu.Unlock()

	// A finished transfer's goodbye is two letters, not output: sz answers a
	// farewell with "OO", and printed it sat right in front of the prompt.
	if time.Now().Before(p.quietAt()) {
		switch {
		case len(joined) >= 2 && joined[0] == 'O' && joined[1] == 'O':
			joined = joined[2:]
		case len(joined) == 1 && joined[0] == 'O':
			// Half of it: hold the letter until the next chunk says whether the
			// other half is there.
			p.mu.Lock()
			p.carry = []byte{'O'}
			p.mu.Unlock()
			return false
		}
	}

	at := zmodem.Scan(joined)
	if at < 0 {
		keep := zmodem.PrefixLen(joined)
		cut := len(joined) - keep
		p.mu.Lock()
		p.relay = append(p.relay, joined[:cut]...)
		p.carry = append([]byte{}, joined[cut:]...)
		p.signal()
		p.mu.Unlock()
		return false
	}
	if time.Now().Before(p.quietAt()) {
		// A transfer the user just canceled: what the peer still sends is
		// protocol, not text. Printed, its hex header is the
		// "**B00000000000000" line that appeared after cancelling sz. Keep the
		// text in front of the frame — the shell's own message about the dead
		// sz, or the prompt — drop the frame, and stay quiet while the peer
		// keeps retrying.
		p.mu.Lock()
		p.relay = append(p.relay, joined[:at]...)
		p.quiet = time.Now().Add(settleQuiet)
		p.signal()
		p.mu.Unlock()
		return false
	}
	p.mu.Lock()
	p.relay = append(p.relay, joined[:at]...)
	p.active = true
	p.signal()
	p.mu.Unlock()
	p.c.sess.SetTransferring(true)
	go p.run(joined[at:])
	return true
}

// run performs the transfer and then resumes pass-through. The first frame is
// already in hand; a download is assumed unless that frame proves an upload
// (see accept).
func (p *lrzszPeer) run(header []byte) {
	upload, opening := p.accept(header)
	defer func() {
		// Whatever happened, the cursor the bar borrowed comes back. A failed
		// transfer used to leave the terminal without one, because only the
		// happy path said its final line.
		p.endBar()
		// The peer's last word about a finished transfer — lrzsz sends its ZFIN
		// twice — is not the start of the next one. Without this the tail of a
		// completed upload was read as a new transfer, and the folder dialog
		// appeared after the upload had already said it was complete.
		p.mu.Lock()
		p.quiet = time.Now().Add(settleQuiet)
		p.mu.Unlock()
		p.mu.Lock()
		p.active = false
		done := p.done
		p.done = make(chan struct{})
		p.signal()
		p.mu.Unlock()
		p.c.sess.SetTransferring(false)
		close(done)
		// The pump was told to resume by clearing active above.
	}()
	if !opening {
		return
	}
	var err error
	if upload {
		err = p.send()
	} else {
		err = p.receive()
	}
	if err == nil || errors.Is(err, zmodem.ErrCanceled) {
		return
	}
	p.failed(err)
}

// failed ends a transfer the peer would not finish.
//
// The error goes on the screen — the bar has just vacated that line — and the
// remote side is told to stop: a `rz` still waiting for its file keeps the shell
// prompt away for as long as the tab lives, and removes the half-written file
// when it finally hears a cancel anyway. The exchange goes to the log directory,
// because on someone else's server those bytes are the only explanation there is.
func (p *lrzszPeer) failed(err error) {
	p.println("lrzsz: " + err.Error())
	p.notice("lrzsz: " + err.Error())
	if path, werr := p.writeTrace(err); werr == nil {
		p.println("\x1b[2mlrzsz: the exchange is in " + path + "\x1b[0m")
	}
	_, _ = sessionIn{p.c.sess, &p.c.writeMu}.Write(zmodem.Cancel())
	p.mu.Lock()
	p.quiet = time.Now().Add(failedQuiet)
	p.mu.Unlock()
}

// traceLine records one line of the exchange with the peer.
func (p *lrzszPeer) traceLine(line string) {
	p.mu.Lock()
	if len(p.trace) < maxTrace {
		p.trace = append(p.trace, line)
	}
	p.mu.Unlock()
}

// writeTrace puts the last exchange in the logs folder and returns its path.
func (p *lrzszPeer) writeTrace(err error) (string, error) {
	dir, dirErr := appdir.Path("logs")
	if dirErr != nil {
		return "", dirErr
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	p.mu.Lock()
	lines := append([]string{}, p.trace...)
	p.trace = nil
	p.mu.Unlock()
	path := filepath.Join(dir, "lrzsz-"+time.Now().Format("20060102-150405")+".log")
	body := "# lrzsz: " + err.Error() + "\n" + strings.Join(lines, "\n") + "\n"
	return path, os.WriteFile(path, []byte(body), 0o600)
}

// maxTrace bounds what one transfer keeps for the log.
const maxTrace = 20000

// accept decides the direction and gets the session past its opening frame.
//
// `rz` and `sz` both open with ZRQINIT and a peer may answer a ZRQINIT with a
// ZRINIT before we can look, so the opening is read as an exchange rather than
// a single frame: a ZRQINIT with args, or any ZRINIT, means the remote is an
// `rz` (an upload is possible); a bare ZRQINIT that nothing prompted means `sz`
// and we are downloading. Everything read stays buffered for the peer that runs.
func (p *lrzszPeer) accept(start []byte) (upload, opening bool) {
	f, head, err := zmodem.ParseFirst(start, p.stream)
	if err != nil {
		return false, false
	}
	switch f.Type {
	case zmodem.ZRQINIT:
		p.stream = &bufferedStream{head: head, rest: p.stream}
		// A bare announce — all-zero arguments included, which is the frame
		// lrzsz's sz sends — is the remote asking to send us a file.
		return !f.Bare(), true
	case zmodem.ZRINIT:
		p.stream = &bufferedStream{head: head, rest: p.stream}
		// The remote already answered as a receiver: it is an `rz`.
		return true, true
	}
	// Anything else — a ZFIN a peer repeats because it never heard our goodbye,
	// an ack for a finished file — belongs to a conversation that is over. Its
	// bytes are dropped: read as a transfer it opened the folder dialog seconds
	// after an upload had said it was done.
	return false, false
}

// bufferedStream replays the classifier's look-ahead, then continues with the
// session.
type bufferedStream struct {
	head []byte
	rest io.Reader
}

func (b *bufferedStream) Read(p []byte) (int, error) {
	if len(b.head) > 0 {
		n := copy(p, b.head)
		b.head = b.head[n:]
		return n, nil
	}
	return b.rest.Read(p)
}
func (b *bufferedStream) Close() error { return nil }

func (p *lrzszPeer) send() error {
	if p.c.chooser == nil {
		return errNoChooser
	}
	paths, err := p.c.chooser.ChooseUpload(false)
	if err != nil {
		p.abort()
		return err
	}
	if len(paths) == 0 {
		p.abort()
		return zmodem.ErrCanceled
	}
	files, err := zmodem.ReadPaths(paths)
	if err != nil {
		return err
	}
	p.println(fmt.Sprintf("\x1b[36mlrzsz\x1b[0m sending %d file(s)", len(files)))
	err = (&zmodem.Sender{
		In:    p.stream,
		Out:   sessionIn{p.c.sess, &p.c.writeMu},
		On:    p.progress,
		Trace: p.traceLine,
	}).SendAfterAsk(files)
	if errors.Is(err, zmodem.ErrPeerWantsDownload) {
		// The remote answered our ZRQINIT with a bare one: it is `sz`, not `rz`.
		p.println("\x1b[36mlrzsz\x1b[0m remote wants to send; switching to download")
		return p.receive()
	}
	if err == nil {
		p.saved("Sent", "the remote's working directory", fileNames(files))
	}
	return err
}

func (p *lrzszPeer) receive() error {
	if p.c.chooser == nil {
		return errNoChooser
	}
	dir, err := p.c.chooser.ChooseDownloadFolder("")
	if err != nil {
		p.abort()
		return err
	}
	if strings.TrimSpace(dir) == "" {
		// An empty answer is not a cancel the user can see: the dialog closed
		// with nothing usable in it. Say so, or the transfer looks like it
		// never started.
		p.abort()
		p.notice("no folder chosen")
		return zmodem.ErrCanceled
	}
	p.mu.Lock()
	p.noise = 0
	p.mu.Unlock()
	saved, err := (&zmodem.Receiver{
		In:      p.stream,
		Out:     sessionIn{p.c.sess, &p.c.writeMu},
		Dir:     dir,
		On:      p.progress,
		OnNoise: p.relayNoise,
	}).Receive()
	if err == nil {
		p.saved("Saved", dir, baseNames(saved))
	}
	if errors.Is(err, zmodem.ErrCanceled) && len(saved) == 0 {
		// The peer gave up before it sent a file (sz cannot open one, say).
		// Silent here, the screen keeps the prompt and nothing else.
		p.println("\x1b[36mlrzsz\x1b[0m canceled")
	}
	return err
}

var errNoChooser = errors.New("no file dialog available")

// settleQuiet is how long after a transfer the peer's remaining frames are
// dropped rather than taken as a new transfer: a canceled sz answers with a
// ZRQINIT per second until the CAN characters reach it, and a finished one
// repeats its ZFIN.
//
// failedQuiet is the same idea for a transfer that broke: an rz that was not
// given what it wanted keeps asking for the file, and those requests were being
// read as a fresh download — the folder dialog that appeared half a minute
// after the upload had failed. Typing clears it (see transferConn.Write), so a
// retry works at once.
const settleQuiet = 2 * time.Second

// failedQuiet holds off a new transfer while a broken one's peer is still
// asking for it. Typing clears it.
const failedQuiet = 30 * time.Second

// abort ends a transfer the user walked away from, and says so on the wire.
//
// Both dialogs can be dismissed — no folder for a download, no files for an
// upload — and in both cases a remote lrzsz is already running, waiting for the
// ZRINIT we were about to send. Leaving it there is the "sz got stuck" bug: the
// peer holds the terminal in raw mode, its shell waits behind it, and every key
// the user presses lands in a protocol read that treats it as a header byte.
func (p *lrzszPeer) abort() {
	p.println("\x1b[36mlrzsz\x1b[0m canceled")
	p.mu.Lock()
	p.quiet = time.Now().Add(settleQuiet)
	p.mu.Unlock()
	_, _ = sessionIn{p.c.sess, &p.c.writeMu}.Write(zmodem.Cancel())
}

func (p *lrzszPeer) quietAt() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.quiet
}

// relayWriter hands status lines to the terminal through the peer's queue
// instead of the filter's pipe. Writing the pipe directly would block, because
// the terminal deliberately does not read while a transfer runs.
type relayWriter struct{ p *lrzszPeer }

func (w relayWriter) Write(b []byte) (int, error) {
	w.p.mu.Lock()
	w.p.relay = append(w.p.relay, b...)
	w.p.signal()
	w.p.mu.Unlock()
	return len(b), nil
}

// progress draws one line in place, laid out exactly the way trzsz lays its
// bar out: the file on the left, the bar filling what is left of the window,
// then " 45% | 1.20 MB | 1.10 MB/s | 00:07 ETA". lrzsz has no bar of its own, so
// a transfer through it should not look like a different program.
func (p *lrzszPeer) progress(name string, done, size int64, index, count int) {
	p.mu.Lock()
	if !p.barOn || p.barFile != index || p.barStart.IsZero() {
		p.barOn = true
		p.barFile = index
		p.barStart = time.Now()
		p.barDone = 0
	}
	start := p.barStart
	last := p.barAt
	p.barDone = done
	p.mu.Unlock()

	// trzsz redraws at most five times a second; a fast transfer would otherwise
	// spend its time formatting lines nobody can read.
	if !last.IsZero() && time.Since(last) < 200*time.Millisecond && done < size {
		return
	}
	now := time.Now()

	pct := "100%"
	if size > 0 && done < size {
		pct = fmt.Sprintf("%.0f%%", math.Round(float64(done)*100/float64(size)))
	}
	speed := 0.0
	if elapsed := now.Sub(start).Seconds(); elapsed > 0 {
		speed = float64(done) / elapsed
	}
	speedText, etaText := "--- B/s", "--- ETA"
	if speed > 0.5 {
		speedText = trzszSize(int64(speed)) + "/s"
		if size > done {
			etaText = trzszEta(time.Duration(float64(size-done)/speed*float64(time.Second))) + " ETA"
		}
	}
	left := name
	if count > 1 {
		left = fmt.Sprintf("(%d/%d) %s", index+1, count, name)
	}
	line := trzszLine(left, pct, trzszSize(done), speedText, etaText, p.columns())

	p.mu.Lock()
	erase := p.progressLen
	p.progressLen = len([]rune(line))
	p.barAt = now
	p.mu.Unlock()
	pad := ""
	if erase > p.progressLen {
		pad = strings.Repeat(" ", erase-p.progressLen)
	}
	// The cursor has no place in a redrawn line, and the line must not wrap;
	// println puts the cursor back. The text is this program's own, so it is
	// encoded for the remote: it reaches the terminal through the decoder, and
	// a bar written as UTF-8 arrives as CJK soup on a GB18030 session — which
	// looks exactly like a transfer with no bar at all.
	_, _ = io.WriteString(encode.Writer(relayWriter{p}, p.c.enc),
		"\r\x1b[K\x1b[?25l\x1b[?7l"+line+pad+"\x1b[?7h")
}

// columns is the width a bar line may use.
func (p *lrzszPeer) columns() int {
	if p.c != nil && p.c.sess != nil {
		if cols := p.c.sess.Info().Cols; cols > 0 {
			return cols
		}
	}
	return 80
}

// trzszLine is trzsz's getProgressText: the line fills the window, the bar takes
// what the wording leaves, and when that is too little the name loses its tail
// and the numbers lose their fields in the order trzsz drops them.
func trzszLine(left, pct, total, speed, eta string, cols int) string {
	const barMin = 24
	leftWidth := runewidth.StringWidth(left)
	right := " " + pct + " | " + total + " | " + speed + " | " + eta
	fits := func() bool { return cols-leftWidth-len(right) >= barMin }
	shrink := func(max int) {
		if fits() {
			return
		}
		if leftWidth > max {
			left, leftWidth = ellipsis(left, max)
		}
	}
	for _, max := range []int{50, 40} {
		shrink(max)
	}
	if !fits() {
		right = " " + pct + " | " + speed + " | " + eta
	}
	shrink(30)
	if !fits() {
		right = " " + pct + " | " + eta
	}
	if !fits() {
		right = " " + pct
	}
	shrink(20)
	if !fits() {
		left, leftWidth = "", 0
	}
	if leftWidth > 0 {
		left += " "
	}
	barWidth := cols - len(right) - leftWidth - 1
	return strings.TrimSpace(left + bar(pctNumber(pct), barWidth) + right)
}

// pctNumber is the percentage back as a number, for the bar's fill.
func pctNumber(pct string) int {
	n := 0
	for _, r := range pct {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// ellipsis cuts a string to max columns, ending it in "...".
func ellipsis(s string, max int) (string, int) {
	if runewidth.StringWidth(s) <= max {
		return s, runewidth.StringWidth(s)
	}
	var b strings.Builder
	width := 0
	for _, r := range s {
		w := runewidth.RuneWidth(r)
		if width+w > max-3 {
			break
		}
		b.WriteRune(r)
		width += w
	}
	b.WriteString("...")
	return b.String(), width + 3
}

// bar is a row of blocks, filled in proportion to pct and tinted the way trzsz
// tints its own.
func bar(pct, width int) string {
	if width < 12 {
		return ""
	}
	total := width - 2
	filled := int(math.Round(float64(total) * float64(pct) / 100))
	if filled > total {
		filled = total
	}
	if filled < 0 {
		filled = 0
	}
	return "[" + "\x1b[36m" + strings.Repeat("\u2588", filled) + "\x1b[0m" + strings.Repeat("\u2591", total-filled) + "]"
}

// trzszSize formats a byte count the way trzsz does: two decimals below ten,
// one below a hundred, none above it — "1.20 MB", "12.3 MB", "123 MB".
func trzszSize(n int64) string {
	size := float64(n)
	unit := "B"
	for _, u := range []string{"KB", "MB", "GB", "TB"} {
		if size < 1024 {
			break
		}
		size /= 1024
		unit = u
	}
	switch {
	case size >= 100:
		return fmt.Sprintf("%.0f %s", size, unit)
	case size >= 10:
		return fmt.Sprintf("%.1f %s", size, unit)
	default:
		return fmt.Sprintf("%.2f %s", size, unit)
	}
}

// trzszEta is a duration as trzsz shows it: mm:ss, with hours when it needs them.
func trzszEta(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	secs := int(d.Round(time.Second) / time.Second)
	if secs >= 3600 {
		return fmt.Sprintf("%02d:%02d:%02d", secs/3600, secs/60%60, secs%60)
	}
	return fmt.Sprintf("%02d:%02d", secs/60, secs%60)
}

// maxNoise bounds what a transfer relays of the peer's non-protocol text.
const maxNoise = 4096

// relayNoise shows what the peer said outside the protocol: a peer that gives up
// says why ("sz: cannot open ...") before its cancel, and that sentence is the
// only explanation the user gets.
func (p *lrzszPeer) relayNoise(b []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.noise >= maxNoise || len(b) == 0 {
		return
	}
	if room := maxNoise - p.noise; len(b) > room {
		b = b[:room]
	}
	p.noise += len(b)
	p.relay = append(p.relay, b...)
	p.signal()
}

// endBar puts the cursor back when a bar is still on the screen. The transfer's
// final line does this as it prints; this is the backstop for the paths that
// print nothing.
func (p *lrzszPeer) endBar() {
	p.mu.Lock()
	on := p.barOn
	p.barOn = false
	p.progressLen = 0
	p.mu.Unlock()
	if on {
		_, _ = io.WriteString(relayWriter{p}, "\x1b[?25h")
	}
}

// saved prints what a finished transfer left behind, the way trzsz does:
//
//	Saved 1 file/directory to C:\PortableApps\goterm\downloads
//	- vscode-server-linux-x64.tar.gz
//
// One line per file, because the point of it is finding the file afterwards.
func (p *lrzszPeer) saved(verb, where string, names []string) {
	switch len(names) {
	case 0:
		return
	case 1:
		p.println(fmt.Sprintf("\x1b[36mlrzsz\x1b[0m %s 1 file/directory to %s", verb, where))
	default:
		p.println(fmt.Sprintf("\x1b[36mlrzsz\x1b[0m %s %d file/directory to %s", verb, len(names), where))
	}
	for _, name := range names {
		p.println("- " + name)
	}
}

// fileNames is the names of the files an upload sent.
func fileNames(files []zmodem.File) []string {
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, f.Name)
	}
	return names
}

// baseNames is the last element of each path, which is what a listing names.
func baseNames(paths []string) []string {
	names := make([]string, 0, len(paths))
	for _, path := range paths {
		name := filepath.Base(path)
		if name == "." || name == string(filepath.Separator) || name == "" {
			name = path
		}
		names = append(names, name)
	}
	return names
}

// println closes a bar line and puts the cursor back.
func (p *lrzszPeer) println(s string) {
	p.mu.Lock()
	bar := p.barOn
	p.barOn = false
	p.progressLen = 0
	p.mu.Unlock()
	if bar {
		s = "\x1b[?25h" + s
	}
	_, _ = io.WriteString(relayWriter{p}, "\r\x1b[K"+s+"\r\n")
}

func (p *lrzszPeer) notice(s string) {
	if p.c.notice != nil {
		p.c.notice(s)
	}
}

// Close stops pass-through: the session is gone.
func (p *lrzszPeer) Close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
}

// decodingReader is an io.Reader whose decoder can be replaced while the
// session runs.
type decodingReader struct {
	mu   sync.Mutex
	src  io.Reader
	cur  io.Reader
	name encode.Name
}

func newDecodingReader(src io.Reader, name encode.Name) *decodingReader {
	return &decodingReader{src: src, cur: encode.Reader(src, name), name: name}
}

func (d *decodingReader) Read(p []byte) (int, error) {
	d.mu.Lock()
	r := d.cur
	d.mu.Unlock()
	return r.Read(p)
}

func (d *decodingReader) SetEncoding(name encode.Name) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.name == name {
		return
	}
	d.name = name
	d.cur = encode.Reader(d.src, name)
}
