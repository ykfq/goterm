# GoTerm

**A desktop SSH terminal written in pure Go** with first-class support for
[trzsz](https://github.com/trzsz/trzsz) file transfer (`trz`/`tsz`, and classic `lrzsz` `rz`/`sz` too),
a native user interface drawn by [mygo](https://mygo.egoist.dev) and
[Ghostty's terminal emulator](https://ghostty.org) (libghostty-vt, loaded at runtime).

No WebView2, no Chromium, no Node, no frontend build: the window, the tabs, the settings and the
terminal are all Go. That is also why memory stays bounded when a session prints a hundred megabytes
(4 MB of output queue + an 8 MB scrollback, then SSH backpressure).

**English** · [简体中文](README.zh-CN.md) · [Migration ledger](plan2.md) · [1.x ledger](plan.md)

---

## Status: 2.0 preview

This branch (`mygo-native`) replaces the 1.4.0 Wails/Vue/xterm frontend. What works today:

- SSH with password, private key and ssh-agent authentication; jump hosts; 2FA one-time codes;
  host-key trust on first use (a changed key is refused); keepalive with an idle window.
- Native host list with groups and search; host editor (host, port, user, auth, jump host, 2FA).
- Tabs: several sessions, duplicate without a second login, reconnect, close.
- **Switching tabs puts the keyboard in the terminal** — type immediately, no second click.
- Real terminal: colours, mouse reporting, scrollback, selection, copy/paste, search
  (Ctrl+Shift+F), IME composition at the cursor, OSC 52 copy. Paste is **Ctrl+Shift+V**
  (Shift+Insert too): **Ctrl+V goes to the program as typed**, so it stays vim's block-wise
  visual selection.
- Session logging to `%APPDATA%\goterm\logs` (off by default, switchable at runtime).
- **Keyword highlighting** for plain output (`cat`, `tail`, `head`, `ps`, `tee`, `less`, batch
  `top`, logs): severities, addresses, URLs, timestamps, shell/bash vocabulary, syslog and nginx.
  A program that paints its own colours (`vim`, `top`, a bastion menu) and lines the program
  already coloured are left alone. Your own rules take a colour per line. Switchable at runtime.
- **SFTP file panel**: double-click a session in the sidebar's *SFTP sessions* list (or Ctrl+Shift+E,
  the tab menu, `--files`) and it opens beside that terminal; the splitter resizes it, and the
  terminal gives up exactly the room it takes. Browse, upload, download, make folders, rename,
  delete, refresh, with progress. Drop files on the panel — or on the terminal — to upload them.
  It rides the session's own SSH connection, so no second login.
- **Host import/export**: one sealed file (scrypt + AES-256-GCM) with hosts and their passwords,
  through native file dialogs.
- **trzsz and lrzsz**: `trz`/`tsz` and `rz`/`sz` are handled inside the session's byte stream
  (trzsz-go with ZMODEM enabled), with the progress bar drawn in the terminal; downloads land in
  `%APPDATA%\goterm\downloads`.
- Settings in `settings.json`: theme, font family/size, scrollback (MB), logging, remote encoding
  (UTF-8/GB18030/Big5/Shift_JIS), select-to-copy, double-click word separators, idle hours, data
  directory.

**MobaXterm syntax files** import too: Settings → Behavior → *Import .msyn…* reads one as regular
expressions, keeps every branch that compiles and lists the ones that do not — those files are .NET
regexes and a damaged one is normal.

Not ported yet (tracked in [plan2.md](plan2.md)): resizing the scrollback of an open terminal
(reconnect applies it; the terminal engine has no call for it).

## Build

Requirements: Go 1.27.3 or later. Nothing else.

```powershell
go build -tags=mygo_nowebview -o bin\goterm.exe .
.\bin\goterm.exe
```

A program not built by the mygo CLI downloads `libghostty-vt` once into
`%LOCALAPPDATA%\mygo\natives` and verifies its hash. To package the app the way releases are made:

```powershell
$env:GOFLAGS='-tags=mygo_nowebview'
go tool mygo build -platform windows/amd64 -o out -skip-installer
# out\windows-amd64\GoTerm.exe + ghostty-vt.dll
```

`mygo_nowebview` leaves WebView2's loader out of the Windows executable. The
app draws native UI only, so nothing else changes: the code and strings it
drops are the kind antivirus heuristics mistake for a browser engine.

The release workflow builds a zip with both files, the licence and checksums.

## Using it

- **New host** (Ctrl+Shift+T), fill in the address and pick an authentication method, then
  double-click the host in the sidebar.
- **Find** in the terminal: Ctrl+Shift+F. **Paste**: Ctrl+Shift+V (Ctrl+V is the program's).
  **File panel**: Ctrl+Shift+E. **Close tab**: Ctrl+Shift+W. **Settings**: Ctrl+,.
- **Duplicate / Reconnect**: right-click a tab. Drop files on the terminal to upload them.
- `goterm.exe --connect <host-id>` opens a saved host at start-up; add `--files` to bring up its
  file panel too.

Passwords live in Windows Credential Manager (or a sealed file where there is no key ring) and are
never written to `hosts.json`. Session logs record the server's bytes before decoding, so they match
what SSH delivered.

## License

Apache License 2.0 — see [LICENSE](LICENSE) and [NOTICE](NOTICE).
