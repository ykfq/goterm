package zmodem

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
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
	_, s, frames, _ := fakeRZWithFarewell(t, buflen)
	return s.In.(io.ReadCloser), s, frames
}

// recorder keeps every byte the sender wrote, so a test can look at the farewell
// even after the peer has stopped reading.
type recorder struct {
	w   io.Writer
	mu  sync.Mutex
	buf []byte
}

func (r *recorder) Write(b []byte) (int, error) {
	r.mu.Lock()
	r.buf = append(r.buf, b...)
	r.mu.Unlock()
	return r.w.Write(b)
}

func (r *recorder) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return string(r.buf)
}

// fakeRZWithFarewell hands back everything the sender wrote, which is where the
// farewell shows: lrzsz's rz reads for the characters "OO" after its own ZFIN
// and keeps repeating that ZFIN until it hears them.
func fakeRZWithFarewell(t *testing.T, buflen int) (io.ReadCloser, *Sender, chan []Frame, *recorder) {
	t.Helper()
	// one memory pipe per direction: the sender writes what the peer reads
	toPeer := newMemPipe()
	fromPeer := newMemPipe()
	seen := make(chan []Frame, 1)
	written := &recorder{w: toPeer}
	s := &Sender{In: fromPeer, Out: written, On: func(string, int64, int64, int, int) {}}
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
	return fromPeer, s, seen, written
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

// TestUploadSaysGoodbyeSoThePeerCanLeave: lrzsz's rz answers a farewell with
// ZFIN and then waits for the characters "OO", repeating its ZFIN every 100 ms
// until it hears them (lrz.c's ackbibi). Without the reply the remote rz stays
// alive after a finished upload — and its repeats arrive as frames with no
// transfer behind them, which is the folder dialog that opened ten seconds
// after an upload had said it was complete.
func TestUploadSaysGoodbyeSoThePeerCanLeave(t *testing.T) {
	payload := bytes.Repeat([]byte("bye "), 1000)
	_, s, seen, written := fakeRZWithFarewell(t, 0)
	if err := s.SendAfterAsk([]File{{Name: "bye.txt", Data: payload, Mode: 0o644}}); err != nil {
		t.Fatalf("send: %v", err)
	}
	select {
	case <-seen:
	case <-time.After(10 * time.Second):
		t.Fatal("the peer never finished reading the file")
	}
	if got := written.String(); !strings.HasSuffix(got, "OO") {
		t.Fatalf("the session ends with %q, want the \"OO\" a real rz waits for", got[len(got)-16:])
	}
}

// TestDownloadReportsProgressAsBytesArrive: a real sz puts a whole file in one
// frame, so the bar can only move if the receiver reports from inside it. One
// report per frame is one report at 100% — a download with no bar at all.
func TestDownloadReportsProgressAsBytesArrive(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 4096) // four subpackets
	desc := append([]byte("give.bin"), 0)
	desc = append(desc, []byte(fmt.Sprintf("%d 0 100644 0 1 %d", len(payload), len(payload)))...)
	desc = append(desc, 0)

	stream := newMemPipe()
	for _, frame := range [][]byte{
		dataFrame(ZFILE, 0, desc, ZCRCW),
		dataFrame(ZDATA, 0, payload, ZCRCE),
		binaryHeader(ZEOF, uint32(len(payload))),
		hexHeader(ZFIN, nil),
	} {
		stream.Write(frame)
	}
	stream.Close()

	var out bytes.Buffer
	var reports []int64
	rcv := &Receiver{In: stream, Out: &out, Dir: t.TempDir()}
	rcv.On = func(name string, done, size int64, index, count int) {
		reports = append(reports, done)
	}
	saved, err := rcv.Receive()
	if err != nil {
		t.Fatalf("receive: %v", err)
	}
	if len(saved) != 1 {
		t.Fatalf("saved %v", saved)
	}
	if len(reports) < 4 {
		t.Fatalf("the download reported %d times; the bar cannot move: %v", len(reports), reports)
	}
	last := int64(0)
	for _, r := range reports {
		if r < last {
			t.Fatalf("progress went backwards: %v", reports)
		}
		last = r
	}
	if last != int64(len(payload)) {
		t.Fatalf("the last report is %d, want %d", last, len(payload))
	}
}
