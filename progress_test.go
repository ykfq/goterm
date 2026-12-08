package main

import (
	"strings"
	"testing"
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

// TestLrzszProgressIsABar: an lrzsz transfer draws the same line the trzsz one
// does — the file, a bar of blocks, the percentage and the bytes — in place,
// with the cursor out of the way while it redraws.
func TestLrzszProgressIsABar(t *testing.T) {
	p := newLrzszPeer(&transferConn{})
	draw := p.progress("<- ")

	draw("give.txt", 512, 1024, 0, 1)
	line := drawn(t, p)
	for _, want := range []string{"\r", "\x1b[K", "\x1b[?25l", "give.txt", " 50%", "512 B/1.0 KB", "█", "░"} {
		if !strings.Contains(line, want) {
			t.Fatalf("the bar is missing %q: %q", want, line)
		}
	}

	draw("give.txt", 1024, 1024, 0, 1)
	line = drawn(t, p)
	if !strings.Contains(line, "100%") || strings.Contains(line, "░") {
		t.Fatalf("a finished file does not fill the bar: %q", line)
	}
}

// TestLrzszProgressFitsTheLine: a long name loses its tail; the numbers stay.
func TestLrzszProgressFitsTheLine(t *testing.T) {
	p := newLrzszPeer(&transferConn{})
	draw := p.progress("-> ")
	draw(strings.Repeat("n", 300)+".txt", 1, 2, 0, 1)
	line := drawn(t, p)
	if n := len([]rune(line)); n > 140 {
		t.Fatalf("the bar is %d columns wide: %q", n, line)
	}
	if !strings.Contains(line, " 50%") {
		t.Fatalf("the percentage was cut with the name: %q", line)
	}
}

// TestLrzszProgressPutsTheCursorBack: a finished transfer prints its line and
// leaves a cursor the user can see.
func TestLrzszProgressPutsTheCursorBack(t *testing.T) {
	p := newLrzszPeer(&transferConn{})
	p.progress("<- ")("give.txt", 1, 2, 0, 1)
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
	p.progress("<- ")("give.txt", 1, 2, 0, 1)
	drawn(t, p)
	p.endBar()
	if line := drawn(t, p); !strings.Contains(line, "\x1b[?25h") {
		t.Fatalf("a failed transfer leaves the cursor hidden: %q", line)
	}
}
