package main

import "github.com/egoist/mygo/ui"

// The wheel binding, for the case the terminal cannot resolve by itself.
//
// How the plugin handles a wheel over a program that takes the mouse, read from
// its source: mouse reports go to the program unless Shift is held; else, if the
// program is on the alternate screen with mode 1007 (alternate scroll) set, arrow
// keys go to the program; else the scrollback scrolls. vim sets the mouse modes
// but not 1007, and its screen is alternate, so a wheel over vim matches none of
// those usefully: the scrollback under vim's screen is empty, and nothing moves.
// Shift+wheel does reach vim, because xterm (and so libghostty-vt) treats wheel
// buttons 4/5 on the alternate screen as cursor up/down — which is what vim sees.
//
// Paging is therefore a **key binding**, the way Windows Terminal's and Xterm.js'
// wheel emulation are: the keys most likely already on the wheel while a program
// held the screen. PageUp / PageDown are bound in the View menu to
// "Scroll Screen Up" / "Scroll Screen Down", which send the program's own page
// keys (CSI 5~ and CSI 6~) as if typed. The terminal never sees those keys as
// its own, because no program sends them back; and a program that has the mouse
// gets the keys it has always understood.

// pageScreen sends one page key per direction to the current program.
func (a *App) pageScreen(direction int) {
	t := a.current()
	if t == nil || t.Term == nil || direction == 0 {
		return
	}
	key := pagerDown
	if direction < 0 {
		key = pagerUp
	}
	t.Term.Send([]byte(key))
	if a.win != nil {
		a.win.Invalidate()
	}
}

// wheelShortcut records the keys the menu bound the two directions to, so the
// view can answer them; the menu's accelerator is what a user presses.
func (a *App) wheelShortcut(down, up ui.Key) {
	a.menuWheelDown, a.menuWheelUp = down, up
}
