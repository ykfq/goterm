package main

// Mouse-wheel scrolling for programs that take the mouse (vim, less, a pager on
// a bastion, a TUI drawing a scrollbar of its own).
//
// Terminal emulators have always resolved the wheel for these differently, and
// the three answers disagree — which is why "the wheel does nothing in vim"
// keeps turning up as a bug report against every emulator there is:
//
//   - xterm, and the default in libghostty-vt, sends the wheel as the arrow keys
//     (alternate scroll, mode 1007) when a full-screen program shows. vim sets the
//     mouse modes but never enables 1007, and less does not use the mouse at all,
//     so the arrows arrive nowhere: the screen does not move.
//   - tmux, and Windows Terminal by default, press PageUp / PageDown instead: one
//     notch is one page, and both programs act on it.
//   - iTerm2 and GNOME Terminal ask for the arrows only when the program said it
//     wants them.
//
// This app takes the tmux answer for the case that is broken — a full-screen
// program on screen, mouse reporting on, and the wheel not scrollable by the
// emulator itself — and leaves every other case to the terminal: scrollback
// scrolling, a program that asked for 1007, zoom, and selections all behave as
// before.
//
// The emulator's own keys cannot be reached from here: the plugin's view takes
// the input, and Options.OnScroll is asked only when the wheel scrolls the
// scrollback back, which a full-screen program's screen never does. So the
// decision is made before the wheel reaches the terminal, from the program's
// reported modes, and the keys are sent as if typed.

// pagerDown and pagerUp are one page each: PageDown and PageUp.
//
// They are the page keys every program with a pager understands, and the ones
// with nothing of their own to disturb: vim moves its view by a page, less by a
// page, and a form or a menu drawn by a TUI leaves them alone. The other page
// keys, Ctrl-F and Ctrl-B, are vim's motions outside its pager too — the wheel
// would move the cursor through the buffer, which is not what a wheel means.
const (
	pagerDown = "\x1b[6~"
	pagerUp   = "\x1b[5~"
)

// wheelRows is how many rows a scroll of dy DIPs moves the screen: a wheel's
// event is counted in notches, a trackpad's small moves add up to them. A move
// shorter than a notch does nothing, so a slow trackpad never crawls a line.
func wheelRows(dy float32, cellH float32) int {
	if dy == 0 || cellH <= 0 {
		return 0
	}
	return int(dy / cellH)
}
