package zmodem

import (
	"bytes"
	"testing"
)

// TestHexHeaderCarriesFourArguments pins the header bytes down: type, four
// argument bytes, two CRC bytes — fourteen digits, no more.
//
// Four is the wire, not a choice. A header with a name in front of its
// arguments (sixteen digits and up) is what a real lrzsz reads as type plus the
// first four digits of something else, and every frame after it is noise. Names
// travel as a binary frame's payload instead.
func TestHexHeaderCarriesFourArguments(t *testing.T) {
	frame := hexHeader(ZRINIT, []byte{0, 0, 0, 0x03})
	if digits := len(frame) - 6; digits != 14 {
		t.Fatalf("header carries %d digits, want 14 (frame % X)", digits, frame)
	}
	f, err := NewReader(bytes.NewReader(frame)).Next()
	if err != nil {
		t.Fatalf("next: %v", err)
	}
	if f.Type != ZRINIT {
		t.Fatalf("type %d, want ZRINIT", f.Type)
	}
	if !bytes.Equal(f.Args, []byte{0, 0, 0, 0x03}) {
		t.Fatalf("args % X", f.Args)
	}
}

// TestHexHeaderPadsAndTruncatesToFour: a header with nothing to say carries
// zeros, and one handed a longer list sends the first four bytes. A bare type
// and a checksum is a header no lrzsz reads.
func TestHexHeaderPadsAndTruncatesToFour(t *testing.T) {
	for _, args := range [][]byte{nil, {1, 2, 3, 4, 5, 6}} {
		frame := hexHeader(ZFIN, args)
		if digits := len(frame) - 6; digits != 14 {
			t.Fatalf("args %v: header carries %d digits, want 14", args, digits)
		}
		f, err := NewReader(bytes.NewReader(frame)).Next()
		if err != nil {
			t.Fatalf("args %v: %v", args, err)
		}
		if len(f.Args) != 4 {
			t.Fatalf("args %v came back as % X, want four bytes", args, f.Args)
		}
		if bytes.Equal(f.Args, []byte{0, 0, 0, 0}) != (len(args) == 0) {
			t.Fatalf("args %v came back as % X", args, f.Args)
		}
	}
}
