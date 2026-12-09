package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/ykfq/goterm/internal/appdir"
	"github.com/ykfq/goterm/internal/encode"
	"github.com/ykfq/goterm/internal/msyn"
	"github.com/ykfq/goterm/internal/settings"
)

// openSettings shows the dialog, rebuilding the keyword field's text from the
// saved rules. It is rebuilt here and not on every frame on purpose: the field
// is free text while it is edited, and a line the user just ended with Enter
// must survive the frame that follows it.
func (a *App) openSettings() {
	if !a.showSettings {
		a.highlightText = strings.Join(a.prefs.HighlightWords, "\n")
	}
	a.showSettings = true
}

func (a *App) settingsDialog(c *ui.Context) {
	ui.Modal(c, &a.showSettings, func() {
		ui.Column(c).Width(a.prefs.SettingsWidth).Height(a.prefs.SettingsHeight).Gap(12).Children(func() {
			ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "Settings").FontSize(18).Bold().Grow(1)
				ui.Button(c, "Done").OnClick(func() { a.showSettings = false })
			})
			page := a.settingsPage
			ui.Tabs(c, &page, "Appearance", "Behaviour", "Storage")
			a.settingsPage = page
			switch page {
			case 0:
				a.settingsAppearance(c)
			case 1:
				a.settingsBehaviour(c)
			default:
				a.settingsStorage(c)
			}
			a.settingsResizeCorner(c)
		})
	})
}

// settingsResizeCorner is the grip in the dialog's bottom-right corner: drag it
// and the dialog follows, as a window's corner does. The size is clamped while
// dragging and written to settings.json when the drag ends, so a drag is one
// write rather than one per frame.
func (a *App) settingsResizeCorner(c *ui.Context) {
	ui.Row(c).Children(func() {
		ui.Spacer(c)
		grip := ui.Box(c).Width(16).Height(16).Radius(3).
			Background(c.Theme().Border).Cursor(ui.CursorResizeNWSE)
		grip.Label("Resize settings")
		if dx, dy, held := grip.Dragged(); held {
			a.prefs.SettingsWidth = clampFloat(a.prefs.SettingsWidth+dx, settings.MinSettingsWidth, settings.MaxSettingsWidth)
			a.prefs.SettingsHeight = clampFloat(a.prefs.SettingsHeight+dy, settings.MinSettingsHeight, settings.MaxSettingsHeight)
		}
		if _, _, ended := grip.DragEnded(); ended {
			a.savePrefs()
		}
	})
}

// settingsPageBar is the width the settings pages reserve at their right edge
// for the scroller's bar. mygo draws the bar over the content, so without the
// reserve the right edge of every input and select sits under it.
func settingsPageBar(c *ui.Context) float32 {
	bar := c.Theme().ScrollbarWidth
	if bar <= 0 {
		bar = 6 // the theme's own default
	}
	return bar + 2
}

func clampFloat(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (a *App) settingsAppearance(c *ui.Context) {
	ui.Scroll(c).Grow(1).Children(func() {
		ui.Column(c).Gap(12).Padding(0, settingsPageBar(c), 0, 0).Children(func() {
			// Theme
			ui.Field(c, "Theme", func() {
				labels := []string{"System", "Dark", "Light"}
				choice := "System"
				switch a.prefs.Theme {
				case "dark":
					choice = "Dark"
				case "light":
					choice = "Light"
				}
				if ui.Select(c, &choice, labels).Changed() {
					a.prefs.Theme = strings.ToLower(choice)
					a.applySettings()
				}
			})

			// Font family
			ui.Field(c, "Font", func() {
				options := append([]string{"System monospace"}, a.fonts...)
				choice := a.prefs.FontFamily
				if choice == "" {
					choice = "System monospace"
				}
				if ui.Select(c, &choice, options).Changed() {
					if choice == "System monospace" {
						choice = ""
					}
					a.prefs.FontFamily = choice
					a.applySettings()
				}
			})

			// Font size
			ui.Field(c, "Font size", func() {
				size := float64(a.prefs.FontSize)
				ui.NumberInput(c, &size, settings.MinFontSize, settings.MaxFontSize, 1)
				if int(size) != a.prefs.FontSize {
					a.prefs.FontSize = int(size)
					a.applySettings()
				}
			})

			// Scrollback
			ui.Field(c, fmt.Sprintf("Scrollback (MB, %d–%d)", settings.MinScrollbackMB, settings.MaxScrollbackMB), func() {
				mb := float64(a.prefs.ScrollbackMB)
				ui.NumberInput(c, &mb, settings.MinScrollbackMB, settings.MaxScrollbackMB, 1)
				if int(mb) != a.prefs.ScrollbackMB {
					a.prefs.ScrollbackMB = int(mb)
					a.applySettings()
					// The terminal reads its scrollback limit when it is created;
					// existing tabs keep theirs until they reconnect, which the
					// note below says.
				}
			})
			ui.Text(c, "Scrollback applies to new tabs. A reconnect keeps the tab's screen, and its history, as it is.").
				FontSize(11).TextColor(c.Theme().TextMuted)

			ui.Field(c, "Selecting text copies it", func() {
				if ui.Switch(c, &a.prefs.CopyOnSelect).Changed() {
					a.applySettings()
				}
			})
		})
	})
}

func (a *App) settingsBehaviour(c *ui.Context) {
	ui.Scroll(c).Grow(1).Children(func() {
		ui.Column(c).Gap(12).Padding(0, settingsPageBar(c), 0, 0).Children(func() {
			ui.Field(c, "Highlight keywords in terminal output", func() {
				if ui.Switch(c, &a.prefs.Highlight).Changed() {
					a.applySettings()
				}
			})
			ui.Text(c, "Colours errors, warnings, addresses and commands in plain output (cat, tail, head, ps, tee, less). Programs that colour their own screen, such as vim and top, keep it.").
				FontSize(11).TextColor(c.Theme().TextMuted)

			ui.Field(c, "Your own keywords", func() {
				area := ui.TextArea(c, &a.highlightText)
				// KeepScrollbars: a keyword list is longer than the box, and a
				// bar that only appears on hover looks like there is none.
				area.Height(108).Label("Highlight keywords").KeepScrollbars(true)
				if area.Changed() {
					list := settings.ParseHighlightWords(a.highlightText)
					if !slices.Equal(list, a.prefs.HighlightWords) {
						a.prefs.HighlightWords = list
						a.applySettings()
					}
				}
			})
			ui.Text(c, "One rule per line: a colour, a colon, then words joined by | . "+
				"Colours: "+strings.Join(settings.KeywordColours, ", ")+" or #RRGGBB; no colour means the default. "+
				"Example — GREEN: info|healthy|pass").
				FontSize(11).TextColor(c.Theme().TextMuted)
			if unknown := settings.UnknownColours(a.highlightText); len(unknown) > 0 {
				// A typo used to fail silently: the line became a keyword that
				// could never match. Say so where the user is looking.
				ui.Text(c, "Not a colour, so that whole line is matched as a keyword: "+strings.Join(unknown, ", ")).
					FontSize(11).TextColor(c.Theme().Danger)
			}
			ui.Text(c, "Matched case-insensitively. ASCII words match whole words only; anything else matches as written. Built-in colours win where they already matched.").
				FontSize(11).TextColor(c.Theme().TextMuted)

			ui.Field(c, "MobaXterm syntax file", func() {
				if ui.Button(c, "Import .msyn…").Clicked() {
					a.importMSYN()
				}
				if len(a.prefs.MSYN) > 0 {
					ui.Text(c, fmt.Sprintf("%d rule(s) from %s", len(a.prefs.MSYN), a.prefs.MSYNName)).
						FontSize(11).TextColor(c.Theme().TextMuted)
					if ui.Button(c, "Remove").Clicked() {
						a.prefs.MSYN = nil
						a.prefs.MSYNName = ""
						a.msynNotice, a.msynSkipped = "", nil
						a.applySettings()
					}
				}
			})
			ui.Text(c, "Reads a .msyn file as regular expressions: every colour keeps the branches that compile, and one that does not is listed instead of stopping the import.").
				FontSize(11).TextColor(c.Theme().TextMuted)
			if a.msynNotice != "" {
				ui.Text(c, a.msynNotice).FontSize(11).TextColor(c.Theme().TextMuted)
			}
			for _, why := range a.msynSkipped {
				ui.Text(c, "· "+why).FontSize(10).TextColor(c.Theme().Danger)
			}

			ui.Field(c, "Double-click word separators", func() {
				input := ui.TextInput(c, &a.prefs.WordSeparators).Label("Word separators")
				input.Grow(1)
				if input.Changed() {
					a.applySettings()
				}
			})
			ui.Text(c, "A double click selects the run of characters between two of these. Space and tab come with the defaults; add the punctuation whose words you copy whole, such as / = ? & @. Clearing the box puts the defaults back.").
				FontSize(11).TextColor(c.Theme().TextMuted)

			ui.Field(c, "Record every session to a log file", func() {
				if ui.Switch(c, &a.prefs.SessionLogging).Changed() {
					a.applySettings()
				}
			})
			ui.Text(c, "Logs go to "+a.logDir+". The file holds the server's bytes, before decoding.").
				FontSize(11).TextColor(c.Theme().TextMuted)

			ui.Field(c, "Transfers", func() {
				ui.Text(c, "tsz downloads save to "+a.downloadDir+". trz and rz ask for the files to upload.").
					FontSize(11).TextColor(c.Theme().TextMuted)
				if ui.Button(c, "Open download folder").Clicked() {
					_ = mygo.Shell.OpenPath(a.downloadDir)
				}
			})

			ui.Field(c, "Remote text encoding", func() {
				names := encode.Names()
				labels := make([]string, len(names))
				choice := encode.UTF8.Label()
				for i, n := range names {
					labels[i] = n.Label()
					if string(n) == a.prefs.Encoding {
						choice = n.Label()
					}
				}
				if ui.Select(c, &choice, labels).Changed() {
					for _, n := range names {
						if n.Label() == choice {
							a.prefs.Encoding = string(n)
						}
					}
					a.applySettings()
				}
			})
			ui.Text(c, "Applies to open terminals immediately. Input is always sent as UTF-8.").
				FontSize(11).TextColor(c.Theme().TextMuted)

			ui.Field(c, "Keepalive stops after idle hours", func() {
				hours := float64(a.prefs.IdleTimeoutHours)
				ui.NumberInput(c, &hours, settings.MinIdleHours, settings.MaxIdleHours, 1)
				if int(hours) != a.prefs.IdleTimeoutHours {
					a.prefs.IdleTimeoutHours = int(hours)
					a.applySettings()
				}
			})
			ui.Text(c, "Only real input resets the timer; a keepalive never does.").
				FontSize(11).TextColor(c.Theme().TextMuted)

			// The idle keystroke. It is what resets a shell's own timer and a
			// bastion's activity detector; the SSH keepalive above never
			// reaches either.
			ui.Field(c, "Type a keystroke into idle sessions", func() {
				if ui.Switch(c, &a.prefs.IdleNudge).Changed() {
					a.applySettings()
				}
			})
			ui.Text(c, "Every window GoTerm types one harmless key so a shell's own timeout (bash TMOUT) and a bastion's activity timer do not log the session out. On an empty line it is Enter; with anything on the line it sends nothing at all — a space could land in the middle of a command you left half-typed. Never during a transfer.").
				FontSize(11).TextColor(c.Theme().TextMuted)
			if a.prefs.IdleNudge {
				ui.Field(c, "Quiet window before that keystroke", func() {
					secs := float64(a.prefs.IdleNudgeSeconds)
					ui.NumberInput(c, &secs, settings.MinNudgeSeconds, settings.MaxNudgeSeconds, 15)
					if int(secs) != a.prefs.IdleNudgeSeconds {
						a.prefs.IdleNudgeSeconds = int(secs)
						a.applySettings()
					}
				})
				ui.Text(c, fmt.Sprintf("Seconds between keystrokes. The default is %d (one minute).", settings.DefaultNudgeSeconds)).
					FontSize(11).TextColor(c.Theme().TextMuted)
			}
		})
	})
}

func (a *App) settingsStorage(c *ui.Context) {
	// The same scroller as the other two pages. Without one, shrinking the
	// dialog made this page spill out of the panel and paint over the dimmed
	// backdrop below it — content drawn outside its own window, and nothing to
	// scroll it back with.
	ui.Scroll(c).Grow(1).Children(func() {
		ui.Column(c).Gap(12).Padding(0, settingsPageBar(c), 0, 0).Children(func() {
			ui.Field(c, "Data directory", func() {
				ui.Text(c, a.dir).Selectable().FontSize(12)
				ui.Row(c).Gap(8).Children(func() {
					if ui.Button(c, "Open").Clicked() {
						_ = mygo.Shell.OpenPath(a.dir)
					}
					if ui.Button(c, "Change…").Clicked() {
						go a.pickStorageDir()
					}
				})
			})
			ui.Text(c, "Changing the directory takes effect at the next start; files are not moved for you.").
				FontSize(11).TextColor(c.Theme().TextMuted)
			ui.Field(c, "Settings file", func() {
				ui.Text(c, a.configPath).Selectable().FontSize(12)
			})
			ui.Field(c, "Session logs", func() {
				ui.Text(c, a.logDir).Selectable().FontSize(12)
				if ui.Button(c, "Open logs").Clicked() {
					_ = mygo.Shell.OpenPath(a.logDir)
				}
			})
			ui.Field(c, "Credential store", func() {
				ui.Text(c, a.secretBackend()).FontSize(12)
			})
			ui.Divider(c)
			ui.Field(c, "Host list", func() {
				ui.Text(c, "Move hosts and their passwords to another machine as one sealed file.").
					FontSize(11).TextColor(c.Theme().TextMuted)
				ui.Row(c).Gap(8).Children(func() {
					if ui.Button(c, "Export…").Clicked() {
						a.showSettings = false
						a.openExport()
					}
					if ui.Button(c, "Import…").Clicked() {
						a.showSettings = false
						a.openImport()
					}
				})
			})
		})
	})
}

func (a *App) pickStorageDir() {
	dirs, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent:    a.win,
		Title:     "Choose the GoTerm data directory",
		Directory: true,
	})
	if err != nil || len(dirs) == 0 {
		return
	}
	if err := appdir.SetDir(dirs[0]); err != nil {
		a.post(func() { a.status = "Could not set the data directory: " + err.Error() })
		return
	}
	a.post(func() {
		a.status = "Data directory set to " + dirs[0] + ". Restart GoTerm to use it."
		if a.win != nil {
			a.win.Invalidate()
		}
	})
}

func (a *App) hostEditorDialog(c *ui.Context) {
	ui.Modal(c, &a.showHostEditor, func() {
		e := &a.editor
		ui.Column(c).Width(560).MaxHeight(680).Gap(10).Children(func() {
			title := "New host"
			if e.Editing {
				title = "Edit host"
			}
			ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Text(c, title).FontSize(18).Bold().Grow(1)
				ui.Button(c, "Cancel").OnClick(func() { a.showHostEditor = false })
			})
			if e.Err != "" {
				ui.Text(c, e.Err).FontSize(12).TextColor(c.Theme().Danger)
			}
			ui.Scroll(c).Grow(1).Children(func() {
				ui.Column(c).Gap(10).Children(func() {
					ui.Field(c, "Name", func() {
						ui.TextInput(c, &e.Name).Placeholder("Production web")
					})
					ui.Field(c, "Group", func() {
						ui.TextInput(c, &e.Group).Placeholder("Optional")
					})
					ui.Row(c).Gap(10).Children(func() {
						ui.Field(c, "Host", func() {
							ui.TextInput(c, &e.Host).Placeholder("server.example.com").Grow(1)
						})
						ui.Field(c, "Port", func() {
							ui.NumberInput(c, &e.Port, 1, 65535, 1).Width(110)
						})
					})
					ui.Field(c, "User", func() {
						ui.TextInput(c, &e.User).Placeholder("root")
					})
					ui.Field(c, "Authentication", func() {
						label := authLabels[e.AuthIdx]
						if ui.Select(c, &label, authLabels).Changed() {
							for i, l := range authLabels {
								if l == label {
									e.AuthIdx = i
								}
							}
						}
					})
					if authValues[e.AuthIdx] == "key" {
						ui.Field(c, "Private key", func() {
							ui.Row(c).Gap(8).Children(func() {
								ui.TextInput(c, &e.KeyPath).Placeholder(`C:\Users\me\.ssh\id_ed25519`).Grow(1)
								if ui.Button(c, "Choose…").Clicked() {
									a.pickKeyInto(false)
								}
							})
						})
					}
					if authValues[e.AuthIdx] == "password" {
						ui.Field(c, "Password", func() {
							ui.TextInput(c, &e.Password).Password().Placeholder("Leave empty to keep the saved one")
						})
					}
					ui.Field(c, "Second factor (append a one-time code)", func() {
						ui.Checkbox(c, &e.TwoFactor, "Ask for a dynamic code at connect time")
					})

					ui.Divider(c)
					ui.Field(c, "Jump host", func() {
						ui.Checkbox(c, &e.ProxyEnabled, "Connect through another SSH server")
					})
					if e.ProxyEnabled {
						ui.Row(c).Gap(10).Children(func() {
							ui.Field(c, "Jump host address", func() {
								ui.TextInput(c, &e.ProxyHost).Placeholder("bastion.example.com").Grow(1)
							})
							ui.Field(c, "Port", func() {
								ui.NumberInput(c, &e.ProxyPort, 1, 65535, 1).Width(110)
							})
						})
						ui.Field(c, "Jump host user", func() {
							ui.TextInput(c, &e.ProxyUser).Placeholder("Same as the target when empty")
						})
						ui.Field(c, "Jump host authentication", func() {
							label := authLabels[e.ProxyAuthIdx]
							if ui.Select(c, &label, authLabels).Changed() {
								for i, l := range authLabels {
									if l == label {
										e.ProxyAuthIdx = i
									}
								}
							}
						})
						if authValues[e.ProxyAuthIdx] == "key" {
							ui.Field(c, "Jump host private key", func() {
								ui.Row(c).Gap(8).Children(func() {
									ui.TextInput(c, &e.ProxyKeyPath).Grow(1)
									if ui.Button(c, "Choose…").Clicked() {
										a.pickKeyInto(true)
									}
								})
							})
						}
						if authValues[e.ProxyAuthIdx] == "password" {
							ui.Field(c, "Jump host password", func() {
								ui.TextInput(c, &e.ProxyPassword).Password().Placeholder("Leave empty to keep the saved one")
							})
						}
					}

					ui.Divider(c)
					ui.Checkbox(c, &e.Remember, "Store passwords in the system credential store")
					ui.Field(c, "Notes", func() {
						ui.TextInput(c, &e.Notes).Placeholder("Optional")
					})
				})
			})
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if e.Editing {
					ui.Button(c, "Delete…").OnClick(func() { a.post(func() { a.deleteHost(e.ID) }) })
				}
				if ui.PrimaryButton(c, "Save").Clicked() {
					a.saveHostEditor()
				}
			})
		})
	})
}

func (a *App) promptDialog(c *ui.Context) {
	if a.prompt == nil {
		return
	}
	p := a.prompt
	open := p.Open
	ui.Modal(c, &open, func() {
		ui.Column(c).Width(460).Gap(12).Children(func() {
			ui.Text(c, p.Title).FontSize(17).Bold()
			ui.Text(c, p.Hint).FontSize(12).TextColor(c.Theme().TextMuted)
			var input ui.Element
			if p.Kind == promptOTP {
				// A one-time code is 6 to 8 digits (the RFC 6238 window is six;
				// some issuers add two). Filtering on the way in means a paste
				// with a hyphen or a stray letter cannot get as far as dialing.
				p.Value = digitsOnly(p.Value)
				if utf8.RuneCountInString(p.Value) > otpMaxDigits {
					p.Value = string([]rune(p.Value)[:otpMaxDigits])
				}
				// No MaxLength: the filter above already bounds the digits, and a
				// length cap would cut the raw text first, leaving "1234" out of a
				// typed "ab12cd34".
				input = ui.TextInput(c, &p.Value).Placeholder("6-digit code").AutoFocus()
			} else {
				input = ui.TextInput(c, &p.Value).Password().AutoFocus()
			}
			if input.Submitted() {
				a.submitPrompt()
			}
			if p.Err != "" {
				ui.Text(c, p.Err).FontSize(12).TextColor(c.Theme().Danger)
			}
			if p.Rememberable {
				ui.Checkbox(c, &p.Remember, "Remember in the system credential store")
			}
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "Cancel").Clicked() {
					a.cancelPrompt()
				}
				if ui.PrimaryButton(c, "Connect").Clicked() {
					a.submitPrompt()
				}
			})
		})
	})
	p.Open = open
	if !open {
		a.prompt = nil
	}
}

func (a *App) confirmDialog(c *ui.Context) {
	if a.confirm == nil {
		return
	}
	cf := a.confirm
	open := cf.Open
	ui.Modal(c, &open, func() {
		ui.Column(c).Width(460).Gap(12).Children(func() {
			ui.Text(c, cf.Title).FontSize(17).Bold()
			ui.Text(c, cf.Body).FontSize(12).TextColor(c.Theme().TextMuted)
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "Cancel").Clicked() {
					cf.Open = false
					a.confirm = nil
				}
				btn := ui.PrimaryButton(c, cf.OK)
				if cf.Danger {
					btn = ui.Button(c, cf.OK).TextColor(c.Theme().Danger)
				}
				if btn.Clicked() {
					run := cf.Run
					cf.Open = false
					a.confirm = nil
					if run != nil {
						a.post(run)
					}
				}
			})
		})
	})
	cf.Open = open
	if !open && a.confirm == cf {
		a.confirm = nil
	}
}

// pasteDialog asks about a multi-line paste with the text itself: an editable
// box holding exactly what will be sent, and a Paste button that holds the
// keyboard so Enter finishes the job the user is already reaching for.
func (a *App) pasteDialog(c *ui.Context) {
	if a.pasteAsk == nil {
		return
	}
	p := a.pasteAsk
	wasOpen := p.Open
	open := p.Open
	ui.Modal(c, &open, func() {
		ui.Column(c).Width(640).Gap(12).Children(func() {
			lines := 1 + strings.Count(strings.ReplaceAll(p.Text, "\r\n", "\n"), "\n")
			ui.Text(c, fmt.Sprintf("Paste %d lines?", lines)).FontSize(17).Bold()
			ui.Text(c, "Every line runs as soon as it arrives. Edit anything below first — this is what gets sent.").
				FontSize(12).TextColor(c.Theme().TextMuted)
			ui.TextArea(c, &p.Text).MinHeight(160).MaxHeight(360).Label("Paste text")
			ui.Checkbox(c, &p.TrimEnd, "Trim spaces at the end of lines and blank lines at the end")
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "Cancel").Clicked() {
					p.Open = false
					a.pasteAsk = nil
				}
				// AutoFocus is what makes Enter the paste: a focused button
				// answers Enter and Space. The text box deliberately does not
				// take the focus first, because there Enter has to stay a
				// newline.
				btn := ui.PrimaryButton(c, "Paste").AutoFocus()
				if btn.Clicked() {
					run := p.Run
					text := pasteSends(p.Text, p.TrimEnd)
					p.Open = false
					a.pasteAsk = nil
					if run != nil && text != "" {
						a.post(func() { run(text) })
					}
				}
			})
		})
	})
	// Two ways to close it: the buttons set the ask's own flag, Escape or a
	// click outside sets the modal's. Either one means the dialog is gone, and
	// the keyboard it was holding goes back to the terminal — otherwise the
	// window looks alive, the mouse works, and every key typed goes nowhere
	// until the terminal is clicked awake again.
	if !open {
		p.Open = false
	}
	if wasOpen && !p.Open {
		if a.pasteAsk == p {
			a.pasteAsk = nil
		}
		if p.Restore != nil {
			p.Restore()
		}
	}
}

func (a *App) knownHostsDialog(c *ui.Context) {
	ui.Modal(c, &a.showKnownHosts, func() {
		ui.Column(c).Width(620).MaxHeight(560).Gap(10).Children(func() {
			ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "Known hosts").FontSize(18).Bold().Grow(1)
				ui.Button(c, "Done").OnClick(func() { a.showKnownHosts = false })
			})
			ui.Text(c, "First contact is trusted and remembered. A changed key is always refused.").
				FontSize(11).TextColor(c.Theme().TextMuted)
			records := a.mgr.HostKeys().List()
			if len(records) == 0 {
				ui.Text(c, "Nothing on record yet.").FontSize(12).TextColor(c.Theme().TextMuted)
				return
			}
			ui.Scroll(c).Grow(1).Children(func() {
				for _, r := range records {
					addr := r.Address
					ui.Row(c).Padding(6, 8).Gap(10).Border(1, c.Theme().Border).Radius(6).Children(func() {
						ui.Column(c).Grow(1).Gap(2).Children(func() {
							ui.Text(c, addr).FontSize(12).Bold()
							ui.Text(c, r.Type+" · "+r.Fingerprint).FontSize(10).TextColor(c.Theme().TextMuted)
							// When it was trusted and when it was last seen: the
							// two things that make a key you do not recognise
							// stand out in a list of ones you do.
							ui.Text(c, "trusted "+r.AddedAt.Format("2006-01-02")+
								" · last seen "+r.SeenAt.Format("2006-01-02 15:04")).
								FontSize(10).TextColor(c.Theme().TextMuted)
						})
						if ui.Button(c, "Forget").Clicked() {
							a.post(func() {
								a.mgr.HostKeys().Forget(addr)
								if a.win != nil {
									a.win.Invalidate()
								}
							})
						}
					})
				}
			})
		})
	})
}

func (a *App) aboutDialog(c *ui.Context) {
	ui.Modal(c, &a.showAbout, func() {
		ui.Column(c).Width(440).Gap(10).Children(func() {
			ui.Text(c, "GoTerm "+Version).FontSize(20).Bold()
			ui.Text(c, "An SSH terminal in pure Go, drawn by mygo (no WebView2).").
				FontSize(12).TextColor(c.Theme().TextMuted)
			ui.Divider(c)
			ui.Text(c, "Data: "+a.dir).FontSize(11).Selectable()
			ui.Text(c, "Credentials: "+a.secretBackend()).FontSize(11)
			ui.Text(c, "Terminal: Ghostty libghostty-vt").FontSize(11)
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.PrimaryButton(c, "Close").Clicked() {
					a.showAbout = false
				}
			})
		})
	})
}

// importMSYN reads a MobaXterm syntax file into highlight rules. Every branch is
// compiled on its own — those files are .NET regexes and often damaged — so one
// broken branch costs a report line, never the file.
func (a *App) importMSYN() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:  a.win,
			Title:   "Import MobaXterm syntax",
			Filters: []mygo.FileFilter{{Name: "MobaXterm syntax", Extensions: []string{"msyn"}}},
		})
		if err != nil || len(paths) == 0 {
			return
		}
		a.post(func() { a.importMSYNAt(paths[0]) })
	}()
}

// importMSYNAt is the import without the dialog: read, parse, keep what
// compiled, and hand the rules to every open tab.
func (a *App) importMSYNAt(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		a.msynNotice = "Could not read " + path + ": " + err.Error()
		a.win.Invalidate()
		return
	}
	rules, name, skipped := msyn.Parse(data)
	imported := make([]settings.PatternRule, 0, len(rules))
	for _, r := range rules {
		imported = append(imported, settings.PatternRule{Colour: r.Colour, Pattern: r.Pattern})
	}
	if name == "" {
		name = filepath.Base(path)
	}
	a.prefs.MSYN = imported
	a.prefs.MSYNName = name
	a.msynSkipped = skipped
	a.msynNotice = fmt.Sprintf("Imported %d rule(s) from %s", len(imported), name)
	if len(skipped) > 0 {
		a.msynNotice += fmt.Sprintf("; %d branch(es) did not compile", len(skipped))
	}
	a.applySettings() // saves, and hands the rules to every open tab
}
