# Release notes

The release workflow reads the section whose heading is the tag being built
(`## v2.4.4` for tag `v2.4.4`). Add that section before tagging: a tag without
one fails the release instead of publishing empty notes.

## v2.4.4

### Tabs

- Many sessions now share the strip: tabs divide the available width and
  shrink together instead of raising a horizontal scroll bar across the tab
  list.
- A narrow tab drops its close button first, then its status dot, then its
  side padding; the title stays, truncated with an ellipsis. Closing still
  works from the tab's context menu or `Ctrl+Shift+W`.
- Dragging a tab to reorder it, the active-tab look, and the background
  output pulse are unchanged.

### Title bar

- The `+` (new host) button is now an accent-outlined rounded chip, so it no
  longer reads as another window control beside minimize, maximize and close.

## v2.4.3

### Dependencies

- mygo v0.8.3 -> v0.11.1; indirect dependencies follow, including
  `klauspost/compress` 1.18.3 -> 1.18.6.

### Terminal and file panel

- A file dropped on the terminal uploads to the file panel again: mygo's
  terminal now takes file drops itself, and `OnDrop` keeps GoTerm's upload
  instead of pasting the path.
- The SFTP directory listing is a virtual `ui.List`: only the rows in view
  are built, so large folders no longer cost every frame.
- The sidebar split keeps the 180-520 DIP width range that settings already
  enforced.

### Window and build

- `NoExitMessage`: the session banner is the only "disconnected" line.
- Windows builds use `mygo_nowebview`: the WebView2 loader and the strings
  antivirus heuristics flag leave the executable.
