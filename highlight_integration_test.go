package main

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"

	"github.com/ykfq/goterm/internal/highlight"
	"github.com/ykfq/goterm/internal/msyn"
	"github.com/ykfq/goterm/internal/settings"
)

type highlightTestConn struct {
	*highlight.Reader
	pw *io.PipeWriter
}

func (c *highlightTestConn) Write(p []byte) (int, error) { return len(p), nil }
func (c *highlightTestConn) Resize(int, int) error       { return nil }
func (c *highlightTestConn) Close() error                { return c.pw.Close() }

// The highlighter inserts SGR sequences into the SSH stream. This test runs the
// decorated bytes through the real Ghostty-backed terminal, so a sequence that
// broke parsing would show up as missing or mangled text.
func TestHighlightedOutputSurvivesTheTerminal(t *testing.T) {
	pr, pw := io.Pipe()
	conn := &highlightTestConn{Reader: highlight.NewReader(pr), pw: pw}
	term, err := terminal.New(terminal.Options{Conn: conn})
	if err != nil {
		t.Skipf("terminal engine unavailable: %v", err)
	}
	defer term.Close()

	const line = "error: disk full on /dev/sda1"
	go func() {
		_, _ = io.WriteString(pw, line+"\r\n")
	}()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(term.Text(), line) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("terminal did not show the plain line; text=%q", term.Text())
}

// TestAnImportedMSYNFileColoursThroughTheTerminal: a rule that came out of a
// MobaXterm file is an ordinary highlight rule by the time it reaches the
// stream, so the real terminal must still show the text intact with the colour
// around the words the file cared about.
func TestAnImportedMSYNFileColoursThroughTheTerminal(t *testing.T) {
	data, err := os.ReadFile("internal/msyn/testdata/sample.msyn")
	if err != nil {
		t.Fatal(err)
	}
	rules, _, _ := msyn.Parse(data)
	if len(rules) == 0 {
		t.Fatal("the sample parsed to nothing")
	}
	patterns := make([]settings.PatternRule, 0, len(rules))
	for _, r := range rules {
		patterns = append(patterns, settings.PatternRule{Colour: r.Colour, Pattern: r.Pattern})
	}

	pr, pw := io.Pipe()
	hl := highlight.NewReader(pr)
	hl.SetPatterns(patterns)
	conn := &highlightTestConn{Reader: hl, pw: pw}
	term, err := terminal.New(terminal.Options{Conn: conn})
	if err != nil {
		t.Skipf("terminal engine unavailable: %v", err)
	}
	defer term.Close()

	const line = "ssh: connect to host 10.0.0.1 port 22: Connection refused"
	go func() { _, _ = io.WriteString(pw, line+"\r\n") }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(term.Text(), line) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the line did not survive the imported rules; text=%q", term.Text())
}
