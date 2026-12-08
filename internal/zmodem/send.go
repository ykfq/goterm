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
		switch f.Type {
		case ZRINIT:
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
	if err := s.sendWindow(ZFILE, 0, meta, ZCRCW); err != nil {
		return err
	}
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
			return err
		}
		if _, err := s.Out.Write(hexHeader(ZEOF, offsetBytes(uint32(len(f.Data))))); err != nil {
			return err
		}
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

// stream sends the file the way lrzsz's sz does: one frame of 1024-byte
// subpackets that continue with ZCRCG, ending with a single ZCRCE, and no
// acknowledgement asked for along the way — the peer answers ZEOF, and only asks
// for a restart if something was damaged.
//
// This used to send one frame per 8 KiB, each ending with ZCRCW and waiting for
// its ZACK. A real rz answered every one of them with ZRPOS and the upload never
// started, which is the shape it was rejecting, not the data.
func (s *Sender) stream(r *Reader, f File, index, count int, from uint32) error {
	size := int64(len(f.Data))
	if int64(from) > size {
		from = uint32(size)
	}
	off := int(from)
	// The bytes are one frame, but they are written a subpacket at a time: a
	// frame of a whole file handed to one Write would show the bar at 0% and
	// then at 100%, and a 200 MB upload deserves better than two readings.
	if _, err := s.Out.Write(dataHeader(ZDATA, uint32(off))); err != nil {
		return err
	}
	for at := off; at < len(f.Data); at += lrzszWindow {
		end := at + lrzszWindow
		if end > len(f.Data) {
			end = len(f.Data)
		}
		kind := byte(ZCRCG)
		if end == len(f.Data) {
			kind = ZCRCE
		}
		if _, err := s.Out.Write(subpacket(f.Data[at:end], kind)); err != nil {
			return err
		}
		s.On(f.Name, int64(end), size, index+1, count)
	}
	_, err := s.Out.Write([]byte{'\r', '\n'})
	return err
}

// sendWindow writes one frame, cut into subpackets of the size lrzsz writes.
func (s *Sender) sendWindow(typ byte, off uint32, data []byte, kind byte) error {
	_, err := s.Out.Write(chunkedFrame(typ, off, data, kind, lrzszWindow))
	return err
}
