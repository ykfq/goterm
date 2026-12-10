package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"github.com/ykfq/goterm/internal/appdir"
	"github.com/ykfq/goterm/internal/encode"
	"github.com/ykfq/goterm/internal/fonts"
	"github.com/ykfq/goterm/internal/hoststore"
	"github.com/ykfq/goterm/internal/secrets"
	"github.com/ykfq/goterm/internal/settings"
	"github.com/ykfq/goterm/internal/sshx"
)

// Version is what the status bar and About show.
const Version = "2.4.3"

// App is GoTerm's state. In 1.x this type was a Wails service and the frontend
// called it over IPC; now it is an ordinary Go value that the view reads on the
// main thread and background work updates through win.Update.
type App struct {
	win *mygo.Window

	mgr    *sshx.Manager
	hosts  *hoststore.Store
	secs   *secrets.Store
	dir    string
	prefs  settings.Settings
	prefOK bool

	fonts []string

	tabs   []*Tab
	active int

	// The tab being dragged, -1 when none.
	dragFrom int
	dragDX   float32
	// A reorder requested while the tab row was being built; applied once the
	// row finishes so the loop does not see the slice change under it.
	pendingMoveFrom int
	pendingMoveTo   int

	// startHost is --connect: a saved host to open once the window exists.
	startHost string
	// startFiles is --files: show the file panel for that first session.
	startFiles bool

	query        string
	selectedHost string
	openGroups   map[string]bool

	showSettings bool
	// highlightText is the keyword field's text while the settings dialog is
	// open. It is the field's own state, not a rendering of prefs: rebuilding
	// it from the parsed rules every frame would eat the newline the user just
	// typed, which is exactly why Enter "did not add a line".
	highlightText string
	// themeSource is the source mygo was last told to draw with (see
	// applyAppearance).
	themeSource    mygo.ThemeSource
	showKnownHosts bool
	showHostEditor bool
	showAbout      bool
	settingsPage   int

	editor HostEditor

	prompt *Prompt
	// queueMu guards the work queued for the window loop when there is no window
	// to run it (tests): see post and runQueue.
	queueMu sync.Mutex
	queue   []func()

	// promptMu guards the handoff of prompt from a dial goroutine to the window.
	// Everything else reads and writes it on the UI thread, which the window
	// loop already serializes; this pair is the one that crosses.
	promptMu sync.Mutex

	// msynNotice and msynSkipped are what the last .msyn import said: the count
	// it kept, and one line per branch that did not compile.
	msynNotice  string
	msynSkipped []string

	confirm  *Confirm
	pasteAsk *PasteAsk
	vault    *Vault
	status   string

	// logDir and configPath are resolved once; the settings dialog shows them.
	logDir      string
	configPath  string
	downloadDir string

	// sidebarHidden folds the host list away (Ctrl+Shift+B). The width it had
	// is kept, so showing it again restores what the user chose.
	sidebarHidden bool

	// diary is the keepalive log file, when it could be opened (see openDiary).
	diary *os.File
	// markSrc is the window's title-bar icon, decoded once from the embedded
	// artwork.
	markSrc ui.ImageSource

	mu sync.Mutex
}

// Tab is one terminal tab: a remote PTY, its emulator and what the tab bar
// shows.
type Tab struct {
	ID     string
	HostID string
	Title  string
	Status string // connecting | connected | closed | failed
	Err    string

	Sess *sshx.Session
	Term *terminal.Terminal
	// Screen is what the terminal reads and writes for the life of the tab; a
	// reconnect swaps the session behind it rather than replacing the terminal,
	// so the scrollback survives.
	Screen *tabScreen
	Conn   io.Closer
	Focus  ui.Handle

	Cfg sshx.Config
	OV  hoststore.ConnectOverrides

	LogPath string
	Via     string

	// FilesWidth is the SFTP panel's width for this tab. The splitter beside
	// the panel drags it; clampFilesWidth keeps it to half the window.
	FilesWidth float32

	// Inactive holds output that arrived while this tab was not the visible
	// one, so the tab bar can pulse until the user looks. It is set from the
	// output pipeline's own goroutine and read on the UI thread.
	Inactive atomic.Bool
	// lastActivity is when the tab last showed something new, in Unix nanos.
	lastActivity atomic.Int64
	// flashUntil is when the blue "new output" dot stops blinking.
	flashUntil time.Time

	SearchOpen    bool
	SearchQuery   string
	SearchTotal   int
	SearchCurrent int
	Searching     bool

	// SFTP is the file panel for this tab, nil until it is first opened.
	SFTP *SFTPPanel

	Started time.Time
	titleMu sync.Mutex

	// AuthFailures counts refused secret prompts, so the dialog can stop at
	// three instead of looping forever.
	AuthFailures int
}

const (
	StatusConnecting = "connecting"
	StatusConnected  = "connected"
	StatusClosed     = "closed"
	StatusFailed     = "failed"
)

// NewApp opens the state directory, the host store and the SSH manager.
func NewApp() (*App, error) {
	dir, err := appdir.Dir()
	if err != nil {
		return nil, fmt.Errorf("locate data directory: %w", err)
	}
	secs, err := secrets.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("open credential store: %w", err)
	}
	hosts, err := hoststore.Open(dir, secs)
	if err != nil {
		return nil, fmt.Errorf("open host store: %w", err)
	}
	hostKeys := sshx.NewHostKeyStore(filepath.Join(dir, "known_hosts.json"))
	mgr := sshx.NewManager(hostKeys)

	prefs := settings.Load(filepath.Join(dir, "settings.json"))
	mgr.SetIdleTimeout(sshx.IdleTimeout(prefs.IdleTimeoutHours))
	// Every setting the manager acts on has to be handed over here as well as
	// from applySettings: this is the path a saved file takes on start-up, and
	// applySettings only runs when a control is touched. A switch that reads
	// "on" in the dialog and does nothing until the next click is worse than no
	// switch at all.
	mgr.SetNudge(sshx.NudgeOptions{
		On:    prefs.IdleNudge,
		Every: time.Duration(prefs.IdleNudgeSeconds) * time.Second,
	})
	logDir, err := appdir.Path("logs")
	if err != nil {
		return nil, fmt.Errorf("locate log directory: %w", err)
	}
	downloadDir, err := appdir.Path("downloads")
	if err != nil {
		return nil, fmt.Errorf("locate download directory: %w", err)
	}
	if err := os.MkdirAll(downloadDir, 0o755); err != nil {
		return nil, fmt.Errorf("create download directory: %w", err)
	}
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return nil, fmt.Errorf("create log directory: %w", err)
	}
	if _, err := mgr.ConfigureSessionLogging(prefs.SessionLogging, logDir); err != nil {
		log.Printf("goterm: session logging: %v", err)
	}

	a := &App{
		mgr:             mgr,
		hosts:           hosts,
		secs:            secs,
		dir:             dir,
		prefs:           prefs,
		prefOK:          true,
		openGroups:      map[string]bool{},
		dragFrom:        -1,
		pendingMoveFrom: -1,
		pendingMoveTo:   -1,
		logDir:          logDir,
		downloadDir:     downloadDir,
		configPath:      filepath.Join(dir, "settings.json"),
	}
	if list, err := fonts.List(); err == nil {
		for _, f := range fonts.Monospace(list) {
			a.fonts = append(a.fonts, f.Name)
		}
	}
	mgr.SetEmitter(func(topic string, payload any) {
		switch topic {
		case sshx.EventClosed:
			ev, ok := payload.(sshx.ClosedEvent)
			if !ok {
				return
			}
			a.post(func() { a.sessionClosed(ev) })
		case sshx.EventNotice:
			ev, ok := payload.(sshx.NoticeEvent)
			if !ok {
				return
			}
			a.post(func() {
				if ev.Level == "warn" || ev.Level == "error" {
					a.status = ev.Message
					if a.win != nil {
						a.win.Invalidate()
					}
				}
			})
		case sshx.EventSFTPProgress:
			ev, ok := payload.(sshx.SFTPProgressEvent)
			if !ok {
				return
			}
			a.post(func() {
				for _, t := range a.tabs {
					if t.Sess == nil || t.Sess.ID() != ev.SessionID || t.SFTP == nil {
						continue
					}
					t.SFTP.Progress = sftpProgressText(ev)
				}
				if a.win != nil {
					a.win.Invalidate()
				}
			})
		}
	})
	return a, nil
}

// post runs fn on the UI thread when there is a window, and directly before
// one exists (which is only during start-up).
func (a *App) post(fn func()) {
	if a.win != nil {
		a.win.Update(fn)
		return
	}
	// No window: a test is driving this app. Queue the work and let the next
	// frame run it on the frame's goroutine, which is what the window loop does
	// with it in a real run. Running it here instead would put a dial goroutine
	// inside state the frame is drawing — the race the detector kept reporting.
	a.queueMu.Lock()
	a.queue = append(a.queue, fn)
	a.queueMu.Unlock()
}

// runQueue runs what the window loop would have run, on the caller's goroutine.
// A frame calls it, so a post's effect is visible in the next frame a test
// builds, and only ever from one goroutine at a time.
func (a *App) runQueue() {
	for {
		a.queueMu.Lock()
		queued := a.queue
		a.queue = nil
		a.queueMu.Unlock()
		if len(queued) == 0 {
			return
		}
		for _, fn := range queued {
			fn()
		}
	}
}

// Open creates the main window and the menu.
func (a *App) Open() {
	a.themeSource = themeSourceFor(a.prefs.Theme)
	mygo.Theme.SetSource(a.themeSource)
	a.win = mygo.NewWindow(mygo.WindowOptions{
		Title:     "GoTerm",
		Width:     1200,
		Height:    800,
		MinWidth:  760,
		MinHeight: 480,
		StateKey:  "main",
		Content:   ui.View(a.view),
		// The view draws the title bar (mark, name and tabs in one row), and
		// the menu bar stays out of sight until Alt or F10 — its shortcuts
		// work regardless. Together that is one chrome row where there were
		// three, which is rows of terminal the window did not have.
		TitleBarStyle:   mygo.TitleBarHidden,
		TitleBarHeight:  30,
		AutoHideMenuBar: true,
	})
	// The same mark mygo bakes into the executable, so the window matches the
	// file it was started from.
	if err := a.win.SetIcon(appIconPNG); err != nil {
		log.Printf("goterm: window icon: %v", err)
	}
	a.installMenu()
	a.openDiary()
	a.win.OnClosed(func() { a.Close() })

	// Keepalive defends whatever is on screen. A bastion hangs up a connection
	// that has sent nothing for long enough whatever the user is doing with the
	// keyboard, so a quiet-but-visible window must keep probing; only a window
	// nobody can see is allowed to fall silent (see sshx.SetDetached).
	//
	// Losing focus is not "nobody can see it": a terminal sits behind the editor
	// you are working in, or on the second monitor, all day. Counting a blur as
	// absence used to stop the probes — and the idle keystreaks — after the idle
	// window, which is why a JumpServer session went away at the hour mark. The
	// window being minimised is the signal; focus is not.
	syncAway := func() {
		a.mgr.SetDetached(a.win.IsMinimized())
	}
	a.win.OnFocus(syncAway)
	a.win.OnBlur(syncAway)

	if hosts := a.hosts.List(); len(hosts) > 0 && a.selectedHost == "" {
		if h, ok := a.hosts.Get(a.prefs.LastHostID); ok {
			a.selectedHost = h.ID
		}
	}
	if a.startHost != "" {
		a.connectHost(a.startHost)
	}
}

// Close releases every session and persists what changed.
// openDiary starts the keepalive diary: one small file that says what the app
// was told, what it sent, and how each session ended. Without it every "it still
// disconnects" report is answered by reading code, which is how this feature
// took four rounds.
func (a *App) openDiary() {
	if a.logDir == "" {
		return
	}
	path := filepath.Join(a.logDir, "keepalive.log")
	if st, err := os.Stat(path); err == nil && st.Size() > 1<<20 {
		_ = os.Remove(path) // 1 MB of history is plenty; start over
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		log.Printf("goterm: keepalive diary: %v", err)
		return
	}
	a.diary = f
	a.mgr.SetDiag(f)
}

func (a *App) Close() {
	if a.diary != nil {
		// Left open on purpose: closing the sessions writes their last lines,
		// and the process exit closes the file anyway.
		_ = a.diary.Sync()
	}
	if a.mgr != nil {
		// CloseAll ends every session, which announces itself to the window;
		// doing that on its own goroutine keeps quit from waiting on a frame.
		go a.mgr.CloseAll()
	}
	a.savePrefs()
}

func (a *App) savePrefs() {
	a.prefs.LastHostID = a.selectedHost
	if err := a.prefs.Save(a.configPath); err != nil {
		log.Printf("goterm: save settings: %v", err)
	}
}

// themeSourceFor maps the theme setting to the source mygo draws with.
func themeSourceFor(theme string) mygo.ThemeSource {
	switch theme {
	case "light":
		return mygo.ThemeLight
	case "dark":
		return mygo.ThemeDark
	}
	return mygo.ThemeSystem
}

// applyAppearance makes mygo and every open terminal follow the theme setting.
//
// It pushes the source only when it changes, and only with a window: pushing a
// theme is a trip through mygo's main loop, and a headless view (the tests) has
// no loop to arrive on, so the call would wait for a frame that never comes.
// Open sets the first source itself, before there is a window.
func (a *App) applyAppearance() {
	if a.win == nil {
		return
	}
	src := themeSourceFor(a.prefs.Theme)
	if src == a.themeSource {
		return
	}
	a.themeSource = src
	mygo.Theme.SetSource(src)
}

func (a *App) terminalTheme() *terminal.Theme {
	if a.prefs.Theme == "light" {
		return terminal.LightTheme()
	}
	if a.prefs.Theme == "dark" {
		return terminal.DarkTheme()
	}
	return nil // follows the window
}

// current returns the active tab, or nil.
func (a *App) current() *Tab {
	if a.active < 0 || a.active >= len(a.tabs) {
		return nil
	}
	return a.tabs[a.active]
}

// newTab appends an empty tab and focuses it.
func (a *App) newTab(title, hostID string) *Tab {
	t := &Tab{
		ID:      fmt.Sprintf("tab-%d", time.Now().UnixNano()),
		HostID:  hostID,
		Title:   title,
		Status:  StatusConnecting,
		Started: time.Now(),
	}
	a.tabs = append(a.tabs, t)
	a.active = len(a.tabs) - 1
	return t
}

// selectTab switches tabs and gives the terminal the keyboard. This is the
// whole of requirement 1: the request waits while the pane is hidden and
// lands the moment it is shown, so the user can type without clicking again.
func (a *App) selectTab(i int) {
	if i < 0 || i >= len(a.tabs) || i == a.active {
		return
	}
	a.active = i
	if t := a.current(); t != nil {
		t.Focus.Focus()
		// Looking at the tab is the acknowledgement the pulse asked for.
		t.Inactive.Store(false)
		t.flashUntil = time.Time{}
	}
}

// noteActivity is what the output pipeline calls: it records that a tab has
// something new and, when the tab is not the visible one, asks the view to
// blink its dot.
func (a *App) noteActivity(t *Tab) {
	if t == nil {
		return
	}
	t.lastActivity.Store(time.Now().UnixNano())
	if a.current() == t {
		return
	}
	t.Inactive.Store(true)
}

// newOutputTabs lists the tabs whose dot should be lit: output arrived there
// while it was hidden, and the user has not looked since.
func (a *App) newOutputTabs() []*Tab {
	var out []*Tab
	for _, t := range a.tabs {
		if t.Inactive.Load() {
			out = append(out, t)
		}
	}
	return out
}

// moveTab reorders the tab bar, keeping the same tab active and focused.
func (a *App) moveTab(from, to int) {
	if from < 0 || to < 0 || from >= len(a.tabs) || to >= len(a.tabs) || from == to {
		return
	}
	activeTab := a.current()
	t := a.tabs[from]
	a.tabs = append(a.tabs[:from], a.tabs[from+1:]...)
	tail := append([]*Tab{t}, a.tabs[to:]...)
	a.tabs = append(a.tabs[:to], tail...)
	if activeTab != nil {
		for i, candidate := range a.tabs {
			if candidate == activeTab {
				a.active = i
				break
			}
		}
	}
	if a.win != nil {
		a.win.Invalidate()
	}
}

// focusTerminal brings the keyboard back to the active terminal, unless a
// dialog or a text field owns it.
func (a *App) focusTerminal() {
	if t := a.current(); t != nil && t.Term != nil {
		t.Focus.Focus()
	}
}

// closeTab closes one terminal and its session.
func (a *App) closeTab(i int) {
	if i < 0 || i >= len(a.tabs) {
		return
	}
	t := a.tabs[i]
	a.tabs = append(a.tabs[:i], a.tabs[i+1:]...)
	if a.active >= len(a.tabs) {
		a.active = len(a.tabs) - 1
	}
	a.active = max(a.active, 0)
	go func() {
		if t.Term != nil {
			_ = t.Term.Close()
		}
		if t.Sess != nil {
			_ = t.Sess.Close()
		}
	}()
	a.focusTerminal()
}

// sessionClosed updates the tab when the remote side hangs up.
func (a *App) sessionClosed(ev sshx.ClosedEvent) {
	for _, t := range a.tabs {
		if t.Sess != nil && t.Sess.ID() == ev.SessionID {
			t.Status = StatusClosed
			t.Err = ev.Reason
			break
		}
	}
	if a.win != nil {
		a.win.Invalidate()
	}
}

// connectHost dials a saved host into a new tab.
func (a *App) connectHost(hostID string) {
	h, ok := a.hosts.Get(hostID)
	if !ok {
		// --connect accepts a name too, as a person types it.
		for _, candidate := range a.hosts.List() {
			if strings.EqualFold(candidate.Name, hostID) {
				h, ok = candidate, true
				break
			}
		}
	}
	if !ok {
		a.status = "That host is gone."
		return
	}
	hostID = h.ID
	a.selectedHost = hostID
	a.savePrefs()
	a.connect(hostID, h.Name, hoststore.ConnectOverrides{}, nil)
}

func (a *App) connect(hostID, title string, ov hoststore.ConnectOverrides, existing *Tab) {
	t := existing
	if t == nil {
		t = a.newTab(title, hostID)
	}
	t.Status = StatusConnecting
	t.Err = ""
	t.OV = ov
	if h, ok := a.hosts.Get(hostID); ok && h.TwoFactor && t.OV.TwoFactorCode == "" {
		a.askOTP(t, h)
		return
	}
	go a.dial(t)
}

// dial opens the SSH session and, on success, the terminal. Errors that mean
// "the UI must ask something" turn into native prompts and a retry; everything
// else becomes a tab status the user can act on.
func (a *App) dial(t *Tab) {
	cfg, err := a.hosts.SSHConfigWith(t.HostID, 100, 30, t.OV)
	if err != nil {
		a.connectError(t, err)
		return
	}
	t.Cfg = cfg
	sess, err := a.mgr.Connect(cfg)
	if err != nil {
		a.connectError(t, err)
		return
	}
	a.post(func() {
		t.Sess = sess
		t.Status = StatusConnected
		t.Via = viaText(cfg)
		if info := sess.Info(); info.LogPath != "" {
			t.LogPath = info.LogPath
		}
		a.startTerminal(t)
	})
}

// connectError classifies a failure and, where the user can fix it, asks.
func (a *App) connectError(t *Tab, err error) {
	msg := err.Error()
	proxy := strings.Contains(msg, "(proxy)")
	switch {
	case errors.Is(err, hoststore.ErrTwoFactorRequired):
		// The code is one-shot: it belongs to a 30-second window and is never
		// stored, so every connect (a reconnect included) starts without one.
		if h, ok := a.hosts.Get(t.HostID); ok {
			a.askOTP(t, h)
			return
		}
		a.failTab(t, err)
	case errors.Is(err, hoststore.ErrPasswordRequired):
		a.askSecret(t, promptPassword, proxy, "")
	case errors.Is(err, sshx.ErrPassphraseRequired):
		a.askSecret(t, promptPassphrase, proxy, "")
	case isAuthFailure(err) && a.hostUsesPassword(t):
		// A saved password can be wrong, and the SSH stack has no sentinel for
		// that. Ask again, but stop after three refusals instead of looping.
		t.AuthFailures++
		if t.AuthFailures <= 3 {
			a.askSecret(t, promptPassword, proxy, authFailureText(t.AuthFailures))
			return
		}
		a.post(func() {
			t.Status = StatusFailed
			t.Err = friendlyError(err)
			a.status = friendlyError(err)
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	default:
		a.failTab(t, err)
	}
}

// failTab turns a failure into the tab's status and the status bar's one line.
func (a *App) failTab(t *Tab, err error) {
	a.post(func() {
		msg := friendlyError(err)
		t.Status = StatusFailed
		t.Err = msg
		a.status = msg
		if a.win != nil {
			a.win.Invalidate()
		}
	})
}

// hostUsesPassword tells whether another password attempt makes sense: a
// key-only host would just fail the same way.
func (a *App) hostUsesPassword(t *Tab) bool {
	h, ok := a.hosts.Get(t.HostID)
	if !ok {
		return false
	}
	auth := h.AuthType
	if auth == "" {
		auth = t.Cfg.AuthType
	}
	return auth == "password" || h.TwoFactor
}

func friendlyError(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "unable to authenticate"):
		return "Authentication failed. Check the password, the key, or the account."
	case strings.Contains(msg, "connection refused"):
		return "The server refused the connection on that port."
	case strings.Contains(msg, "i/o timeout"), strings.Contains(msg, "deadline exceeded"):
		return "The connection timed out. Check the address and any jump host."
	case strings.Contains(msg, "host key"):
		return msg
	default:
		return msg
	}
}

// startTerminal builds the emulator for a connected tab. It runs on the main
// thread because creating a terminal sets up the view-side resources.
func (a *App) startTerminal(t *Tab) {
	conn, err := newTransferConn(t.Sess, encode.Parse(a.prefs.Encoding), dialogs{app: a})
	if err != nil {
		t.Status = StatusFailed
		t.Err = err.Error()
		return
	}
	conn.notice = func(msg string) {
		a.post(func() {
			a.status = msg
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}
	conn.SetHighlight(a.prefs.Highlight)
	conn.SetWords(a.prefs.HighlightWords)
	conn.SetPatterns(a.prefs.MSYN)
	// The tab bar marks every tab but the one being looked at. The check runs
	// on the terminal's read goroutine, so it touches only atomics.
	conn.tick = func() {
		t.lastActivity.Store(time.Now().UnixNano())
		if a.current() != t {
			t.Inactive.Store(true)
		}
	}
	// The screen outlives the sessions on it: a reconnect keeps the terminal,
	// the scrollback, the font size and the theme, and only the shell behind it
	// is new.
	//
	// The terminal itself is built on the first connect and never again for
	// this tab. Building one and throwing it away is not a no-op: New starts
	// reading its Conn at once, and the Conn is the screen — so a discarded
	// terminal stays alive as a second reader of the same session, and the two
	// take turns eating its bytes. That is what a reconnect did: the new
	// shell's first output went to a terminal no view shows, the visible one
	// received the rest cut into pieces, and the tab looked stuck with text
	// landing on the line the cursor was on.
	fresh := needsTerminal(t)
	if fresh {
		t.Screen = newTabScreen()
		if !a.buildTerminal(t) {
			return
		}
	}
	t.Screen.attach(conn)
	t.Conn = conn
	if !fresh {
		// A new shell behind an old screen. Whatever the last program left on
		// the emulator — a hidden cursor, the alternate screen, the kitty
		// keyboard flags — is undone here, and the screen itself is kept.
		t.Term.Feed([]byte(terminalReset))
		t.Term.Feed([]byte("\r\n"))
	}
	t.Focus.Focus()
	if a.startFiles {
		a.startFiles = false
		a.toggleSFTP(t)
	}
	if a.win != nil {
		a.win.Invalidate()
	}
}

// needsTerminal says whether this connect has to build the tab's terminal: the
// first one, and never a reconnect. It is a function rather than two nil checks
// at the call site because the invariant is the one a reconnect broke.
func needsTerminal(t *Tab) bool { return t.Term == nil || t.Screen == nil }

// buildTerminal constructs the tab's emulator and stores it — once per tab, on
// the first connect. A reconnect never calls it (see startTerminal): a terminal
// is a reader of the screen, and a tab has exactly one.
//
// It reports whether there is a terminal to show; an engine that will not load
// is the tab's error, as it always was.
func (a *App) buildTerminal(t *Tab) bool {
	term, err := terminal.New(terminal.Options{
		Conn:       t.Screen,
		Font:       terminal.Font{Family: a.prefs.FontFamily, Size: float32(a.prefs.FontSize)},
		Scrollback: a.prefs.ScrollbackMB << 20,
		Theme:      a.terminalTheme(),
		// A bar, not a block: at this font size a block cursor sits on top of
		// the character it is next to and reads as a reversed cell.
		Cursor: terminal.CursorBar,
		// The session banner already says the connection closed, so the
		// emulator does not also print "[Disconnected]".
		NoExitMessage: true,
		// Pastes are cleaned of terminal control sequences and a multi-line
		// paste asks first (see paste.go).
		OnPaste: func(d transfer.Data) bool { return a.pasteText(t, d) },
		// A file dropped on the terminal uploads to the file panel's
		// directory; the library's default is to paste its path.
		OnDrop: func(paths []string) bool {
			if t.Sess == nil {
				return false
			}
			a.post(func() { a.sftpUploadPaths(t, paths) })
			return true
		},
		// Ctrl+Shift+V pastes, and PageUp/PageDown scroll the history when
		// there is one (see paste_keys.go and scroll_keys.go).
		Keybinds: append(pasteKeybinds(), scrollKeybinds()...),
		CopyOnSelect: func() terminal.CopyOnSelect {
			if a.prefs.CopyOnSelect {
				return terminal.CopyOnSelectClipboard
			}
			return terminal.CopyOnSelectNone
		}(),
		OnTitle: func(title string) {
			a.post(func() {
				if title != "" {
					t.Title = title
					if a.win != nil {
						a.win.Invalidate()
					}
				}
			})
		},
		OnSearch: func(s terminal.SearchStatus) {
			a.post(func() {
				t.SearchTotal = s.Total
				t.SearchCurrent = s.Selected
				t.Searching = s.Searching
				if a.win != nil {
					a.win.Invalidate()
				}
			})
		},
	})
	if err != nil {
		t.Status = StatusFailed
		t.Err = "Terminal engine: " + err.Error()
		return false
	}
	t.Term = term
	// The word a double click selects ends at the user's separators, when the
	// terminal library has them (mygo's Terminal; older ones do not).
	if sw, ok := any(term).(interface{ SetWordSeparators(string) }); ok {
		sw.SetWordSeparators(a.prefs.WordSeparators)
	}
	return true
}

// terminalReset is what a tab is fed to put the emulator back into a state a
// shell can use, without touching the scrollback.
//
// A full-screen program that dies without cleaning up — a bastion's asset menu,
// a monitoring TUI, a `tmux` that was killed — leaves the emulator in whatever
// modes it had set: the cursor hidden, the alternate screen up, mouse and focus
// reporting on, and the kitty keyboard flags pushed, which is why every
// following keypress goes out as `\x1b[99;5u` and the shell echoes `9;5u` at you
// instead of interrupting anything. Closing the tab was the only way out.
//
// Each line undoes one of those, and the last one is the soft reset (DECSTR)
// that sweeps whatever is left. None of them clear the screen or the
// scrollback: a reset that threw away the history would be a worse trade than
// the state it fixes.
const terminalReset = "\x1b[?25h" + // cursor visible again
	"\x1b[?1049l" + // leave the alternate screen, main screen and its history back
	"\x1b[?1000l\x1b[?1002l\x1b[?1003l" + // mouse tracking off
	"\x1b[?1006l\x1b[?1015l" + // the mouse encodings that go with it
	"\x1b[?1004l" + // focus reporting off
	"\x1b[?2004l" + // bracketed paste off
	"\x1b[=0;1u" + // kitty keyboard flags cleared, so keys are keys again
	"\x1b[!p" // DECSTR: the modes not named above

// resetTerminal puts the current terminal back into a usable state. The bytes
// go into the emulator only; the remote shell is not sent anything, so the user
// can type its own `reset` afterwards if the pty was left in a strange mode too.
func (a *App) resetTerminal(t *Tab) {
	if t == nil || t.Term == nil {
		return
	}
	t.Term.Feed([]byte(terminalReset))
	t.Focus.Focus()
	if a.win != nil {
		a.win.Invalidate()
	}
}

// sessionConn adapts a session to terminal.Options.Conn: reads are decoded,
// writes go to the remote PTY, and Close ends both.
type sessionConn struct {
	sess  *sshx.Session
	out   io.ReadCloser
	read  io.Reader
	close sync.Once
}

func newSessionConn(s *sshx.Session, enc encode.Name) (*sessionConn, error) {
	out, err := s.AttachOutput()
	if err != nil {
		return nil, err
	}
	return &sessionConn{sess: s, out: out, read: encode.Reader(out, enc)}, nil
}

func (c *sessionConn) Read(p []byte) (int, error) { return c.read.Read(p) }
func (c *sessionConn) Write(p []byte) (int, error) {
	if err := c.sess.Write(p); err != nil {
		return 0, err
	}
	return len(p), nil
}
func (c *sessionConn) Resize(cols, rows int) error { return c.sess.Resize(cols, rows) }
func (c *sessionConn) Close() error {
	var err error
	c.close.Do(func() {
		_ = c.out.Close()
		err = c.sess.Close()
	})
	return err
}

func viaText(cfg sshx.Config) string {
	if cfg.Proxy == nil {
		return ""
	}
	return cfg.Proxy.Target()
}

// applySettings persists and applies the settings dialog's changes.
func (a *App) applySettings() {
	a.prefs.Clamp()
	a.applyAppearance()
	a.mgr.SetIdleTimeout(sshx.IdleTimeout(a.prefs.IdleTimeoutHours))
	// The idle keystroke is what resets a shell's own timer and a bastion's
	// activity detector; it is on by default and switched off here or in the
	// dialog.
	a.mgr.SetNudge(sshx.NudgeOptions{
		On:    a.prefs.IdleNudge,
		Every: time.Duration(a.prefs.IdleNudgeSeconds) * time.Second,
	})
	if _, err := a.mgr.ConfigureSessionLogging(a.prefs.SessionLogging, a.logDir); err != nil {
		a.status = "Session logging: " + err.Error()
	}
	theme := a.terminalTheme()
	for _, t := range a.tabs {
		if t.Term == nil {
			continue
		}
		t.Term.SetFont(terminal.Font{Family: a.prefs.FontFamily, Size: float32(a.prefs.FontSize)})
		if theme != nil {
			t.Term.SetTheme(theme, theme)
		}
		if a.prefs.CopyOnSelect {
			t.Term.SetCopyOnSelect(terminal.CopyOnSelectClipboard)
		} else {
			t.Term.SetCopyOnSelect(terminal.CopyOnSelectNone)
		}
		if sw, ok := any(t.Term).(interface{ SetWordSeparators(string) }); ok {
			sw.SetWordSeparators(a.prefs.WordSeparators)
		}
		if sw, ok := t.Conn.(interface{ SetEncoding(encode.Name) }); ok {
			sw.SetEncoding(encode.Parse(a.prefs.Encoding))
		}
		if sw, ok := t.Conn.(interface{ SetHighlight(bool) }); ok {
			sw.SetHighlight(a.prefs.Highlight)
		}
		if sw, ok := t.Conn.(interface{ SetWords([]string) }); ok {
			sw.SetWords(a.prefs.HighlightWords)
		}
		if sw, ok := t.Conn.(interface {
			SetPatterns([]settings.PatternRule)
		}); ok {
			sw.SetPatterns(a.prefs.MSYN)
		}
	}
	if err := a.prefs.Save(a.configPath); err != nil {
		a.status = "Could not save settings: " + err.Error()
	}
	if a.win != nil {
		a.win.Invalidate()
	}
}

// reloadHosts refreshes the sidebar after a host change.
func (a *App) reloadHosts() {
	if a.win != nil {
		a.win.Invalidate()
	}
}

// hostGroups returns the host list grouped by the host's Group field, with
// the empty group last as "Ungrouped".
func (a *App) hostGroups() map[string][]hoststore.Host {
	out := map[string][]hoststore.Host{}
	for _, h := range a.hosts.List() {
		if a.query != "" {
			q := strings.ToLower(a.query)
			if !strings.Contains(strings.ToLower(h.Name), q) &&
				!strings.Contains(strings.ToLower(h.Host), q) &&
				!strings.Contains(strings.ToLower(h.User), q) {
				continue
			}
		}
		out[h.Group] = append(out[h.Group], h)
	}
	return out
}

// platformName is the status bar's platform column.
func platformName() string {
	switch runtime.GOOS {
	case "windows":
		return "Windows"
	case "darwin":
		return "macOS"
	default:
		return runtime.GOOS
	}
}

// secretBackend names the credential store honestly.
func (a *App) secretBackend() string {
	if a.secs == nil {
		return "none"
	}
	return string(a.secs.Backend())
}

// openURL opens a link with the system's browser.
func (a *App) openURL(url string) {
	if err := mygo.Shell.OpenExternal(url); err != nil {
		a.status = "Could not open link: " + err.Error()
	}
}

// exitDir is where the user's data lives, shown in settings.
func (a *App) exitDir() string { return a.dir }

func (a *App) pickFile(title string, filters []mygo.FileFilter) (string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent:  a.win,
		Title:   title,
		Filters: filters,
	})
	if err != nil || len(paths) == 0 {
		return "", err
	}
	return paths[0], nil
}

func (a *App) saveFile(title, defaultName string, filters []mygo.FileFilter) (string, error) {
	return mygo.Dialog.Save(mygo.SaveDialogOptions{
		Parent:      a.win,
		Title:       title,
		DefaultPath: defaultName,
		Filters:     filters,
	})
}
