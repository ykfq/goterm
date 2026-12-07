package main

import (
	"bytes"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

// pasteConn is a Conn that records what the terminal writes to the session
// and has nothing to say back: enough to see what a key sends.
type pasteConn struct {
	mu     sync.Mutex
	sent   bytes.Buffer
	closed chan struct{}
	once   sync.Once
}

func newPasteConn() *pasteConn { return &pasteConn{closed: make(chan struct{})} }

func (c *pasteConn) Read(p []byte) (int, error) {
	<-c.closed
	return 0, nil
}

func (c *pasteConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sent.Write(p)
}

func (c *pasteConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func (c *pasteConn) Resize(cols, rows int) error { return nil }

func (c *pasteConn) take() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.sent.String()
	c.sent.Reset()
	return s
}

// TestControlVPastesNothingAndReachesTheProgram: Ctrl+V must arrive at the
// program as the key itself (0x16, vim's block-wise visual selection), not as
// a paste — even with text on the clipboard, which is always the case when
// someone edits what they copied. Paste stays on Ctrl+Shift+V.
func TestControlVPastesNothingAndReachesTheProgram(t *testing.T) {
	conn := newPasteConn()
	// The app always takes the paste itself (Options.OnPaste, see paste.go), so
	// that is the path to count: the terminal's own fallback reads the system
	// clipboard, which a headless test does not have, and it would measure
	// something the app never runs.
	pasted := make(chan string, 1)
	term, err := terminal.New(terminal.Options{
		Conn:     conn,
		Keybinds: pasteKeybinds(),
		OnPaste: func(d transfer.Data) bool {
			raw, _ := d.Read(transfer.Text)
			pasted <- string(raw)
			return true
		},
	})
	if err != nil {
		t.Skipf("terminal engine unavailable: %v", err)
	}
	defer term.Close()

	tt := ui.NewTester(func(c *ui.Context) { terminal.View(c, term).Fill().AutoFocus() }, 400, 200)
	tt.Frame()

	// A key reaches the Conn through the terminal's input queue, which another
	// goroutine drains: assert on what arrives, not on what had arrived by the
	// time the next line ran.
	within := func(wait time.Duration) string {
		deadline := time.Now().Add(wait)
		for time.Now().Before(deadline) {
			if got := conn.take(); got != "" {
				return got
			}
			time.Sleep(time.Millisecond)
		}
		return ""
	}

	tt.SetClipboard("copied text")
	tt.Key(ui.Ctrl, ui.KeyV)
	if got := within(2 * time.Second); got != "\x16" {
		t.Fatalf("Ctrl+V sent %q, want the key itself (0x16), not a paste", got)
	}

	tt.Key(ui.Ctrl|ui.Shift, ui.KeyV)
	select {
	case got := <-pasted:
		if got != "copied text" {
			t.Fatalf("Ctrl+Shift+V pasted %q, want the clipboard", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Ctrl+Shift+V pasted nothing, want the clipboard")
	}
}

// TestPasteKeyIsCtrlShiftVOutsideMac: the menus and the shortcut list say so.
func TestPasteKeyIsCtrlShiftVOutsideMac(t *testing.T) {
	if got, want := pasteIsCtrlShiftV(), runtime.GOOS != "darwin"; got != want {
		t.Fatalf("pasteIsCtrlShiftV() = %v", got)
	}
}

// TestPasteKeyWinsOverTheDefaults runs where the terminal engine cannot load
// (a Linux dev box without the native library): the binds decide the key
// before any terminal is built, so the rule is checked against mygo's own
// defaults here too. On Windows the default binds Ctrl+V to a performable
// paste; after ours, Ctrl+V has no binding at all, and Ctrl+Shift+V is the
// first binding that pastes.
func TestPasteKeyWinsOverTheDefaults(t *testing.T) {
	// The defaults as Windows has them: mygo's plus a performable Ctrl+V
	// paste. The Linux box this test runs on has no such binding, so it is
	// added here rather than left to the platform — the rule is about
	// Windows, where the bug was reported.
	defaults := append(terminal.DefaultKeybinds(),
		terminal.Keybind{Mods: ui.Ctrl, Key: ui.KeyV, Action: terminal.ActionPaste, Performable: true})

	// mygo's resolution (keybind.go, keybinds): each bind replaces those of
	// its key, and ActionNone unbinds it.
	resolved := defaults
	for _, k := range pasteKeybinds() {
		kept := resolved[:0]
		for _, o := range resolved {
			if o.Mods != k.Mods || o.Key != k.Key {
				kept = append(kept, o)
			}
		}
		resolved = kept
		if k.Action != terminal.ActionNone {
			resolved = append(resolved, k)
		}
	}

	for _, b := range resolved {
		if b.Key == ui.KeyV && b.Mods == ui.Ctrl {
			t.Fatalf("Ctrl+V is bound to %v; vim needs the key itself", b.Action)
		}
	}
	for _, b := range resolved {
		if b.Action == terminal.ActionPaste && b.Key == ui.KeyV && b.Mods == ui.Ctrl|ui.Shift {
			return // Ctrl+Shift+V pastes, and it always takes the key
		}
	}
	t.Fatal("Ctrl+Shift+V is not bound to paste")
}
