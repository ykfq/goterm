package zmodem

import (
	"errors"
	"fmt"
	"time"
)

// handshake gets the peer ready: it answers a ZRQINIT with ZRINIT, sends its
// own ZRQINIT when the peer waits for one, and returns once a ZRINIT arrives.
// It is also what `sz` opens with: the announcer sends ZRQINIT and waits, so a
// peer that answers with ZRINIT is ready and a peer that answers with a bare
// ZRQINIT is itself an `sz` asking to send.
func (s *Sender) handshake(r *Reader) error {
	return s.shake(r, true)
}

// handshakeAfterAsk opens an upload that starts by asking: the caller sends
// ZRQINIT first, so a peer that answers bare is announcing a download.
func (s *Sender) handshakeAfterAsk(r *Reader) error {
	return s.shake(r, false)
}

func (s *Sender) shake(r *Reader, announce bool) error {
	if announce {
		if _, err := s.Out.Write(hexHeader(ZRQINIT, nil)); err != nil {
			return err
		}
	}
	for {
		f, err := r.Next()
		if err != nil {
			return err
		}
		s.note("<- %s args=% x", frameName(f.Type), f.Args)
		switch f.Type {
		case ZRINIT:
			s.buflen = bufferedLen(f.Args)
			return nil
		case ZRQINIT:
			// Announcing: this is `rz` waiting, so answer and continue. Asking:
			// this is `sz` announcing, so there is nothing to upload to.
			withBanner := !f.Bare()
			if !announce && !withBanner {
				return ErrPeerWantsDownload
			}
			// The answer says which side we are: real lrzsz peers look at the ZRINIT
			// args to tell "this peer wants to send" from "this peer wants to
			// receive", and two peers that both send bare ZRINITs wait forever.
			args := rinitArgs()
			if !announce {
				args = rzRinitArgs()
			}
			if _, err := s.Out.Write(hexHeader(ZRINIT, args)); err != nil {
				return err
			}
		case ZFIN, ZABORT:
			return ErrCanceled
		}
	}
}

// sendFile announces one file, waits for the offset the peer wants, streams
// the bytes and closes with the count it actually sent.
//
// The descriptor is what lrzsz plans from: mode in hex, the byte count in
// decimal, then the file number and mtime. "0 0" tells a real rz that the file
// is empty, and a ZEOF that contradicts the count it counted is a file rz
// throws away.
func (s *Sender) sendFile(r *Reader, f File, index, count int) error {
	meta := make([]byte, 0, len(f.Name)+48)
	meta = append(meta, f.Name...)
	meta = append(meta, 0)
	// The descriptor lrzsz's rz parses, field for field: the length in decimal,
	// the mod-time and the mode in OCTAL, then the serial, the files left and
	// the bytes left. Time in decimal was read as octal by rz and stopped at
	// the first 8 or 9 — "1796658123" became 0o17, fifteen seconds past the
	// epoch, which is the 1970 timestamp the user saw on every upload.
	when := f.ModTime
	if when.IsZero() {
		when = time.Now()
	}
	mode := uint32(f.Mode.Perm()) | 0o100000 // a regular file, as stat reports it
	meta = append(meta, fmt.Sprintf("%d %o %o %d %d %d",
		len(f.Data), when.Unix(), mode, index, count-index, len(f.Data))...)
	meta = append(meta, 0)
	// The file's descriptor travels as a data subpacket behind a binary header,
	// which is how lrzsz sends and reads it: a hex header carries four argument
	// bytes, and a name does not fit in four.
	if err := s.writeFrame(ZFILE, 0, meta, ZCRCW, nil); err != nil {
		return err
	}
	s.note("-> ZFILE %q %d bytes", f.Name, len(f.Data))
	pos, err := s.wantPosition(r, f)
	if err != nil {
		return err
	}
	// ZCRCE ends the data, ZEOF says how much there was, and the peer answers
	// with either the next invitation or a request to send the file again from
	// an offset it names. lrzsz's rz does restart a file that came through
	// damaged, so the request is honoured a few times instead of turning into a
	// failed transfer.
	for attempt := 0; ; attempt++ {
		if err := s.stream(r, f, index, count, pos); err != nil {
			var again errRestart
			if !errors.As(err, &again) {
				return err
			}
			if attempt >= 2 || again.offset >= uint32(len(f.Data)) {
				return errors.New("zmodem: the peer would not take the file")
			}
			pos = again.offset
			s.note("-- restart at %d", again.offset)
			continue
		}
		// ZEOF travels as a binary header, the way sz sends it (zm.c's
		// zsbhdr), not as the hex header this used to be.
		if _, err := s.Out.Write(binaryHeader(ZEOF, uint32(len(f.Data)))); err != nil {
			return err
		}
		s.note("-> ZEOF %d", len(f.Data))
		next, err := s.fileAnswer(r)
		if err != nil {
			return err
		}
		if !next.restart {
			return nil
		}
		if attempt >= 2 || next.offset >= uint32(len(f.Data)) {
			return errors.New("zmodem: the peer would not take the file")
		}
		pos = next.offset
	}
}

// fileAnswer is what a peer says about a file that just finished: an invitation
// to the next one, or a position to send this one again from.
type answer struct {
	restart bool
	offset  uint32
}

func (s *Sender) fileAnswer(r *Reader) (answer, error) {
	for {
		frame, err := r.Next()
		if err != nil {
			return answer{}, err
		}
		switch frame.Type {
		case ZRINIT, ZFIN, ZCLOSE, ZSKIP:
			return answer{}, nil
		case ZRPOS:
			return answer{restart: true, offset: frame.Offset}, nil
		case ZABORT:
			return answer{}, ErrCanceled
		}
	}
}

// wantPosition waits for the offset the peer wants the file to start at. A peer
// that answers ZSKIP has the file already and does not want it.
func (s *Sender) wantPosition(r *Reader, f File) (uint32, error) {
	for {
		frame, err := r.Next()
		if err != nil {
			return 0, err
		}
		switch frame.Type {
		case ZRPOS:
			return frame.Offset, nil
		case ZSKIP:
			return 0, errSkipped
		case ZNAK2:
			// Announce again: lrzsz does this after a header it could not read.
			if _, err := s.Out.Write(hexHeader(ZFILE, append(append([]byte{}, f.Name...), 0))); err != nil {
				return 0, err
			}
		case ZFIN, ZABORT:
			return 0, ErrCanceled
		}
	}
}

// stream sends the file the way lrzsz's sz does: frames of 1024-byte
// subpackets, every frame opening with a ZDATA header at the offset it carries,
// the subpackets continuing with ZCRCG, and the frame ending either at a window
// boundary (ZCRCW, which the peer answers) or with the file (ZCRCE).
//
// The first frame ends with ZCRCW unless it also ends the file: lrzsz calls
// this need_wait, and its source notes that the first data subpacket after a
// ZRPOS must be one. A receiver that has just said where to resume is waiting
// for a window it can answer, and a sender that opens with ZCRCG leaves it
// with nothing to say.
//
// The window is the buffer the peer advertised in its ZRINIT. lrzsz's rz
// advertises none, so a file goes out as one frame and the peer answers once,
// at the end — the shape its own sz uses on the wire.
func (s *Sender) stream(r *Reader, f File, index, count int, from uint32) error {
	size := int64(len(f.Data))
	if int64(from) > size {
		from = uint32(size)
	}
	off := int(from)
	win := s.peerBuffer()
	if win <= 0 || win > len(f.Data)-off {
		win = len(f.Data) - off
	}
	for {
		end := off + win
		if end > len(f.Data) {
			end = len(f.Data)
		}
		kind := byte(ZCRCW)
		last := end == len(f.Data)
		if last {
			kind = ZCRCE
		}
		// The bar reads the file as the subpackets leave: one frame holding a
		// whole file would show 0% and then 100%.
		report := func(at int) {
			s.On(f.Name, int64(off+at), size, index+1, count)
		}
		if err := s.writeFrame(ZDATA, uint32(off), f.Data[off:end], kind, report); err != nil {
			return err
		}
		s.On(f.Name, int64(end), size, index+1, count)
		if last {
			return nil
		}
		if err := s.waitAck(r, uint32(end)); err != nil {
			return err
		}
		off = end
		if win <= 0 {
			return errors.New("zmodem: the window did not advance")
		}
	}
}

// writeFrame writes one frame as lrzsz writes it: the header, the subpackets,
// and the XON that follows a trailer the peer has to answer.
func (s *Sender) writeFrame(typ byte, off uint32, data []byte, kind byte, onSub func(at int)) error {
	if _, err := s.Out.Write(dataHeader(typ, off)); err != nil {
		return err
	}
	if len(data) == 0 {
		if _, err := s.Out.Write(subpacket(nil, kind)); err != nil {
			return err
		}
		s.note("-> %s off=%d n=0 end=%c", frameName(typ), off, kind)
	} else {
		for at := 0; at < len(data); at += lrzszWindow {
			end := at + lrzszWindow
			if end > len(data) {
				end = len(data)
			}
			k := byte(ZCRCG)
			if end == len(data) {
				k = kind
			}
			if _, err := s.Out.Write(subpacket(data[at:end], k)); err != nil {
				return err
			}
			s.note("-> %s off=%d n=%d end=%c", frameName(typ), int(off)+at, end-at, k)
			if onSub != nil {
				onSub(end)
			}
		}
	}
	t := trailer(kind)
	if len(t) == 0 {
		return nil
	}
	_, err := s.Out.Write(t)
	return err
}

// waitAck waits for the peer's word on a window that asked for one. A ZACK or
// ZCRCR says the bytes arrived; a ZRPOS naming the offset this window ended at
// says where to carry on, and any other ZRPOS is a restart: something went
// missing and the file resumes there.
func (s *Sender) waitAck(r *Reader, next uint32) error {
	for {
		f, err := r.Next()
		if err != nil {
			return err
		}
		s.note("<- %s off=%d n=%d end=%c", frameName(f.Type), f.Offset, len(f.Data), f.Kind)
		switch f.Type {
		case ZACK, ZCRCR, ZCRC:
			return nil
		case ZRPOS:
			if f.Offset == next {
				return nil
			}
			return errRestart{offset: f.Offset}
		case ZNAK2:
			return errors.New("zmodem: the peer rejected the data")
		case ZFIN, ZABORT:
			return ErrCanceled
		}
	}
}

// errRestart is a peer's ZRPOS in the middle of a file: it wants the bytes from
// the offset it names, which the file's retry loop sends again.
type errRestart struct{ offset uint32 }

func (e errRestart) Error() string {
	return fmt.Sprintf("zmodem: the peer asked to restart at %d", e.offset)
}

// peerBuffer is the receiver buffer the peer advertised in its ZRINIT.
func (s *Sender) peerBuffer() int { return s.buflen }

// bufferedLen reads the buffer length out of a ZRINIT's arguments: the low and
// high byte at ZP0/ZP1, little endian. Zero means the peer did not say, which
// is what lrzsz's rz sends.
func bufferedLen(args []byte) int {
	if len(args) < 2 {
		return 0
	}
	return int(args[0]) | int(args[1])<<8
}

// note hands one line of the exchange to the trace, when someone is watching.
func (s *Sender) note(format string, args ...any) {
	if s.Trace != nil {
		s.Trace(fmt.Sprintf(format, args...))
	}
}

// frameName is the three letters a frame type is known by, for the trace.
func frameName(typ byte) string {
	switch typ {
	case ZRQINIT:
		return "ZRQINIT"
	case ZRINIT:
		return "ZRINIT"
	case ZSINIT:
		return "ZSINIT"
	case ZACK:
		return "ZACK"
	case ZFILE:
		return "ZFILE"
	case ZSKIP:
		return "ZSKIP"
	case ZNAK2:
		return "ZNAK"
	case ZABORT:
		return "ZABORT"
	case ZFIN:
		return "ZFIN"
	case ZRPOS:
		return "ZRPOS"
	case ZDATA:
		return "ZDATA"
	case ZEOF:
		return "ZEOF"
	case ZFERR:
		return "ZFERR"
	case ZCRC:
		return "ZCRC"
	case ZCLOSE:
		return "ZCLOSE"
	}
	return fmt.Sprintf("type=%d", typ)
}
