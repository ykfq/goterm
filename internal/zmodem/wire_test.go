package zmodem

import (
	"bytes"
	"testing"
)

// TestBinaryFrameIsTheShapeLrzszWrites pins the frame layout, because every
// byte of it is something a peer checks: the four-byte offset that says where
// the payload belongs, the header's own checksum ahead of the payload, the
// escaping, and a subframe checksum over the payload and the kind byte that
// ends it. All three were wrong in ways only a real lrzsz noticed.
func TestBinaryFrameIsTheShapeLrzszWrites(t *testing.T) {
	payload := []byte{0x01, ZDLE, 0x0d}
	frame := dataFrame(ZDATA, 1, payload, ZCRCQ)

	if frame[0] != ZPAD || frame[1] != ZDLE || frame[2] != ZBIN || frame[3] != ZDATA {
		t.Fatalf("frame does not open with PAD ZDLE A ZDATA: %q", frame[:4])
	}
	word := frame[4:8]
	if !bytes.Equal(word, []byte{1, 0, 0, 0}) {
		// The ZEOF a real sz sends for an eight-byte file says 08 00 00 00.
		t.Fatalf("the header word is the offset, little endian: %v", word)
	}
	if got, want := uint16(frame[8])<<8|uint16(frame[9]), CRC16([]byte{ZDATA, 1, 0, 0, 0}); got != want {
		t.Fatalf("header checksum %04x, want %04x over the type and the word", got, want)
	}
	body := frame[10:]
	want := []byte{0x01, ZDLE, ZDLE ^ 0x40, ZDLE, 0x0d ^ 0x40}
	if !bytes.HasPrefix(body, want) {
		t.Fatalf("payload is escaped as %v, got %v", want, body[:len(want)])
	}
	if body[len(want)] != ZDLE || body[len(want)+1] != ZCRCQ {
		t.Fatalf("the subframe trailer does not follow the payload: %q", body[len(want):len(want)+2])
	}
	tail := body[len(want)+2:]
	signed := append(append([]byte{}, payload...), ZCRCQ)
	if got, signedWant := uint16(tail[0])<<8|uint16(tail[1]), CRC16(signed); got != signedWant {
		t.Fatalf("subframe checksum %04x, want %04x over the payload and its kind byte", got, signedWant)
	}
	// A window the peer has to answer is followed by XON and nothing else:
	// zm.c sends one there, and no CR LF on either kind.
	if len(tail) != 3 || tail[2] != XON {
		t.Fatalf("a ZCRCQ trailer ends with %q, want one XON", tail[2:])
	}
	// The same frame ending the file has nothing behind its checksum, which is
	// how a real sz ends a file on the wire.
	eof := dataFrame(ZDATA, 1, payload, ZCRCE)
	if eof[len(eof)-4] != ZDLE || eof[len(eof)-3] != ZCRCE {
		t.Fatalf("a ZCRCE frame ends with %q, want ZDLE ZCRCE then its checksum", eof[len(eof)-4:])
	}
	if bytes.HasSuffix(eof, []byte("\r\n")) {
		t.Fatalf("a ZCRCE frame ends with CR LF, which lrzsz never writes: %q", eof[len(eof)-4:])
	}

	// The same bytes coming back: offset, trailer and payload are each read
	// where a peer puts them.
	parsed, err := NewReader(bytes.NewReader(frame)).Next()
	if err != nil {
		t.Fatalf("round trip: %v", err)
	}
	if parsed.Type != ZDATA || parsed.Offset != 1 || parsed.Kind != ZCRCQ {
		t.Fatalf("parsed type=%d offset=%d kind=%d", parsed.Type, parsed.Offset, parsed.Kind)
	}
	if !bytes.Equal(parsed.Data, payload) {
		t.Fatalf("payload %v, want %v", parsed.Data, payload)
	}
}

// TestHeaderCarriesItsPositionForBothForms: a position travels as a hex header
// (ZEOF's count, ZRPOS's restart point) or a binary one, and both must arrive
// as the same number.
func TestHeaderCarriesItsPositionForBothForms(t *testing.T) {
	hexed, err := NewReader(bytes.NewReader(hexHeader(ZEOF, offsetBytes(4096)))).Next()
	if err != nil {
		t.Fatal(err)
	}
	if hexed.Offset != 4096 {
		t.Fatalf("ZEOF from a hex header reads %d, want 4096 — a short file looks complete when it is zero", hexed.Offset)
	}
	binary, err := NewReader(bytes.NewReader(dataFrame(ZEOF, 4096, nil, ZCRCE))).Next()
	if err != nil {
		t.Fatal(err)
	}
	if binary.Offset != 4096 {
		t.Fatalf("ZEOF from a binary header reads %d, want 4096", binary.Offset)
	}
}
