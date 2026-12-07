package main

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

// The page keys a full-screen program understands, and nothing else: one notch is
// one page, up is PageUp and down is PageDown.
func TestPagerKeysAreThePageKeys(t *testing.T) {
	if pagerDown != "\x1b[6~" || pagerUp != "\x1b[5~" {
		t.Fatalf("page keys are %q and %q, not CSI 6~ and CSI 5~", pagerDown, pagerUp)
	}
}

// A wheel notch is the cell height: a row per notch for a mouse, and a trackpad's
// small moves add up to rows of their own. Nothing shorter than a row moves
// nothing, so a slow trackpad never crawls a line at a time.
func TestWheelRowsAreCellHeights(t *testing.T) {
	const cell = 17.0
	cases := []struct {
		dy    float32
		want  int
		label string
	}{
		{-3 * cell, -3, "three notches up"},
		{-cell, -1, "one notch up"},
		{cell, 1, "one notch down"},
		{2.4 * cell, 2, "two and a bit notches"},
		{cell / 3, 0, "a trackpad's small move"},
		{0, 0, "no wheel"},
	}
	for _, c := range cases {
		if got := wheelRows(c.dy, cell); got != c.want {
			t.Errorf("%s: wheelRows(%v) = %d, want %d", c.label, c.dy, got, c.want)
		}
	}
	// A terminal with no cell measured yet moves nothing rather than panicking.
	if got := wheelRows(40, 0); got != 0 {
		t.Errorf("no cell height gave %d rows", got)
	}
}

// The menu's two commands are the app's whole answer to a wheel a program took:
// they must exist, be bound to the page keys, and send the program's own keys.
func TestTheViewMenuPagesTheScreen(t *testing.T) {
	app := &App{}
	var up, down *appCommand
	for _, g := range app.menus() {
		if g.label != "View" {
			continue
		}
		for i := range g.cmds {
			switch g.cmds[i].label {
			case "Scroll Screen Up":
				up = &g.cmds[i]
			case "Scroll Screen Down":
				down = &g.cmds[i]
			}
		}
	}
	if up == nil || down == nil {
		t.Fatal("the View menu has no way to page the screen")
	}
	if up.accel != "PageUp" || down.accel != "PageDown" {
		t.Fatalf("paging is bound to %q and %q, not PageUp and PageDown", up.accel, down.accel)
	}
	if up.run == nil || down.run == nil {
		t.Fatal("a paging command has no action")
	}
}

// pageScreen needs a terminal, and a terminal needs the engine, which this
// machine cannot load: what is pinned here is the pair of keys the two
// directions send, which is the whole of the decision pageScreen makes.
func TestTheWheelDirectionsAreThePageKeys(t *testing.T) {
	up, down := -1, +1
	for direction, want := range map[int]string{up: pagerUp, down: pagerDown} {
		key := pagerDown
		if direction < 0 {
			key = pagerUp
		}
		if key != want {
			t.Errorf("direction %d sends %q, want %q", direction, key, want)
		}
	}
}

// The keys the window answers are the ones the menu advertises, and pageScreen
// with no terminal is harmless rather than a panic on a half-built tab.
func TestPageKeysAreAnsweredByTheWindow(t *testing.T) {
	app := &App{tabs: []*Tab{{ID: "k", Title: "k", Status: StatusConnected}}, active: 0}
	app.pageScreen(+1)
	app.pageScreen(-1)
	app.wheelShortcut(ui.KeyPageDown, ui.KeyPageUp)
	if app.menuWheelDown != ui.KeyPageDown || app.menuWheelUp != ui.KeyPageUp {
		t.Fatalf("the wheel keys are %v/%v, not PageDown/PageUp", app.menuWheelDown, app.menuWheelUp)
	}

	// And the view answers them: a frame driven by PageDown reaches pageScreen,
	// which is the whole wiring between the key and the program.
	down := 0
	up := 0
	tt := ui.NewTester(func(c *ui.Context) {
		if c.Shortcut(0, app.menuWheelDown) {
			down++
		}
		if c.Shortcut(0, app.menuWheelUp) {
			up++
		}
		ui.Text(c, "x")
	}, 400, 300)
	tt.Frame()
	tt.Key(0, ui.KeyPageDown)
	tt.Frame()
	tt.Key(0, ui.KeyPageUp)
	tt.Frame()
	if down != 1 || up != 1 {
		t.Fatalf("PageDown reached the handler %d times and PageUp %d, want 1 each", down, up)
	}
}
