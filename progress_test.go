package main

import (
	"strings"
	"testing"
	"time"
)

// drawn takes what the peer has queued for the terminal.
func drawn(t *testing.T, p *lrzszPeer) string {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	s := string(p.relay)
	p.relay = nil
	return s
}

// redrawNow drops the redraw throttle, which holds the bar to five lines a
// second, so a test can look at the next one.
func redrawNow(p *lrzszPeer) {
	p.mu.Lock()
	p.barAt = time.Time{}
	p.mu.Unlock()
}

// TestLrzszProgressIsABar: an lrzsz transfer draws the same line a trzsz one
// does — the file, a filled bar and " 45% | 1.20 MB | 1.10 MB/s | 00:07 ETA" —
// in place, with the cursor out of the way and no wrapping while it redraws.
func TestLrzszProgressIsABar(t *testing.T) {
	p := newLrzszPeer(&transferConn{})
	// Nothing has arrived yet: the bar starts empty and says so where the speed
	// and the estimate will go.
	p.progress("give.txt", 0, 1024, 0, 1)
	line := drawn(t, p)
	for _, want := range []string{"\r", "\x1b[K", "\x1b[?25l", "\x1b[?7l", "give.txt", " 0%", "0 B", "--- B/s", "--- ETA", "\u2591"} {
		if !strings.Contains(line, want) {
			t.Fatalf("the bar is missing %q: %q", want, line)
		}
	}

	redrawNow(p)
	p.progress("give.txt", 512, 1024, 0, 1)
	line = drawn(t, p)
	for _, want := range []string{" 50%", "512 B", "\x1b[36m\u2588", "\u2591"} {
		if !strings.Contains(line, want) {
			t.Fatalf("the bar is missing %q: %q", want, line)
		}
	}
	if strings.Contains(line, "(") {
		t.Fatalf("a single file is not counted as (1/1): %q", line)
	}

	p.progress("give.txt", 1024, 1024, 0, 1)
	line = drawn(t, p)
	if !strings.Contains(line, "100%") || strings.Contains(line, "\u2591") {
		t.Fatalf("a finished file does not fill the bar: %q", line)
	}
}

// TestLrzszProgressCountsSeveralFiles: more than one file is numbered, the way
// trzsz numbers them.
func TestLrzszProgressCountsSeveralFiles(t *testing.T) {
	p := newLrzszPeer(&transferConn{})
	p.progress("two.txt", 1, 10, 1, 3)
	if line := drawn(t, p); !strings.Contains(line, "(2/3) two.txt") {
		t.Fatalf("the second of three files is not numbered: %q", line)
	}
}

// TestLrzszProgressFillsTheWindow: the line is exactly as wide as the terminal,
// and a name too long for it loses its tail rather than the numbers.
func TestLrzszProgressFillsTheWindow(t *testing.T) {
	p := newLrzszPeer(&transferConn{}) // no session: the bar uses 80 columns
	p.progress(strings.Repeat("n", 300)+".txt", 1, 2, 0, 1)
	line := drawn(t, p)
	line = strings.TrimPrefix(line, "\r\x1b[K\x1b[?25l\x1b[?7l")
	if n := len([]rune(stripANSI(line))); n != 80 {
		t.Fatalf("the bar is %d columns wide, want 80: %q", n, line)
	}
	if !strings.Contains(line, " 50%") {
		t.Fatalf("the percentage was dropped: %q", line)
	}
	if !strings.Contains(line, "...") {
		t.Fatalf("the long name was not cut: %q", line)
	}
}

// stripANSI drops colour and mode sequences, leaving the columns a line takes.
func stripANSI(s string) string {
	var b strings.Builder
	skip := false
	for _, r := range s {
		switch {
		case r == 0x1b:
			skip = true
		case skip:
			if r == 'm' || r == 'h' || r == 'l' {
				skip = false
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// TestLrzszProgressPutsTheCursorBack: a finished transfer prints its line and
// leaves a cursor the user can see.
func TestLrzszProgressPutsTheCursorBack(t *testing.T) {
	p := newLrzszPeer(&transferConn{})
	p.progress("give.txt", 1, 2, 0, 1)
	drawn(t, p)
	p.println("saved 1 file(s)")
	if line := drawn(t, p); !strings.Contains(line, "\x1b[?25h") {
		t.Fatalf("the cursor stays hidden after the transfer: %q", line)
	}
}

// TestLrzszBarFailurePutsTheCursorBack: a transfer that ends badly never prints
// its final line, so nothing else would restore the cursor it hid. The user saw
// a terminal with no cursor at all, and only closing the tab brought it back.
func TestLrzszBarFailurePutsTheCursorBack(t *testing.T) {
	p := newLrzszPeer(&transferConn{})
	p.progress("give.txt", 1, 2, 0, 1)
	drawn(t, p)
	p.endBar()
	if line := drawn(t, p); !strings.Contains(line, "\x1b[?25h") {
		t.Fatalf("a failed transfer leaves the cursor hidden: %q", line)
	}
}

// TestTheBarReachesTheTerminalWhileTheTransferRuns: the bar is drawn during the
// transfer, not after it. A reader parked until the transfer ends sees the bars
// all at once at the end — and the final line has drawn over every one of them
// by then, which is a transfer that looks like it never had a bar.
func TestTheBarReachesTheTerminalWhileTheTransferRuns(t *testing.T) {
	p := newLrzszPeer(&transferConn{})
	p.active = true              // a transfer owns the session
	p.done = make(chan struct{}) // and it is not over
	got := make(chan string, 1)
	go func() {
		buf := make([]byte, 8192)
		n, _ := p.Read(buf)
		got <- string(buf[:n])
	}()
	time.Sleep(30 * time.Millisecond) // let the reader park

	p.progress("give.txt", 1, 2, 0, 1)
	select {
	case line := <-got:
		if !strings.Contains(line, "give.txt") {
			t.Fatalf("the reader got %q, want the bar", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the bar waited for the transfer to end: the screen shows nothing while it runs")
	}
}
