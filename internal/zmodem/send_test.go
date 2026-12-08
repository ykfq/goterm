package zmodem

import (
	"bytes"
	"io"
	"sync"
	"testing"
)

// memPipe is an unbounded in-memory pipe. io.Pipe is unbuffered, and a
// handshake has both sides writing before either reads — which deadlocks it.
type memPipe struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    []byte
	closed bool
}

func newMemPipe() *memPipe {
	p := &memPipe{}
	p.cond = sync.NewCond(&p.mu)
	return p
}

func (p *memPipe) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.buf = append(p.buf, b...)
	p.cond.Broadcast()
	return len(b), nil
}

func (p *memPipe) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.cond.Broadcast()
	return nil
}

func (p *memPipe) Read(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.buf) == 0 && !p.closed {
		p.cond.Wait()
	}
	if len(p.buf) == 0 {
		return 0, io.EOF
	}
	n := copy(b, p.buf)
	p.buf = p.buf[n:]
	return n, nil
}

// fakeRZ is a peer that answers a file the way lrzsz's rz does: it takes a
// ZFILE, names the offset it wants, acknowledges every window that asks for an
// answer, and closes the file once it sees ZEOF. It hands back the frames it
// read, so a test can check the shape as well as the outcome.
//
// buflen is what it advertises in its ZRINIT: 0 is what a real rz says.
func fakeRZ(t *testing.T, buflen int) (io.ReadCloser, *Sender, chan []Frame) {
	t.Helper()
	// one memory pipe per direction: the sender writes what the peer reads
	toPeer := newMemPipe()
	fromPeer := newMemPipe()
	seen := make(chan []Frame, 1)
	s := &Sender{In: fromPeer, Out: toPeer, On: func(string, int64, int64, int, int) {}}
	go func() {
		defer func() { seen <- nil }()
		p := NewReader(toPeer)
		var frames []Frame
		read := func() (*Frame, bool) {
			f, err := p.Next()
			if err != nil {
				return nil, false
			}
			frames = append(frames, *f)
			return f, true
		}
		args := []byte{byte(buflen), byte(buflen >> 8), 0, 0x23}
		if _, ok := read(); !ok { // ZRQINIT
			return
		}
		fromPeer.Write(hexHeader(ZRINIT, args))
		if _, ok := read(); !ok { // ZFILE
			return
		}
		fromPeer.Write(hexHeader(ZRPOS, offsetBytes(0)))
		for {
			f, ok := read() // ZDATA
			if !ok {
				return
			}
			if f.Type != ZDATA {
				t.Errorf("peer got %s, want ZDATA", frameName(f.Type))
				return
			}
			if f.Kind == ZCRCE {
				break
			}
			if f.Kind == ZCRCW || f.Kind == ZCRCQ {
				fromPeer.Write(hexHeader(ZACK, offsetBytes(f.Offset+uint32(len(f.Data)))))
			}
		}
		if _, ok := read(); !ok { // ZEOF
			return
		}
		fromPeer.Write(hexHeader(ZRINIT, args))
		if _, ok := read(); !ok { // ZFIN
			return
		}
		fromPeer.Write(hexHeader(ZFIN, nil))
		seen <- frames
	}()
	return fromPeer, s, seen
}

// dataFrames pulls the data frames out of what a peer saw.
func dataFrames(t *testing.T, frames []Frame) []Frame {
	t.Helper()
	var out []Frame
	for _, f := range frames {
		if f.Type == ZDATA {
			out = append(out, f)
		}
	}
	return out
}

// TestUploadAsksForItsFirstWindow: sz's own rule is that the first data
// subpacket after a ZRPOS belongs to a window it waits for (need_wait in its
// source). A receiver told where to resume has nothing to read otherwise, and a
// sender that opens with ZCRCG leaves it silent — which is what a server that
// would not take the file looked like.
func TestUploadAsksForItsFirstWindow(t *testing.T) {
	payload := bytes.Repeat([]byte("window me "), 3000) // three windows of 8 KiB
	_, s, seen := fakeRZ(t, 8192)
	if err := s.SendAfterAsk([]File{{Name: "w.txt", Data: payload, Mode: 0o644}}); err != nil {
		t.Fatalf("send: %v", err)
	}
	data := dataFrames(t, <-seen)
	if len(data) < 3 {
		t.Fatalf("the file went out in %d frames, want a window each", len(data))
	}
	if data[0].Kind != ZCRCW {
		t.Fatalf("the first window ends with %c, want ZCRCW", data[0].Kind)
	}
	if data[1].Offset != uint32(len(data[0].Data)) {
		t.Fatalf("the second frame starts at %d, want %d", data[1].Offset, len(data[0].Data))
	}
	if last := data[len(data)-1]; last.Kind != ZCRCE {
		t.Fatalf("the file ends with %c, want ZCRCE", last.Kind)
	}
	var joined []byte
	for _, f := range data {
		joined = append(joined, f.Data...)
	}
	if !bytes.Equal(joined, payload) {
		t.Fatalf("the peer assembled %d bytes of %d", len(joined), len(payload))
	}
}

// TestUploadWithoutAWindowTravelsInOneFrame: lrzsz's rz advertises no buffer in
// its ZRINIT, and sz answers that with the whole file in one frame ending in
// ZCRCE. Our sender has to do the same, or it is speaking a dialect of its own.
func TestUploadWithoutAWindowTravelsInOneFrame(t *testing.T) {
	payload := bytes.Repeat([]byte("one frame "), 4000)
	_, s, seen := fakeRZ(t, 0)
	if err := s.SendAfterAsk([]File{{Name: "one.txt", Data: payload, Mode: 0o644}}); err != nil {
		t.Fatalf("send: %v", err)
	}
	data := dataFrames(t, <-seen)
	if len(data) != 1 {
		t.Fatalf("the file went out in %d frames, want one", len(data))
	}
	if data[0].Kind != ZCRCE {
		t.Fatalf("the frame ends with %c, want ZCRCE", data[0].Kind)
	}
	if !bytes.Equal(data[0].Data, payload) {
		t.Fatalf("the frame carries %d bytes of %d", len(data[0].Data), len(payload))
	}
}

// TestUploadProgressMovesWithTheFile: the bar of an upload reads the file as it
// goes. A whole file travels as one frame, so the reports have to come from the
// subpackets inside it — one report per frame would show 0% and then 100%.
func TestUploadProgressMovesWithTheFile(t *testing.T) {
	payload := make([]byte, 40*1024) // forty subpackets
	for i := range payload {
		payload[i] = byte(i)
	}
	_, s, seen := fakeRZ(t, 0)
	var reports [][2]int64
	s.On = func(name string, done, size int64, index, count int) {
		reports = append(reports, [2]int64{done, size})
	}
	if err := s.SendAfterAsk([]File{{Name: "big.txt", Data: payload, Mode: 0o644}}); err != nil {
		t.Fatalf("send: %v", err)
	}
	<-seen
	if len(reports) < 5 {
		t.Fatalf("the upload reported %d times; the bar cannot move: %v", len(reports), reports)
	}
	last := int64(0)
	for _, r := range reports {
		if r[0] < last {
			t.Fatalf("progress went backwards: %v", reports)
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
