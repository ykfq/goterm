package zmodem

import (
	"io"
	"testing"
)

// TestUploadProgressMovesWithTheFile: the bar of an upload reads the file as it
// goes. A whole file travels as one ZMODEM frame, so if the frame is handed to
// one Write the user sees 0% and then 100% and nothing in between — the report
// has to come from the subpackets inside the frame.
//
// The peer here is our own reader, which is what lrzsz taught it to be: the
// shape was checked against a real rz in real_lrzsz_test.go.
func TestUploadProgressMovesWithTheFile(t *testing.T) {
	payload := make([]byte, 40*1024) // forty subpackets
	for i := range payload {
		payload[i] = byte(i)
	}
	toPeer, toSender := io.Pipe()
	fromPeer, fromSender := io.Pipe()

	reports := make(chan [2]int64, 64)
	sdone := make(chan error, 1)
	go func() {
		s := &Sender{
			In:  fromPeer,
			Out: toSender,
			On: func(name string, done, size int64, index, count int) {
				select {
				case reports <- [2]int64{done, size}:
				default:
				}
			},
		}
		sdone <- s.SendAfterAsk([]File{{Name: "big.txt", Data: payload, Mode: 0o644}})
	}()

	peer := NewReader(toPeer)
	expect := func(want byte, args []byte) {
		t.Helper()
		f, err := peer.Next()
		if err != nil {
			t.Fatalf("peer read: %v", err)
		}
		if f.Type != want {
			t.Fatalf("peer got frame type %d, want %d", f.Type, want)
		}
		_ = args
	}
	expect(ZRQINIT, nil)
	fromSender.Write(hexHeader(ZRINIT, rzRinitArgs()))
	expect(ZFILE, nil)
	fromSender.Write(hexHeader(ZRPOS, offsetBytes(0)))
	expect(ZDATA, nil)
	expect(ZEOF, nil)
	fromSender.Write(hexHeader(ZRINIT, rzRinitArgs()))
	expect(ZFIN, nil)
	fromSender.Write(hexHeader(ZFIN, nil))

	if err := <-sdone; err != nil {
		t.Fatalf("send: %v", err)
	}
	close(reports)
	var seen [][2]int64
	for r := range reports {
		seen = append(seen, r)
	}
	if len(seen) < 5 {
		t.Fatalf("the upload reported %d times; the bar cannot move: %v", len(seen), seen)
	}
	last := int64(0)
	for _, r := range seen {
		if r[0] <= last {
			t.Fatalf("progress went backwards or stood still: %v", seen)
		}
		if r[1] != int64(len(payload)) {
			t.Fatalf("the size reported is %d, want %d", r[1], len(payload))
		}
		last = r[0]
	}
	if last != int64(len(payload)) {
		t.Fatalf("the last report is %d, want %d", last, len(payload))
	}
}
