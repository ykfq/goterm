package zmodem

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// File is one file to send.
type File struct {
	Name string
	Data []byte
	// ModTime and Mode travel with the file: lrzsz's rz sets both from the
	// ZFILE descriptor, and a caller that leaves them out hands the peer a
	// timestamp of 1970.
	ModTime time.Time
	Mode    os.FileMode
}

// ReadPaths reads files, and directories recursively, into send order.
func ReadPaths(paths []string) ([]File, error) {
	var out []File
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			data, err := os.ReadFile(p)
			if err != nil {
				return nil, err
			}
			out = append(out, File{Name: filepath.Base(p), Data: data, ModTime: st.ModTime(), Mode: st.Mode()})
			continue
		}
		root := filepath.Dir(p)
		err = filepath.Walk(p, func(q string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return err
			}
			data, err := os.ReadFile(q)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, q)
			if err != nil {
				rel = filepath.Base(q)
			}
			out = append(out, File{Name: filepath.ToSlash(rel), Data: data, ModTime: info.ModTime(), Mode: info.Mode()})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Scan finds the first frame start in b, or -1. A frame start is PAD ZDLE
// <bin|hex>, and the common double-PAD form is accepted too.
func Scan(b []byte) int {
	for i := 0; i+3 < len(b); i++ {
		if b[i] != ZPAD {
			continue
		}
		if b[i+1] == ZPAD && b[i+2] == ZDLE && (b[i+3] == ZHEX || b[i+3] == ZBIN || b[i+3] == ZBIN32) {
			return i
		}
		if i+2 < len(b) && b[i+1] == ZDLE && (b[i+2] == ZBIN || b[i+2] == ZBIN32) {
			return i
		}
	}
	return -1
}

// PrefixLen reports how many trailing bytes of b could still begin a frame.
func PrefixLen(b []byte) int {
	n := len(b)
	switch {
	case n >= 3 && b[n-3] == ZPAD && b[n-2] == ZPAD && b[n-1] == ZDLE:
		return 3
	case n >= 2 && b[n-2] == ZPAD && b[n-1] == ZPAD:
		return 2
	case n >= 2 && b[n-2] == ZPAD && b[n-1] == ZDLE:
		return 2
	case n >= 1 && b[n-1] == ZPAD:
		return 1
	}
	return 0
}

const chunkSize = 8192

// lrzszWindow is the subpacket size lrzsz's sz writes: its rz reads a frame of
// them without complaint, and a longer subpacket is what it calls damage.
const lrzszWindow = 1024

// Sender drives the peer that runs `sz`: it writes the file, frame by frame.
type Sender struct {
	In  io.Reader
	Out io.Writer
	On  Progress
	// Trace, when set, receives one line per frame either side sent. It is how
	// a transfer that fails on someone else's server says what the exchange
	// was; nothing else can, because the protocol bytes never reach the screen.
	Trace func(line string)

	// buflen is the receiver buffer the peer advertised in its ZRINIT, which
	// is the window lrzsz's sz cuts a file into. 0 means it did not say.
	buflen int
}

// Send runs one sz session.
func (s *Sender) Send(files []File) error {
	return s.start(files, s.handshake)
}

// SendAfterAsk opens the session by asking the peer for files (a ZRQINIT of
// our own) and then expects the peer to be an `rz`. A remote `sz` answers that
// ask with a bare ZRQINIT of its own, which is reported as
// ErrPeerWantsDownload so the caller can switch to receiving instead.
func (s *Sender) SendAfterAsk(files []File) error {
	if _, err := s.Out.Write(hexHeader(ZRQINIT, nil)); err != nil {
		return err
	}
	return s.start(files, s.handshakeAfterAsk)
}

func (s *Sender) start(files []File, shake func(*Reader) error) error {
	if len(files) == 0 {
		return errors.New("zmodem: nothing to send")
	}
	if s.On == nil {
		s.On = noProgress
	}
	r := NewReader(s.In)
	if err := shake(r); err != nil {
		return err
	}
	for i, f := range files {
		if err := s.sendFile(r, f, i, len(files)); err != nil {
			return err
		}
	}
	return s.close(r)
}

// close finishes the session with ZFIN and takes the peer's answer.
// close says goodbye the way lrzsz's sz does (saybibi): ZFIN, wait for the
// peer's ZFIN, then the two characters "OO".
//
// The order matters and the wait is why. lrzsz's rz answers a farewell by
// purging its input, sending ZFIN, and reading 100 ms for the "OO" (ackbibi) —
// an "OO" sent earlier is purged, and then rz resends its ZFIN every ten
// seconds until it gives up: a measured 30 seconds of a shell that never comes
// back after "upload complete". Answering the ZFIN as it arrives ends it at
// once.
//
// A peer that dies instead of answering closes the session, which is an error
// here, and the file has already been taken by then.
func (s *Sender) close(r *Reader) error {
	if _, err := s.Out.Write(hexHeader(ZFIN, nil)); err != nil {
		return err
	}
	s.note("-> ZFIN")
	for {
		f, err := r.Next()
		if err != nil {
			return nil
		}
		s.note("<- %s", frameName(f.Type))
		if f.Type != ZFIN {
			continue
		}
		_, err = s.Out.Write([]byte("OO"))
		s.note("-> OO")
		return err
	}
}

// waitFor reads frames until one of want arrives.
func (s *Sender) waitFor(r *Reader, timeout time.Duration, want ...byte) error {
	for {
		f, err := r.Next()
		if err != nil {
			return err
		}
		for _, w := range want {
			if f.Type == w {
				return nil
			}
		}
		if f.Type == ZFIN || f.Type == ZABORT {
			return ErrCanceled
		}
	}
}

// Cancel is the header pair that releases a peer waiting on us: ZABORT says
// this transfer is off, ZFIN says the session is over.
//
// Walking away without it is what makes a canceled download look like a hung
// session. The remote sz is sitting in its protocol read with the terminal in
// raw mode, so Ctrl+C goes to it as one more byte of a header it never
// finishes, and Enter is a line ending in a stream that reads no lines. Its
// shell waits behind it, and nothing but closing the tab stops that.
func Cancel() []byte {
	out := make([]byte, 0, 20)
	for i := 0; i < 10; i++ {
		out = append(out, 0x18) // CAN, the same byte ZDLE is
	}
	for i := 0; i < 10; i++ {
		out = append(out, 0x08) // backspaces, as lrzsz cancels
	}
	return out
}

// Receiver drives the peer that runs `rz`: it announces ZRINIT, accepts files
// into Dir, and closes with ZFIN.
type Receiver struct {
	In  io.Reader
	Out io.Writer
	Dir string
	On  Progress
	// OnNoise, when set, receives what the peer said outside the protocol — its
	// message about a file it could not open, usually.
	OnNoise func(b []byte)
}

// Receive runs one rz session and returns the names it saved. The caller has
// already seen and consumed the peer's opening frame (see lrzszPeer.accept),
// so nothing is announced here: the receiver answers the ZFIN/ZRQINIT that
// follows and waits for the ZFILE that comes with it.
func (rcv *Receiver) Receive() ([]string, error) {
	if rcv.On == nil {
		rcv.On = noProgress
	}
	r := NewReader(rcv.In)
	r.OnNoise = rcv.OnNoise
	var saved []string
	// Answer the announcement that opened the transfer: the peer is waiting for
	// a ZRINIT before it names the first file.
	if _, err := rcv.Out.Write(hexHeader(ZRINIT, rzRinitArgs())); err != nil {
		return nil, err
	}
	for {
		f, err := r.Next()
		if err != nil {
			if len(saved) > 0 && !errors.Is(err, ErrCanceled) {
				return saved, nil
			}
			return saved, err
		}
		switch f.Type {
		case ZRQINIT:
			if _, err := rcv.Out.Write(hexHeader(ZRINIT, rinitArgs())); err != nil {
				return saved, err
			}
		case ZFILE:
			names, err := rcv.acceptFile(r, f)
			if err != nil {
				return saved, err
			}
			saved = append(saved, names...)
		case ZFIN:
			_, _ = rcv.Out.Write(hexHeader(ZFIN, nil))
			return saved, nil
		case ZABORT, ZNAK2:
			return saved, ErrCanceled
		}
	}
}

// acceptFile reads one ZFILE and everything that follows it.
func (rcv *Receiver) acceptFile(r *Reader, f *Frame) ([]string, error) {
	names := splitNames(f.Data)
	name := ""
	if len(names) > 0 {
		name = names[0]
	}
	want := declaredSize(f.Data)
	if _, err := rcv.Out.Write(hexHeader(ZRPOS, []byte{0, 0, 0, 0})); err != nil {
		return nil, err
	}
	var data []byte
	var saved []string
	// Bytes of the frame being read, so the bar moves while a frame is still
	// arriving rather than jumping to 100% when it ends.
	partial := 0
	r.OnBytes = func(n int) {
		partial += n
		rcv.On(name, int64(len(data)+partial), want, 1, 1)
	}
	defer func() { r.OnBytes = nil }()
	for {
		next, err := r.Next()
		if err != nil {
			return saved, err
		}
		switch next.Type {
		case ZDATA:
			// The frame says where in the file its bytes belong. A peer that
			// repeats a window because a frame came through damaged is not
			// offering it twice, so the bytes land where they claim to.
			if int(next.Offset) <= len(data) {
				data = append(data[:next.Offset], next.Data...)
			} else {
				data = append(data, next.Data...)
			}
			// A window that asked to be acknowledged stops the sender until the
			// ZCRCR arrives. Silence here is a transfer that stops moving.
			if next.Kind == ZCRCQ || next.Kind == ZCRCW {
				if _, err := rcv.Out.Write(hexHeader(ZCRC, offsetBytes(uint32(ZCRCR)))); err != nil {
					return saved, err
				}
			}
			partial = 0
			rcv.On(name, int64(len(data)), want, 1, 1)
		case ZEOF:
			// ZEOF carries the count the sender made. Taking a short file
			// quietly is worse than failing: the user gets a file that looks
			// fine and is not.
			if next.Offset > 0 && int(next.Offset) > len(data) {
				return saved, fmt.Errorf("zmodem: %s ended at %d of %d bytes",
					name, len(data), next.Offset)
			}
			if err := os.MkdirAll(rcv.Dir, 0o755); err != nil {
				return saved, err
			}
			target := filepath.Join(rcv.Dir, filepath.Base(sanitize(name)))
			if name == "" {
				target = filepath.Join(rcv.Dir, "received")
			}
			if err := os.WriteFile(target, data, 0o644); err != nil {
				return saved, err
			}
			saved = append(saved, target)
			_, err := rcv.Out.Write(hexHeader(ZRINIT, rinitArgs()))
			return saved, err
		case ZFIN, ZABORT:
			return saved, ErrCanceled
		}
	}
}

// rinitArgs is the ZRINIT a receiver sends: lrzsz's own, byte for byte, which
// is CANFDX | CANOVIO | CANFC32 and a buffer the peer may fill.
//
// It has to be four bytes — a ZMODEM header carries four — and six were sent
// here for a year. Nothing noticed, because this package's own parser reads the
// digits up to the CR and checks a CRC over whatever it read: our ZRINIT was
// self-consistent and a real lrzsz answered every one with ZNAK, so an `sz`
// download never started and the dialog's answer went nowhere. The bytes are
// taken from a real `rz` on this host.
func rinitArgs() []byte { return []byte{0x00, 0x00, 0x00, 0x03} }

// rzRinitArgs is the same header when it answers a peer that announced itself.
func rzRinitArgs() []byte { return rinitArgs() }

// splitNames splits a ZFILE argument string into the names it carries. The
// name runs up to the first NUL; everything after it is lrzsz's metadata.
func splitNames(data []byte) []string {
	s := string(data)
	if i := strings.IndexByte(s, 0); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return []string{s}
}

// sanitize keeps a remote name from escaping the download directory.
func sanitize(name string) string {
	name = strings.ReplaceAll(name, "\\", "_")
	name = strings.ReplaceAll(name, "/", "_")
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return "received"
	}
	return name
}

// declaredSize is the byte count lrzsz puts in a ZFILE descriptor: name, NUL,
// then mode, size, file count and times as plain text. Zero when the peer did
// not say, which leaves progress as a count of bytes rather than a percentage.
func declaredSize(args []byte) int64 {
	i := bytes.IndexByte(args, 0)
	if i < 0 || i+1 >= len(args) {
		return 0
	}
	fields := strings.Fields(string(args[i+1:]))
	if len(fields) < 2 {
		return 0
	}
	// lrzsz's ZFILE data is "<name>\0<length> <mtime> <mode> ...", so the
	// first field is the length. The second is a timestamp, and reading it as a
	// size made every file "ended at 8 of 134217728 bytes".
	n, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}
