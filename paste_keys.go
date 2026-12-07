package main

import (
	"runtime"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
)

// pasteKeybinds is the terminal's paste key: Control+Shift+V, and never
// Control+V.
//
// On Windows mygo's defaults bind Control+V to paste whenever the clipboard
// holds something (Windows Terminal's habit). That takes the key from the
// programs people run here: in vim Control+V starts block-wise visual
// selection, which becomes impossible with a copy on the clipboard — almost
// always the case after copying the text to edit. So Control+V goes back to
// the program (as written, Control+V is the byte 0x16, the same key both
// Windows Terminal and every terminal that has no clipboard binding send),
// and paste stays on Control+Shift+V (and Shift+Insert, from the defaults).
//
// The other platforms already work this way; the binds are given anyway so
// the keys hold one meaning on all three.
func pasteKeybinds() []terminal.Keybind {
	return []terminal.Keybind{
		{Mods: ui.Ctrl, Key: ui.KeyV, Action: terminal.ActionNone},
		{Mods: ui.Ctrl | ui.Shift, Key: ui.KeyV, Action: terminal.ActionPaste},
		// macOS pastes with Command+V; leave it alone.
		{Mods: ui.Super, Key: ui.KeyV, Action: terminal.ActionPaste},
	}
}

// pasteIsCtrlShiftV says whether the user's paste key is Control+Shift+V
// rather than a platform key: true everywhere but macOS, where Command+V
// pastes. Menus and the shortcut list read it.
func pasteIsCtrlShiftV() bool { return runtime.GOOS != "darwin" }
