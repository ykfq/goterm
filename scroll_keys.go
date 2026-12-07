package main

import (
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
)

// scrollKeybinds are the paging keys over the scrollback: PageUp and PageDown,
// with no modifier.
//
// The terminal's defaults bind them with Shift held (on Windows also with
// Control), because a terminal that owns the keyboard has to leave a plain page
// key to the program. That is the right default for a program that asked for
// the arrows, and the wrong one for the thing people actually do after a
// session drops: press PageUp to read what just scrolled away. The key went to
// the shell as `\x1b[5~` instead, which a prompt does nothing with, and the
// history stayed where it was.
//
// These are bindings of the "only when it can" kind (Performable): the key
// scrolls the history when there is one, and goes on to the program when the
// terminal has none to scroll — a full-screen program's alternate screen, which
// is where vim, less and a bastion's menu need their own PageUp.
func scrollKeybinds() []terminal.Keybind {
	return []terminal.Keybind{
		{Mods: 0, Key: ui.KeyPageUp, Action: terminal.ActionScrollPageUp, Performable: true},
		{Mods: 0, Key: ui.KeyPageDown, Action: terminal.ActionScrollPageDown, Performable: true},
	}
}
