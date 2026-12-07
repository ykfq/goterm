package main

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
)

// historyConn is a Conn with a screenful-less 200 lines of history behind the
// cursor, and a record of what the terminal sent the program.
func historyTerm(t *testing.T) (*terminal.Terminal, *pasteConn) {
	t.Helper()
	conn := newPasteConn()
	term, err := terminal.New(terminal.Options{
		Conn:     conn,
		Keybinds: append(pasteKeybinds(), scrollKeybinds()...),
	})
	if err != nil {
		t.Skipf("terminal engine unavailable: %v", err)
	}
	var sb strings.Builder
	for i := 0; i < 200; i++ {
		sb.WriteString("history line\r\n")
	}
	term.Feed([]byte(sb.String()))
	return term, conn
}

// PageUp has to page the history the way every other terminal does it, and it
// has to stay out of the way of a program that has a page of its own.
func TestPageUpScrollsTheHistory(t *testing.T) {
	term, conn := historyTerm(t)
	defer term.Close()

	tt := ui.NewTester(func(c *ui.Context) { terminal.View(c, term).Fill().AutoFocus() }, 800, 600)
	tt.Frame()
	conn.take()

	tt.Key(0, ui.KeyPageUp)
	tt.Frame()
	if got := waitConnWrite(conn, 200*time.Millisecond); got != "" {
		t.Fatalf("PageUp sent %q to the shell; the history should have scrolled instead", got)
	}
	if n := strings.Count(term.Text(), "history line"); n != 200 {
		t.Fatalf("the scrollback holds %d lines after PageUp, want 200", n)
	}
}

// A full-screen program's screen has no history to scroll, so the key is the
// program's: vim, less and a bastion's menu page themselves.
func TestPageUpReachesAFullScreenProgram(t *testing.T) {
	term, conn := historyTerm(t)
	defer term.Close()
	term.Feed([]byte("\x1b[?1049h\x1b[H\x1b[2Jfull screen"))

	tt := ui.NewTester(func(c *ui.Context) { terminal.View(c, term).Fill().AutoFocus() }, 800, 600)
	tt.Frame()
	conn.take()

	tt.Key(0, ui.KeyPageUp)
	tt.Frame()
	if got := waitConnWrite(conn, 2*time.Second); got != "\x1b[5~" {
		t.Fatalf("PageUp on a full-screen program sent %q, want the page key (\\x1b[5~)", got)
	}
}

// waitConnWrite returns what the terminal wrote to its Conn, or "" if it wrote
// nothing within wait: keys reach the Conn through the input queue, which
// another goroutine drains.
func waitConnWrite(conn *pasteConn, wait time.Duration) string {
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if got := conn.take(); got != "" {
			return got
		}
		time.Sleep(time.Millisecond)
	}
	return ""
}
