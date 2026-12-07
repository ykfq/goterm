package zmodem

import (
	"bytes"
	"testing"
)

// TestSplitNamesKeepsTheName pins the ZFILE name parse: the name is what comes
// before the first NUL, not the last.
func TestSplitNamesKeepsTheName(t *testing.T) {
	got := splitNames([]byte("hello.txt\x000 0 0 0 0 0"))
	if len(got) != 1 || got[0] != "hello.txt" {
		t.Fatalf("splitNames = %q", got)
	}
}

// TestZfileCarriesTheNameInItsPayload: the name travels in the frame's data
// behind a binary header, which is the only place lrzsz looks for it.
func TestZfileCarriesTheNameInItsPayload(t *testing.T) {
	payload := []byte("hello.txt\x008 1700000000 100644 0 0 0\x00")
	f, err := NewReader(bytes.NewReader(dataFrame(ZFILE, 0, payload, ZCRCW))).Next()
	if err != nil {
		t.Fatal(err)
	}
	if f.Type != ZFILE {
		t.Fatalf("type %d, want ZFILE", f.Type)
	}
	if got := splitNames(f.Data); len(got) != 1 || got[0] != "hello.txt" {
		t.Fatalf("name = %q (payload %q)", got, f.Data)
	}
}
