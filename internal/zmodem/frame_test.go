package zmodem

import (
	"bytes"
	"testing"
)

// TestFrameDataCoversBothForms pins the frame contract: a caller reads a
// frame's content from Data whether it arrived as a binary payload or as a hex
// header's arguments. What a hex header can carry is its four bytes; a payload
// that does not fit — a file's name — goes in a binary frame.
func TestFrameDataCoversBothForms(t *testing.T) {
	short := []byte{0, 0, 0, 0}
	header, err := NewReader(bytes.NewReader(hexHeader(ZRPOS, short))).Next()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(header.Data, short) {
		t.Fatalf("hex header payload % X, want % X", header.Data, short)
	}

	payload := []byte("hello.txt\x008 1700000000 100644 0 0 0\x00")
	binary, err := NewReader(bytes.NewReader(dataFrame(ZFILE, 0, payload, ZCRCW))).Next()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(binary.Data, payload) {
		t.Fatalf("binary payload %q, want %q", binary.Data, payload)
	}

	for _, f := range []*Frame{header, binary} {
		if f.Hex && f.Kind != 0 {
			t.Fatalf("a hex header reported a data kind %q", f.Kind)
		}
	}
}
