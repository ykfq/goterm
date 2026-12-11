package main

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"github.com/ykfq/goterm/internal/hoststore"
	"github.com/ykfq/goterm/internal/sshx"
)

// view is the window's content: sidebar beside tabs, terminal and status bar,
// with every dialog layered over it.
func (a *App) view(c *ui.Context) {
	// Nothing runs before a frame that a background goroutine queued for it.
	a.runQueue()
	if a.status != "" {
		c.Toast(a.status)
		a.status = ""
	}
	// The commands that must work while a terminal has the keyboard. They are
	// registered on the window, so the terminal never sees these combinations.
	if c.Shortcut(ui.Ctrl|ui.Shift, ui.KeyF) {
		a.openFind()
	}
	if c.Shortcut(ui.Ctrl|ui.Shift, ui.KeyT) {
		a.openNewHost()
	}
	if c.Shortcut(ui.Ctrl|ui.Shift, ui.KeyW) {
		a.post(func() { a.closeTab(a.active) })
	}
	if c.Shortcut(ui.Ctrl|ui.Shift, ui.KeyE) {
		a.toggleSFTP(a.current())
	}
	if c.Shortcut(ui.Ctrl|ui.Shift, ui.KeyB) {
		a.toggleSidebar()
	}
	ui.Column(c).Fill().Children(func() {
		a.titleBar(c)
		ui.Row(c).Grow(1).Fill().AlignItems(ui.Stretch).Children(func() {
			if a.sidebarHidden {
				a.rail(c)
				// Fill, not just Grow: a column in a row sizes to its content
				// unless told otherwise, and the content-sized column is what
				// pulled the tab strip and the status bar into the middle of
				// the window when the sidebar was folded away.
				ui.Column(c).Grow(1).FillHeight().Children(func() { a.main(c) })
				return
			}
			split := ui.Split(c, &a.prefs.SidebarWidth,
				func() { a.sidebar(c) },
				func() { a.main(c) },
			).Fill().SplitReset(268).SplitLimits(ui.SplitLimits{FirstMin: 180, FirstMax: 520})
			if split.Changed() {
				a.prefs.Save(a.configPath)
			}
		})
	})

	a.settingsDialog(c)
	a.animate(c)
	a.hostEditorDialog(c)
	a.promptDialog(c)
	a.confirmDialog(c)
	a.pasteDialog(c)
	a.vaultDialog(c)
	a.knownHostsDialog(c)
	a.aboutDialog(c)
}

func (a *App) sidebar(c *ui.Context) {
	ui.Column(c).Fill().Background(c.Theme().Surface).Children(func() {
		ui.Row(c).Padding(10).Gap(6).Children(func() {
			ui.SearchField(c, &a.query).Placeholder("Search hosts").Grow(1)
			ui.Button(c, "+").Label("New host").Tooltip("New host (Ctrl+Shift+T)").OnClick(a.openNewHost)
			ui.Button(c, "‹").Label("Hide sidebar").Tooltip("Hide sidebar (Ctrl+Shift+B)").OnClick(a.toggleSidebar)
		})
		ui.Divider(c)
		ui.Scroll(c).Grow(1).Children(func() {
			hosts := a.hosts.List()
			all := a.hostGroups()
			if len(hosts) == 0 {
				ui.Column(c).Padding(20).Gap(10).Center().Children(func() {
					ui.Text(c, "No hosts yet").Bold()
					ui.Text(c, "Add a server to start a session.").FontSize(12).TextColor(c.Theme().TextMuted)
					if ui.Button(c, "Add host").Clicked() {
						a.openNewHost()
					}
				})
				return
			}
			for _, group := range orderedGroups(all) {
				a.groupView(c, group, all[group])
			}
		})
		ui.Divider(c)
		a.sftpSessions(c)
		ui.Divider(c)
		ui.Row(c).Padding(8).Gap(6).Children(func() {
			if ui.Button(c, "Settings").Clicked() {
				a.openSettings()
			}
			if ui.Button(c, "Known hosts").Clicked() {
				a.showKnownHosts = true
			}
		})
	})
}

// rail is the sidebar folded away: one narrow strip that keeps the way back
// visible, so a hidden panel never leaves the window looking broken.
// railWidth is the folded sidebar's strip: wide enough for the way back, and
// the band the title row keeps clear on the left so the tabs never sit over it.
const railWidth = 34

func (a *App) rail(c *ui.Context) {
	ui.Column(c).Width(railWidth).FillHeight().Background(c.Theme().Surface).Border(1, c.Theme().Border).Children(func() {
		ui.Row(c).Padding(6, 4).Justify(ui.Center).Children(func() {
			ui.Button(c, "›").Label("Show sidebar").Tooltip("Show sidebar (Ctrl+Shift+B)").OnClick(a.toggleSidebar)
		})
	})
}

// toggleSidebar folds the host list away and back. The width it had stays in
// the settings, so showing it again restores what the user chose.
func (a *App) toggleSidebar() {
	a.sidebarHidden = !a.sidebarHidden
	if a.win != nil {
		a.win.Invalidate()
	}
}

// orderedGroups lists group names, sorted, with Ungrouped first so the
// default never moves.
func orderedGroups(groups map[string][]hoststore.Host) []string {
	out := []string{}
	if g, ok := groups[""]; ok && len(g) > 0 {
		out = append(out, "")
	}
	names := make([]string, 0, len(groups))
	for name := range groups {
		if name != "" {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		return strings.ToLower(names[i]) < strings.ToLower(names[j])
	})
	return append(out, names...)
}

func (a *App) groupView(c *ui.Context, group string, list []hoststore.Host) {
	if len(list) == 0 {
		return
	}
	open, seen := a.openGroups[group]
	if !seen {
		open = true
	}
	title := group
	if title == "" {
		title = "Ungrouped"
	}
	header := ui.Row(c).Padding(10, 10, 4).Gap(6).Focusable()
	header.Children(func() {
		ui.Text(c, strings.ToUpper(title)).FontSize(10).Bold().TextColor(c.Theme().TextMuted)
		ui.Text(c, fmt.Sprint(len(list))).FontSize(10).TextColor(c.Theme().TextMuted)
	})
	if header.Clicked() {
		a.openGroups[group] = !open
	}
	if !open && a.query == "" {
		return
	}
	for _, h := range list {
		a.hostRow(c, h)
	}
}

func (a *App) hostRow(c *ui.Context, h hoststore.Host) {
	selected := h.ID == a.selectedHost
	row := ui.Row(c.Key("host-"+h.ID)).Padding(7, 10).Gap(8).Radius(6).Focusable()
	if selected {
		row.Background(c.Theme().SurfacePressed)
	} else if row.Hovered() {
		row.Background(c.Theme().SurfaceHover)
	}
	row.Children(func() {
		ui.Box(c).Size(7, 7).Radius(4).Background(c.Theme().Accent).Margin(0, 4, 0, 0)
		ui.Column(c).Grow(1).Gap(1).Children(func() {
			ui.Text(c, h.Name).MaxLines(1)
			ui.Text(c, hostSummary(h)).FontSize(10).TextColor(c.Theme().TextMuted).MaxLines(1)
		})
	})
	if row.Clicked() {
		a.selectedHost = h.ID
		a.prefs.LastHostID = h.ID
	}
	if row.DoubleClicked() {
		a.post(func() { a.connectHost(h.ID) })
	}
	row.Tooltip(fmt.Sprintf("%s@%s:%d", h.User, h.Host, h.Port))
	row.ContextMenu(func(m *ui.Menu) {
		if m.Item("Connect").Chosen() {
			a.post(func() { a.connectHost(h.ID) })
		}
		if m.Item("Edit…").Chosen() {
			a.post(func() { a.openEditHost(h.ID) })
		}
		m.Separator()
		if m.Item("Delete…").Danger().Chosen() {
			a.post(func() { a.deleteHost(h.ID) })
		}
	})
}

func (a *App) main(c *ui.Context) {
	col := ui.Column(c).Fill().Background(c.Theme().Background)
	col.Children(func() {
		t := a.current()
		if t == nil {
			a.welcome(c)
			a.statusBar(c)
			return
		}
		if t.Status != StatusConnected || t.Err != "" {
			a.sessionBanner(c, t)
		}
		if t.Term != nil && t.SearchOpen {
			a.findBar(c, t)
		}
		body := ui.Row(c).Grow(1).AlignItems(ui.Stretch)
		body.Children(func() {
			pane := ui.Column(c).Grow(1)
			pane.Children(func() {
				if t.Term != nil {
					terminal.View(c, t.Term).Bind(&t.Focus).Label("Terminal " + tabTitle(t)).Fill()
					return
				}
				ui.Column(c).Fill().Center().Gap(10).Children(func() {
					ui.Spinner(c)
					ui.Text(c, t.Title).Bold()
					switch t.Status {
					case StatusFailed:
						ui.Text(c, t.Err).FontSize(12).TextColor(c.Theme().Danger)
					case StatusClosed:
						ui.Text(c, "Session closed.").FontSize(12).TextColor(c.Theme().TextMuted)
					default:
						ui.Text(c, "Connecting…").FontSize(12).TextColor(c.Theme().TextMuted)
					}
					if t.Status == StatusFailed || t.Status == StatusClosed {
						ui.Row(c).Gap(8).Children(func() {
							if ui.PrimaryButton(c, "Reconnect").Clicked() {
								a.post(func() { a.reconnect(t) })
							}
							if ui.Button(c, "Close tab").Clicked() {
								a.post(func() { a.closeTab(indexOfTab(a.tabs, t)) })
							}
						})
					}
				})
			})
			// Dropping a file anywhere on the terminal uploads it to the file
			// panel's directory (the remote home before it ever listed one).
			if files := pane.DroppedFiles(); len(files) > 0 && t.Sess != nil {
				a.post(func() { a.sftpUploadPaths(t, files) })
			}
			if pane.FileDragOver() {
				pane.Border(2, c.Theme().Accent)
			}
			if t.SFTP != nil && t.SFTP.Open {
				a.clampFilesWidth(t, c)
				split := ui.Split(c, &t.FilesWidth,
					func() { a.sftpView(c, t) },
					func() {},
				).Fill()
				if split.Changed() {
					a.clampFilesWidth(t, c)
					if a.win != nil {
						a.win.Invalidate()
					}
				}
			}
		})
		a.statusBar(c)
	})
}

// titleBar is the window's only chrome row: the app's mark, its name, the
// tabs, and the window controls mygo draws at the right end (the OS title bar
// is hidden). The menu bar auto-hides, so the three rows the window used to
// spend before the terminal — title, menu, tabs — cost one.
func (a *App) titleBar(c *ui.Context) {
	bar := c.TitleBar()
	height := float32(30)
	if bar.Height > height {
		height = bar.Height
	}
	// The band left of the tabs is exactly as wide as the sidebar, so the tab
	// strip starts on the same vertical line as the terminal below it.
	left := float32(a.prefs.SidebarWidth)
	if a.sidebarHidden {
		left = railWidth
	}
	if left < 120 {
		left = 120 // the mark and the name still fit
	}
	// The strip gets what the left band, the two gaps, the + button and the
	// window controls leave. Each tab takes an equal share and shrinks to it:
	// many sessions compress the chips instead of raising a scroll bar.
	const plusWidth = 32
	w, _ := c.Size()
	tabWidth := float32(0)
	if n := len(a.tabs); n > 0 {
		spare := w - bar.Left - bar.Right - left - 2*6 - plusWidth - float32(n-1)*3
		tabWidth = spare / float32(n)
	}
	ui.Row(c).Height(height).Padding(0, bar.Right, 0, bar.Left).Gap(6).
		Background(c.Theme().Surface).AlignItems(ui.Center).Children(func() {
		ui.Row(c).Width(left).Padding(0, 6).Gap(4).AlignItems(ui.Center).Children(func() {
			if src := a.mark(); src != nil {
				// The mark is the pointer's way to the menus; only the name
				// beside it drags the window, so a click on one is never both.
				ui.Image(c, src).Size(22, 22).Padding(3).Radius(5).Tooltip("Menu").
					Menu(func(m *ui.Menu) { a.markMenu(m) })
			}
			ui.Text(c, "GoTerm").FontSize(11).Bold().Grow(1).DragWindow()
		})
		ui.Row(c).Grow(1).Shrink(1).ClipX().Gap(3).AlignItems(ui.Center).Children(func() {
			for i, t := range a.tabs {
				a.tabChip(c, i, t, tabWidth)
			}
		})
		// An app action beside the system's window buttons: an accent outline
		// says "new session", not minimize, maximize or close.
		ui.Button(c, "+").Label("New host").Tooltip("New host (Ctrl+Shift+T)").
			Width(plusWidth).Height(26).Radius(6).Padding(0).
			Border(1, c.Theme().Accent).Background(c.Theme().Surface).
			TextColor(c.Theme().Accent).FontSize(15).OnClick(a.openNewHost)
	})
	if a.pendingMoveFrom >= 0 && a.pendingMoveTo >= 0 {
		from, to := a.pendingMoveFrom, a.pendingMoveTo
		a.pendingMoveFrom, a.pendingMoveTo = -1, -1
		a.moveTab(from, to)
		if a.dragFrom >= 0 {
			a.dragFrom = to
		}
	}
	ui.Divider(c)
}

// mark is the window's own icon, decoded once for the title row.
func (a *App) mark() ui.ImageSource {
	if a.markSrc != nil {
		return a.markSrc
	}
	src, err := ui.DecodeImage(appIconPNG)
	if err != nil {
		return nil
	}
	a.markSrc = src
	return src
}

func (a *App) tabChip(c *ui.Context, i int, t *Tab, width float32) {
	// Narrow chips drop their chrome in this order: the close button, then the
	// status dot, then the side padding, so the title keeps what is left.
	pad := float32(8)
	switch {
	case width < 30:
		pad = 0
	case width < 60:
		pad = 5
	}
	chip := ui.Row(c.Key(t.ID)).Height(26).Padding(0, pad).Gap(6).Radius(6).Focusable().Label("Tab " + tabTitle(t))
	chip.Shrink(1).MinWidth(0)
	active := i == a.active
	// The strip is the chrome colour (Surface); the tab you are looking at is
	// painted the window's own Background, so it reads as a hole cut into the
	// chrome and joined to the terminal below it.
	bg, fg, bold := tabLook(c.Theme(), active, a.dragFrom == i, chip.Hovered())
	if bg != ui.Transparent {
		chip.Background(bg)
	}
	chip.Children(func() {
		status := c.Theme().Success
		switch t.Status {
		case StatusConnecting:
			status = c.Theme().Warning
		case StatusFailed:
			status = c.Theme().Danger
		case StatusClosed:
			status = c.Theme().TextMuted
		}
		// The dot is the tab's state. A hidden tab that produced output gets a
		// slow blue blink on top of it: the terminal is easy to forget about
		// when it keeps working in the background.
		if width >= 34 {
			dot := ui.Box(c).Size(6, 6).Radius(3).Background(status)
			if t.Inactive.Load() && !active {
				level := pulseLevel(time.Now())
				dot.Background(mixColor(status, c.Theme().Accent, level))
			}
		}
		title := ui.Text(c, tabTitle(t)).MaxLines(1).Shrink(1).MinWidth(0).FontSize(12).TextColor(fg)
		if bold {
			title.Bold()
		}
		if width >= 84 {
			ui.Button(c, "✕").Label("Close "+tabTitle(t)).FontSize(9).BorderWidth(0).
				Background(ui.Transparent).Padding(2, 4).Tooltip("Close tab").
				OnClick(func() { a.post(func() { a.closeTab(indexOfTab(a.tabs, t)) }) })
		}
	})
	if chip.Clicked() {
		a.selectTab(i)
	}
	// Dragging a tab past its neighbour swaps them; the move itself waits
	// until the row has finished building.
	if chip.Pressed() && a.dragFrom == -1 {
		a.dragFrom = i
		a.dragDX = 0
	}
	if dx, _, held := chip.Dragged(); held && a.dragFrom == i {
		a.dragDX += dx
		if a.dragDX > 60 && i < len(a.tabs)-1 {
			a.pendingMoveFrom, a.pendingMoveTo = i, i+1
			a.dragDX = 0
		} else if a.dragDX < -60 && i > 0 {
			a.pendingMoveFrom, a.pendingMoveTo = i, i-1
			a.dragDX = 0
		}
	}
	if _, _, ended := chip.DragEnded(); ended {
		a.dragFrom = -1
		a.dragDX = 0
	}
	chip.ContextMenu(func(m *ui.Menu) {
		if m.Item("Duplicate").Chosen() {
			a.post(func() { a.duplicate(t) })
		}
		if m.Item("Reconnect").Chosen() {
			a.post(func() { a.reconnect(t) })
		}
		if m.Item("Reset terminal").Chosen() {
			a.post(func() { a.resetTerminal(t) })
		}
		if m.Item("Find in terminal…").Shortcut(ui.Ctrl|ui.Shift, ui.KeyF).Chosen() {
			a.post(func() {
				a.selectTab(indexOfTab(a.tabs, t))
				a.openFind()
			})
		}
		if m.Item("File panel").Checked(t.SFTP != nil && t.SFTP.Open).Chosen() {
			a.post(func() {
				a.selectTab(indexOfTab(a.tabs, t))
				a.toggleSFTP(t)
			})
		}
		m.Separator()
		if m.Item("Close tab").Shortcut(ui.Ctrl|ui.Shift, ui.KeyW).Chosen() {
			a.post(func() { a.closeTab(indexOfTab(a.tabs, t)) })
		}
	})
}

// tabLook is how a tab chip is painted, in one place so a test can hold it to
// its promise: the tab being looked at must not look like the ones that are not.
//
// The strip behind the chips is the theme's Surface. The selected chip takes the
// window's Background — the colour of the terminal it belongs to — and the
// others stay transparent with muted text, so the selection is a difference in
// fill *and* in type. Before this, the selected chip was also Surface: every tab
// looked alike, and clicking one changed nothing you could see.
func tabLook(th *ui.Theme, active, dragging, hovered bool) (bg, fg ui.Color, bold bool) {
	switch {
	case active:
		return th.Background, th.Text, true
	case dragging:
		// The tab under the pointer while it is being dragged has to be findable
		// among its neighbours, or a reorder is guesswork.
		return th.SurfacePressed, th.TextMuted, false
	case hovered:
		return th.SurfaceHover, th.TextMuted, false
	default:
		return ui.Transparent, th.TextMuted, false
	}
}

func tabTitle(t *Tab) string {
	if t.Title == "" {
		return "Session"
	}
	return t.Title
}

func (a *App) sessionBanner(c *ui.Context, t *Tab) {
	msg := t.Err
	color := c.Theme().Warning
	if msg == "" {
		msg = "Connecting…"
	}
	if t.Status == StatusFailed {
		color = c.Theme().Danger
	}
	ui.Row(c).Padding(7, 12).Gap(10).Background(c.Theme().Surface).Children(func() {
		ui.Box(c).Size(7, 7).Radius(4).Background(color)
		ui.Text(c, msg).FontSize(12).TextColor(color).Grow(1)
		if t.Status == StatusFailed || t.Status == StatusClosed {
			if ui.Button(c, "Reconnect").Clicked() {
				a.post(func() { a.reconnect(t) })
			}
		}
	})
}

func (a *App) findBar(c *ui.Context, t *Tab) {
	ui.Row(c).Padding(6, 10).Gap(8).Background(c.Theme().Surface).Children(func() {
		input := ui.TextInput(c.Key("find-"+t.ID), &t.SearchQuery).Placeholder("Find in terminal").Width(280).AutoFocus()
		if input.Changed() {
			t.Term.Search(t.SearchQuery)
		}
		if input.Submitted() {
			t.Term.SearchNext()
		}
		count := "0 / 0"
		if t.SearchTotal > 0 {
			count = fmt.Sprintf("%d / %d", t.SearchCurrent, t.SearchTotal)
			if t.Searching {
				count += "…"
			}
		}
		ui.Text(c, count).FontSize(11).TextColor(c.Theme().TextMuted).Width(90)
		if ui.Button(c, "Previous").Clicked() {
			t.Term.SearchPrevious()
		}
		if ui.Button(c, "Next").Clicked() {
			t.Term.SearchNext()
		}
		ui.Button(c, "Done").OnClick(func() {
			t.SearchOpen = false
			t.Term.EndSearch()
			a.focusTerminal()
		})
	})
}

func (a *App) welcome(c *ui.Context) {
	ui.Column(c).Fill().Center().Gap(14).Children(func() {
		ui.Text(c, "GoTerm").FontSize(28).Bold()
		ui.Text(c, "Native SSH terminal — no webview.").FontSize(13).TextColor(c.Theme().TextMuted)
		ui.Row(c).Gap(8).Children(func() {
			if ui.PrimaryButton(c, "Add a host").Clicked() {
				a.openNewHost()
			}
			if ui.Button(c, "Settings").Clicked() {
				a.openSettings()
			}
		})
		if hosts := a.hosts.List(); len(hosts) > 0 {
			ui.Text(c, "Or double-click a host in the sidebar.").FontSize(11).TextColor(c.Theme().TextMuted)
		}
	})
}

func (a *App) statusBar(c *ui.Context) {
	t := a.current()
	left := fmt.Sprintf("GoTerm %s · %s · %s", Version, platformName(), a.secretBackend())
	var info sshx.SessionInfo
	if t != nil {
		if t.Sess != nil {
			info = t.Sess.Info()
		}
		if t.Via != "" {
			left += " · via " + t.Via
		}
		if info.LogPath != "" {
			left += " · log: " + shortPath(info.LogPath)
		}
		// The idle keystroke says whether it is armed and whether anything has
		// actually left. A switch that reads "on" proves nothing; a count that
		// climbs while the session sits there is the thing keeping it alive.
		if t.Sess != nil {
			if on, sent, dueIn := t.Sess.NudgeState(); on {
				left += fmt.Sprintf(" · idle key %ds · %d sent", a.prefs.IdleNudgeSeconds, sent)
				if dueIn > 0 {
					left += fmt.Sprintf(" · next %ds", int(dueIn.Round(time.Second)/time.Second))
				}
			}
		}
	}
	ui.Row(c).Height(24).Padding(0, 10).Gap(12).Background(c.Theme().Surface).Children(func() {
		ui.Text(c, left).FontSize(10).TextColor(c.Theme().TextMuted).Grow(1).MaxLines(1)
		if t != nil && t.Sess != nil {
			ui.Text(c, fmt.Sprintf("%d bytes in · %d out · queued %s", info.BytesIn, info.BytesOut, humanSize(int64(t.Sess.OutputQueueDepth())))).
				FontSize(10).TextColor(c.Theme().TextMuted)
		}
	})
}

func shortPath(p string) string {
	if len(p) <= 48 {
		return p
	}
	return "…" + p[len(p)-46:]
}

func (a *App) openFind() {
	t := a.current()
	if t == nil || t.Term == nil {
		return
	}
	t.SearchOpen = true
	if a.win != nil {
		a.win.Invalidate()
	}
}

// duplicate opens a second shell on the same connection, without a second
// login.
func (a *App) duplicate(src *Tab) {
	if src == nil || src.Sess == nil {
		return
	}
	if src.HostID == "" {
		a.status = "This session was not started from a saved host; it cannot be duplicated."
		return
	}
	sess, err := a.mgr.Duplicate(src.Sess.ID())
	if err != nil {
		a.status = "Duplicate failed: " + err.Error()
		return
	}
	t := a.newTab(src.Title+" (2)", src.HostID)
	t.Sess = sess
	t.Cfg = src.Cfg
	t.Status = StatusConnected
	a.startTerminal(t)
}

// reconnect closes the current attempt and dials the host again with the same
// answers the user already gave.
func (a *App) reconnect(t *Tab) {
	if t == nil {
		return
	}
	if t.HostID == "" {
		a.status = "This session was not started from a saved host; use the host list to connect again."
		return
	}
	sess, conn := t.Sess, t.Conn
	t.Sess, t.Conn = nil, nil
	t.LogPath = ""
	t.SearchOpen = false
	t.Status = StatusConnecting
	t.Err = ""
	// The one-time code of a two-factor host died with the old connection's
	// 30-second window. Keeping it here would dial with an expired code and
	// end in "authentication failed" with nothing asked; clearing it sends the
	// reconnect back through the OTP prompt, like a first connect.
	t.OV.TwoFactorCode = ""
	// The terminal stays. Detaching the screen closes the old session's side and
	// leaves everything it printed where it is, so the reconnect continues under
	// the history instead of wiping it.
	if t.Screen != nil {
		t.Screen.attach(nil)
	}
	go func() {
		if conn != nil {
			_ = conn.Close()
		}
		if sess != nil {
			_ = sess.Close()
		}
	}()
	go a.dial(t)
}
