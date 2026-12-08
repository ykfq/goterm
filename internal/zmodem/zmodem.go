// Package zmodem is the lrzsz wire protocol in the two halves a terminal
// needs: a sender that talks to a remote `rz` and a receiver that talks to a
// remote `sz`. It is a small, tolerant implementation: it understands the
// binary and hex header forms, CRC and plain-text frames, and it treats
// anything it cannot parse as line noise between frames.
package zmodem

import (
	"errors"
	"io"
	"time"
)

// Wire bytes.
const (
	ZDLE   = 0x18
	ZPAD   = '*'
	ZHEX   = 'B'
	ZBIN   = 'A'
	ZBIN32 = 'C'
	// XON follows a ZCRCW subpacket: zm.c sends one because the receiver is
	// about to talk, and a terminal that had XOFF pending would otherwise stop.
	XON = 0x11
)

// Header and frame types, numbered as lrzsz numbers them. The numbers are the
// protocol, not a private convention: a wrong one is a peer that never
// recognises the frame, which is what a real `sz` did while these read
// ZFILE=2, ZDATA=3, ZEOF=4.
const (
	ZRQINIT = 0
	ZRINIT  = 1
	ZSINIT  = 2
	ZACK    = 3
	ZFILE   = 4
	ZSKIP   = 5
	ZNAK2   = 6
	ZABORT  = 7
	ZFIN    = 8
	ZRPOS   = 9
	ZDATA   = 10
	ZEOF    = 11
	ZFERR   = 12
	ZCRC    = 13
	ZCLOSE  = 22
)

// Datasubframe types. The trailer of a data subframe says what the sender
// expects back: ZCRCG keeps going, ZCRCQ asks for a ZCRCR, ZCRCE ends the file,
// ZCRCW ends and waits.
const (
	ZCRCE = 'h'
	ZCRCG = 'i'
	ZCRCQ = 'j'
	ZCRCW = 'k'
	ZCRCR = 'l'
)

// ErrCanceled reports that the peer gave up or the user closed the dialog.
var ErrCanceled = errors.New("zmodem: canceled")

// ErrPeerWantsDownload is how SendAfterAsk reports that the remote answered
// its ZRQINIT with a bare ZRQINIT: the peer is an `sz` waiting to send, not
// the `rz` that was expected. The caller switches direction.
var ErrPeerWantsDownload = errors.New("zmodem: peer wants to send")

// errNotFrame says the bytes at the front of the stream are not a frame. The
// caller keeps reading; a real peer skips line noise between frames.
var errNotFrame = errors.New("zmodem: not a frame")

// errSkipped reports that the peer already has the file and asked us not to
// send it. The session goes on: a batch is not lost because one file was there.
var errSkipped = errors.New("zmodem: the peer skipped the file")

// errTimeout reports a silent peer.
var errTimeout = errors.New("zmodem: timed out waiting for the peer")

// Progress reports one file's share of a transfer. count is the number of
// files in the batch and index is the one in flight.
type Progress func(name string, done, size int64, index, count int)

func noProgress(string, int64, int64, int, int) {}

// CRC16 is CRC-16/XMODEM, the checksum ZMODEM headers and frames carry. It is
// table driven: the bit-at-a-time form is what ZMODEM's C code uses, but a
// table keeps the checksum obvious and fast in one pass.
func CRC16(data []byte) uint16 {
	crc := uint16(0)
	for _, b := range data {
		crc = crc<<8 ^ crc16Table[byte(crc>>8)^b]
	}
	return crc
}

// crc16Table is filled once from the polynomial, so the table cannot disagree
// with the definition.
var crc16Table = func() [256]uint16 {
	var t [256]uint16
	for i := range t {
		crc := uint16(i) << 8
		for bit := 0; bit < 8; bit++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
		t[i] = crc
	}
	return t
}()

// Reader walks a byte stream frame by frame. A stream without deadlines is
// wrapped by callers that need timeouts; the reader itself only reads.
type Reader struct {
	r   io.Reader
	buf []byte // look-ahead, never dropped
	err error  // the stream's terminal error, once it has one
	// OnNoise, when set, receives the bytes dropped while hunting for a frame.
	// A peer that gives up says why in plain text ("sz: cannot open ...") and
	// then cancels; dropping that text leaves the user with a silent hang.
	OnNoise func(b []byte)
	// OnBytes, when set, hears the length of every subpacket as it is read.
	// A download's progress can only come from here: a real sz puts a whole
	// file in one frame, so a report per frame is one report at 100%.
	OnBytes func(n int)
}

// NewReader returns a Reader over r.
func NewReader(r io.Reader) *Reader { return &Reader{r: r} }

// fill reads until at least n bytes are buffered or the stream ends. A read
// that returns bytes together with io.EOF is not the end of anything: the
// stream is only finished once a read brings no bytes at all.
func (r *Reader) fill(n int) bool {
	for len(r.buf) < n && r.err == nil {
		want := n - len(r.buf)
		if want < 4096 {
			want = 4096
		}
		chunk := make([]byte, want)
		got, err := r.r.Read(chunk)
		r.buf = append(r.buf, chunk[:got]...)
		if err != nil && got == 0 {
			r.err = err
		}
	}
	return len(r.buf) >= n
}

// consume drops n buffered bytes.
func (r *Reader) consume(n int) {
	if n > len(r.buf) {
		n = len(r.buf)
	}
	r.buf = r.buf[n:]
}

// Buffered hands back the bytes the reader has already pulled from the stream
// but not yet parsed. A caller that only wanted a peek at the first frame
// continues from here instead of losing the look-ahead.
func (r *Reader) Buffered() []byte {
	out := r.buf
	r.buf = nil
	return out
}

// ParseFirst reads one frame that starts at the front of start and returns the
// bytes that follow it unread. rest is consulted only when the frame runs past
// what start holds, so a peek never steals more of the stream than the frame
// needs. Noise before the frame yields errNotFrame.
func ParseFirst(start []byte, rest io.Reader) (*Frame, []byte, error) {
	r := &Reader{buf: append([]byte{}, start...), r: rest}
	for {
		f, err := r.tryFrame()
		if err == nil {
			return f, r.Buffered(), nil
		}
		if errors.Is(err, errNotFrame) {
			return nil, nil, err
		}
		return nil, nil, err
	}
}

// readByte consumes one byte.
func (r *Reader) readByte() (byte, error) {
	if !r.fill(1) {
		if r.err != nil {
			return 0, r.err
		}
		return 0, io.ErrUnexpectedEOF
	}
	b := r.buf[0]
	r.buf = r.buf[1:]
	return b, nil
}

// Frame is one frame read off the wire.
type Frame struct {
	Type byte   // ZRINIT, ZFILE, ZDATA...
	Args []byte // header arguments, when the frame has them
	Data []byte // binary payload, for ZDATA, ZFILE and ZCRCG
	Hex  bool   // a hex header rather than a binary one
	// Offset is the header word a binary frame carries. In a ZDATA frame it is
	// where in the file Data belongs, which is how a receiver notices a peer
	// that restarted a file from the middle.
	Offset uint32
	// Kind is the datasubframe trailer that ended the frame: ZCRCG to keep
	// going, ZCRCQ to be acknowledged, ZCRCE to stop. A receiver that stays
	// quiet on ZCRCQ stops the transfer, because the sender is waiting for the
	// ZCRCR that acknowledges the window.
	Kind byte
}

// Bare reports whether the frame carries no argument that means anything.
//
// lrzsz's `sz` announces itself with a ZRQINIT whose four argument bytes are all
// zero, and a peer that has nothing to say sends the same frame with none. Only
// the reading side has to tell them apart from an `rz` that answers with a
// ZRQINIT of its own, which carries a version and flags, so what it asks is
// "is there a non-zero argument", not "is the argument list empty".
func (f *Frame) Bare() bool {
	for _, a := range f.Args {
		if a != 0 {
			return false
		}
	}
	return true
}

// cancelRun is how many CAN characters in a row ZMODEM takes as a cancel.
// lrzsz writes ten of them, and ten backspaces, when it gives up; five is the
// point past which nothing else can be meant, because a ZDLE that starts an
// escape is always followed by a byte that is not one.
const cancelRun = 5

// dropCancel consumes a run of CAN characters and reports whether it found
// one. A peer waiting for a header it will never get is the "sz got stuck"
// bug: the protocol's own answer is these characters, and a parser that drops
// them as line noise leaves the peer waiting.
func (r *Reader) dropCancel() bool {
	if !r.fill(cancelRun) {
		return false
	}
	n := 0
	for n < len(r.buf) && r.buf[n] == ZDLE { // CAN and ZDLE are one byte
		n++
	}
	if n < cancelRun {
		return false
	}
	r.consume(n)
	// The backspaces lrzsz adds, when they arrived with the CANs. Read from the
	// buffer only: filling here blocks on a stream that has nothing more to say,
	// and a cancel is not a reason to wait for the next byte.
	for len(r.buf) > 0 && r.buf[0] == 0x08 {
		r.consume(1)
	}
	return true
}

// Next returns the next frame, skipping line noise. A binary frame's payload
// is read whole, so a ZDATA frame arrives complete. Only a stream that runs
// out with no frame in hand reports an error.
func (r *Reader) Next() (*Frame, error) {
	for {
		f, err := r.tryFrame()
		if errors.Is(err, errNotFrame) {
			continue
		}
		if errors.Is(err, ErrCanceled) {
			// A cancel said so; the stream ending on the same read is not a
			// better answer than that.
			return nil, ErrCanceled
		}
		if err != nil && r.err != nil {
			return nil, r.err
		}
		return f, err
	}
}

// tryFrame parses one frame from the front of the stream. Line noise is
// dropped one byte at a time until a frame start is in sight.
func (r *Reader) tryFrame() (*Frame, error) {
	if r.dropCancel() {
		return nil, ErrCanceled
	}
	// Hunt for the PAD that starts a frame, dropping the bytes before it one at
	// a time: a cancel run can sit behind a line of text in the same chunk, and
	// dropping the whole chunk would drop the cancel with it.
	var noise []byte
	report := func() {
		if len(noise) > 0 && r.OnNoise != nil {
			r.OnNoise(noise)
		}
		noise = nil
	}
	for {
		if !r.fill(1) {
			return nil, r.streamErr("no frame before end of stream")
		}
		// A cancel arrives where a frame was expected too: sz writes one when
		// it cannot open the file it was asked for. Dropped as noise, it is a
		// receiver waiting for a header nobody will send, and the prompt behind
		// it is swallowed with the rest.
		if r.dropCancel() {
			report()
			return nil, ErrCanceled
		}
		if r.buf[0] == ZPAD {
			break
		}
		noise = append(noise, r.buf[0])
		r.consume(1)
	}
	report()
	// PAD [PAD] ZDLE <kind>
	if !r.fill(3) {
		return nil, r.streamErr("truncated frame start")
	}
	n := 1
	if r.buf[1] == ZPAD {
		if !r.fill(3) || n+1 >= len(r.buf) {
			return nil, r.streamErr("truncated frame start")
		}
		n = 2
	}
	if r.buf[n] != ZDLE {
		r.consume(1)
		return nil, errNotFrame
	}
	if !r.fill(n + 2) {
		return nil, r.streamErr("truncated frame start")
	}
	kind := r.buf[n+1]
	r.consume(n + 2)
	switch kind {
	case ZHEX:
		return r.hexFrame()
	case ZBIN:
		typ, err := r.readByte()
		if err != nil {
			return nil, err
		}
		off, err := r.readHeaderOffset(typ)
		if err != nil {
			return nil, err
		}
		if !hasPayload(typ) {
			// A ZFIN, ZEOF, ZACK or ZRPOS ends at its checksum. Reading
			// subpackets after one waits for data the peer will never send,
			// which is a receiver that stops one frame short of the end.
			return &Frame{Type: typ, Offset: off}, nil
		}
		data, kind, err := r.subpackets()
		if err != nil {
			return nil, err
		}
		return &Frame{Type: typ, Data: data, Offset: off, Kind: kind}, nil
	case ZBIN32:
		typ, err := r.readByte()
		if err != nil {
			return nil, err
		}
		if err := r.skipCRC32(); err != nil {
			return nil, err
		}
		off, err := r.readHeaderOffset(typ)
		if err != nil {
			return nil, err
		}
		if !hasPayload(typ) {
			return &Frame{Type: typ, Offset: off}, nil
		}
		data, kind, err := r.subpackets32()
		if err != nil {
			return nil, err
		}
		return &Frame{Type: typ, Data: data, Offset: off, Kind: kind}, nil
	}
	return nil, errNotFrame
}

// hexFrame reads PAD PAD ZDLE B <hex digits> CR [LF]. Each pair of digits is
// one byte: the type, then the arguments, then the two CRC bytes.
func (r *Reader) hexFrame() (*Frame, error) {
	typ, args, want, err := r.readHexHeader()
	if err != nil {
		return nil, err
	}
	body := make([]byte, 0, 1+len(args))
	body = append(body, typ)
	body = append(body, args...)
	if CRC16(body) != want {
		return nil, errNotFrame
	}
	// A header's arguments are also its payload: a caller that reads a frame as
	// data (ZFILE's name list) must not have to know which form arrived.
	f := &Frame{Type: typ, Args: args, Data: args, Hex: true}
	// For the headers that carry a position rather than text, the first four
	// argument bytes are the same header word a binary frame puts in Offset:
	// ZEOF's byte count and ZRPOS's restart offset live there, and a receiver
	// that reads them as zero accepts a short file without noticing.
	switch typ {
	case ZEOF, ZRPOS, ZSKIP, ZCRC, ZFIN, ZABORT, ZRINIT, ZNAK2:
		f.Offset = readOffset(args)
	}
	return f, nil
}

// readHexHeader parses the digits of a hex header without checking the CRC.
func (r *Reader) readHexHeader() (typ byte, args []byte, want uint16, err error) {
	var digits []byte
	for {
		b, err := r.readByte()
		if err != nil {
			return 0, nil, 0, r.streamErr("truncated hex header")
		}
		if b == '\r' {
			if r.fill(1) && r.buf[0] == '\n' {
				r.consume(1)
			}
			break
		}
		v, ok := nibble(b)
		if !ok {
			return 0, nil, 0, errNotFrame
		}
		digits = append(digits, v)
		if len(digits) > 2*256+4 {
			return 0, nil, 0, errNotFrame
		}
	}
	if len(digits)%2 != 0 || len(digits) < 6 {
		return 0, nil, 0, errNotFrame
	}
	n := len(digits) / 2
	raw := make([]byte, n)
	for i := 0; i < n; i++ {
		raw[i] = digits[2*i]<<4 | digits[2*i+1]
	}
	typ = raw[0]
	want = uint16(raw[n-2])<<8 | uint16(raw[n-1])
	args = append([]byte{}, raw[1:n-2]...)
	return typ, args, want, nil
}

// subpackets reads a ZBIN data frame: escaped bytes up to DLE <kind> DLE h
// DLE l, repeated until a kind ends the frame.
func (r *Reader) subpackets() ([]byte, byte, error) { return r.subpacketsCRC(false) }

// subpacketsCRC reads the subpackets of one frame. ZCRCG says "this frame goes
// on", so the frame is not over until a subframe ends with ZCRCE, ZCRCQ or
// ZCRCW — stopping at the first ZCRCG is how a 320000-byte download arrived as
// 1024 bytes, the rest skipped as line noise.
func (r *Reader) subpacketsCRC(crc32 bool) ([]byte, byte, error) {
	var out []byte
	for {
		chunk, kind, err := r.subpacket(crc32)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, chunk...)
		if r.OnBytes != nil && len(chunk) > 0 {
			r.OnBytes(len(chunk))
		}
		if kind == ZCRCG {
			continue
		}
		if kind == ZCRCE {
			// ZCRCE ends the frame, and the terminal hands a CR LF with it.
			return out, kind, r.trailingCR()
		}
		// ZCRCQ and ZCRCW end the frame and wait for our answer. Their checksum
		// was read with the subframe; nothing follows them.
		return out, kind, nil
	}
}

// hasPayload reports whether a frame is followed by data subpackets. The rest
// of the protocol's frames are a header and its checksum, and nothing else.
func hasPayload(typ byte) bool {
	switch typ {
	case ZFILE, ZDATA, ZSINIT:
		return true
	}
	return false
}

// readHeaderOffset takes the four-byte header word that follows the type of a
// binary frame, undoing the escapes it is transmitted with.
func (r *Reader) readHeaderOffset(typ byte) (uint32, error) {
	word := make([]byte, 0, 4)
	for len(word) < 4 {
		b, err := r.readByte()
		if err != nil {
			return 0, err
		}
		if b != ZDLE {
			word = append(word, b)
			continue
		}
		nxt, err := r.readByte()
		if err != nil {
			return 0, err
		}
		word = append(word, nxt^0x40)
	}
	// The header signs itself, and the answer arrives right after it: a peer
	// that does not find a checksum here reads the first two payload bytes as
	// one and calls the whole frame damaged.
	want, err := r.readByte()
	if err != nil {
		return 0, err
	}
	lo, err := r.readByte()
	if err != nil {
		return 0, err
	}
	// The checksum covers the frame type and the four argument bytes, which is
	// what lrzsz signs; over the arguments alone it disagreed with every real
	// peer while agreeing with our own.
	signed := append([]byte{typ}, word...)
	if got := CRC16(signed); got != uint16(want)<<8|uint16(lo) {
		return 0, errDamagedFrame
	}
	return readOffset(word), nil
}

// errDamagedFrame reports a frame whose own checksum does not match it. The
// peer's answer to that is a NAK and a repeated window, which is the transfer
// noticing damage instead of writing it into a file.
var errDamagedFrame = errors.New("zmodem: frame CRC mismatch")

// subpacket reads escaped data up to and including one DLE <kind> DLE h DLE l.
func (r *Reader) subpacket(crc32 bool) ([]byte, byte, error) {
	var raw []byte
	for {
		b, err := r.readByte()
		if err != nil {
			return nil, 0, r.streamErr("frame ends inside its data")
		}
		if b != ZDLE {
			raw = append(raw, b)
			continue
		}
		// DLE <kind> [DLE hi [DLE lo]], where the CRC bytes are XOR 0x40.
		typ, err := r.readByte()
		if err != nil {
			return nil, 0, r.streamErr("frame ends inside its data")
		}
		if typ == ZDLE {
			// A payload byte 0x18, escaped as DLE DLE.
			raw = append(raw, ZDLE)
			continue
		}
		switch typ {
		case ZCRCE, ZCRCG, ZCRCQ, ZCRCW:
			if err := r.checkCRC(raw, typ); err != nil {
				return nil, 0, err
			}
			return raw, typ, nil
		}
		// An escaped byte: DLE then the value XOR 0x40.
		raw = append(raw, typ^0x40)
	}
}

// checkCRC consumes the CRC that follows DLE <kind>, then the CR LF pair for
// ZCRCE frames.
func (r *Reader) checkCRC(data []byte, kind byte) error {
	hi, err := r.readCRCByte()
	if err != nil {
		return err
	}
	lo, err := r.readCRCByte()
	if err != nil {
		return err
	}
	want := uint16(hi)<<8 | uint16(lo)
	// lrzsz signs the data together with the kind byte that closes it; over the
	// data alone every window a real peer sent looked damaged.
	if CRC16(append(append([]byte{}, data...), kind)) != want {
		return errors.New("zmodem: frame CRC mismatch")
	}
	return nil
}

// readCRCByte reads one CRC byte, undoing the DLE escape when present.
func (r *Reader) readCRCByte() (byte, error) {
	b, err := r.readByte()
	if err != nil {
		return 0, r.streamErr("frame ends inside its CRC")
	}
	if b == ZDLE {
		b, err = r.readByte()
		if err != nil {
			return 0, r.streamErr("frame ends inside its CRC")
		}
		b ^= 0x40
	}
	return b, nil
}

// trailingCR eats the CR [LF] that follows a frame terminator, when present.
func (r *Reader) trailingCR() error {
	if !r.fill(1) {
		return nil
	}
	if r.buf[0] == '\r' {
		r.consume(1)
		if r.fill(1) && r.buf[0] == '\n' {
			r.consume(1)
		}
		return nil
	}
	if r.buf[0] == '\n' {
		r.consume(1)
	}
	return nil
}

func (r *Reader) skipCRC32() error {
	for i := 0; i < 4; i++ {
		if _, err := r.readCRCByte(); err != nil {
			return err
		}
	}
	return nil
}

func (r *Reader) subpackets32() ([]byte, byte, error) { return r.subpacketsCRC(true) }

func (r *Reader) streamErr(msg string) error {
	if r.err != nil {
		return r.err
	}
	return errors.New("zmodem: " + msg)
}

func nibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// deadlineReader applies a read timeout to a stream that has no deadline of
// its own, which is how the SSH channel arrives.
type deadlineReader struct {
	r       io.Reader
	timeout time.Duration
}

func (d *deadlineReader) Read(b []byte) (int, error) {
	type result struct {
		n   int
		err error
	}
	ch := make(chan result, 1)
	go func() {
		n, err := d.r.Read(b)
		ch <- result{n, err}
	}()
	if d.timeout <= 0 {
		res := <-ch
		return res.n, res.err
	}
	select {
	case res := <-ch:
		return res.n, res.err
	case <-time.After(d.timeout):
		return 0, errTimeout
	}
}

// CRC16Seeded is CRC16 from a chosen starting state, for the peers that seed it.
func CRC16Seeded(data []byte, seed uint16) uint16 {
	crc := seed
	for _, b := range data {
		crc = crc<<8 ^ crc16Table[byte(crc>>8)^b]
	}
	return crc
}
