package app

import (
	"fmt"

	"finallyshell/internal/icons"
	"finallyshell/internal/monitor"
	"finallyshell/internal/widgets"
	"finallyshell/locales"

	"github.com/egoist/mygo/ui"
)

// monitorPanel shows the active session's server, as FinalShell's left
// column does: the skeleton for a new tab. Its context menu chooses the
// parts that show (monitorparts.go). A local terminal has no server: a
// line says what it is.
func (a *App) monitorPanel(c *ui.Context) {
	s := a.connSession()
	if s != nil && s.isNewTab() {
		s = nil
	}
	ui.Scroll(c).Fill().ContextMenu(a.monitorMenu).Children(func() {
		if s.isLocal() {
			localMonitor(c)
			return
		}
		a.serverView(c, s)
	})
}

// serverView is a server as the side panel shows it: its IP, the System
// info button, and its stats, without the parts the user hid. Without a
// session, or before the first stats, it is the skeleton FinalShell
// shows: dashes and empty bars.
func (a *App) serverView(c *ui.Context, s *Session) {
	ui.Column(c).FillWidth().Padding(8, 12, 10, 12).Gap(7).Children(func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ip := "-"
			if s != nil {
				ip = s.ip
				if ip == "" {
					ip = s.Host.Addr
				}
			}
			ui.Text(c, "IP "+ip).FontSize(12.5).FontWeight(600).FontFeatures("tnum").SingleLine().Grow(1).MinWidth(0)
			if s != nil {
				cp := ui.Text(c, locales.Copy()).FontSize(11.5).FontWeight(500).TextColor(theme.Accent).
					Padding(2, 5).Radius(4).Cursor(ui.CursorPointer)
				if cp.Pressed() {
					cp.Background(theme.Accent.Alpha(0.18))
				} else if cp.Hovered() {
					cp.Background(theme.Accent.Alpha(0.10))
				}
				if cp.Clicked() {
					c.WriteClipboard(ip)
				}
			}
		})
		a.sysInfoButton(c, s)
		var st *monitor.Stats
		switch {
		case s == nil:
		case s.status != statusConnected:
			widgets.Muted(c, s.statusText()).FontSize(12)
		case !execAllowed(s.Host):
			widgets.Muted(c, locales.MonitorOff()).FontSize(12)
		case !s.stats.OK:
			widgets.Muted(c, locales.ReadingServerInfo()).FontSize(12)
		default:
			st = &s.stats
		}
		serverStats(c, st, a.monitorHidden(), a.netPicker(s), a.openProcesses)
	})
}

// serverStats shows st, or the skeleton for nil, without the parts in
// hidden, or the hint to the panel's menu when every part is; net is the
// choice of network interfaces, and a click on the process list calls
// openProcs.
func serverStats(c *ui.Context, st *monitor.Stats, hidden hiddenParts, net netPicker, openProcs func()) {
	if hidden.none() {
		monitorHint(c)
		return
	}
	if st == nil {
		if hidden.shows(partUptime) {
			ui.Column(c).Gap(2).Children(func() {
				ui.Text(c, locales.UptimeUnknown()).FontSize(12).TextColor(theme.TextMuted)
				ui.Text(c, locales.LoadAverage("-")).FontSize(12).TextColor(theme.TextMuted)
			})
		}
		if hidden.shows(partCPU) {
			ui.Column(c).Gap(5).Children(func() {
				widgets.UsageBar(c, locales.Cpu(), 0, "0%", colors.cpu)
				widgets.UsageBar(c, locales.Memory(), 0, "0%", colors.mem)
				widgets.UsageBar(c, locales.Swap(), 0, "0%", colors.swap)
			})
		}
		if hidden.shows(partProcesses) {
			procTable(c, nil, nil)
		}
		if hidden.shows(partNetwork) {
			ui.Column(c).Gap(4).Children(func() {
				netRow(c, 0, 0, "", "", nil)
				widgets.Sparkline(c, monitor.HistoryLen, nil, nil, formatBytes)
			})
		}
		if hidden.shows(partLatency) {
			ui.Column(c).Gap(4).Children(func() {
				latencyRow(c, "-")
				widgets.Sparkline(c, monitor.HistoryLen, nil, nil, formatMillis)
			})
		}
		if hidden.shows(partDisks) {
			diskTable(c, nil)
		}
		return
	}
	if hidden.shows(partUptime) {
		ui.Column(c).Gap(2).Children(func() {
			ui.Text(c, locales.UptimeDays(int(st.Uptime.Hours()/24))).FontSize(12).FontFeatures("tnum")
			ui.Text(c, locales.LoadAverage(fmt.Sprintf("%.2f, %.2f, %.2f", st.Load[0], st.Load[1], st.Load[2]))).FontSize(12).FontFeatures("tnum").TextColor(theme.TextMuted)
		})
	}
	if hidden.shows(partCPU) {
		ui.Column(c).Gap(5).Children(func() {
			widgets.UsageBar(c, locales.Cpu(), st.CPU/100, fmt.Sprintf("%.0f%%", st.CPU), colors.cpu)
			widgets.UsageBar(c, locales.Memory(), ratio(st.MemUsed, st.MemTotal), usage(st.MemUsed, st.MemTotal), colors.mem)
			widgets.UsageBar(c, locales.Swap(), ratio(st.SwapUsed, st.SwapTotal), usage(st.SwapUsed, st.SwapTotal), colors.swap)
		})
	}
	if hidden.shows(partProcesses) {
		procTable(c, st.Procs, openProcs)
	}
	if hidden.shows(partNetwork) {
		ui.Column(c).Gap(4).Children(func() {
			netGraph(c, st, net)
		})
	}
	if hidden.shows(partLatency) {
		ui.Column(c).Gap(4).Children(func() {
			latencyRow(c, formatLatency(st.Latency))
			widgets.Sparkline(c, monitor.HistoryLen, [][]float64{st.LatHist}, []ui.Color{latencyChart}, formatMillis)
		})
	}
	if hidden.shows(partDisks) {
		diskTable(c, st.Disks)
	}
}

func formatMillis(v float64) string { return fmt.Sprintf("%.0f", v) }

// netRow is the speeds above the network graph and, at the right, label:
// the button of the interfaces' menu when there is a menu.
func netRow(c *ui.Context, tx, rx float64, label, tip string, menu func(m *ui.Menu)) {
	ui.Row(c).Gap(8).Margin(2, 0, 0, 0).AlignItems(ui.Center).Children(func() {
		ui.Text(c, "↑"+formatBytes(tx)).FontSize(11.5).FontWeight(500).FontFeatures("tnum").TextColor(colors.tx).Shrink(0)
		ui.Text(c, "↓"+formatBytes(rx)).FontSize(11.5).FontWeight(500).FontFeatures("tnum").TextColor(colors.rx).Shrink(0)
		ui.Spacer(c)
		if menu != nil {
			netLabelButton(c, label, tip, menu)
		} else {
			widgets.Muted(c, label).FontSize(11)
		}
	})
}

func latencyRow(c *ui.Context, latency string) {
	ui.Row(c).Gap(8).Margin(2, 0, 0, 0).AlignItems(ui.Center).Children(func() {
		ui.Text(c, latency).FontSize(11.5).FontWeight(500).FontFeatures("tnum").TextColor(theme.Accent)
		ui.Spacer(c)
		widgets.Muted(c, locales.Latency()).FontSize(11)
	})
}

func ratio(a, b uint64) float64 {
	if b == 0 {
		return 0
	}
	return float64(a) / float64(b)
}

func usage(used, total uint64) string {
	return fmt.Sprintf("%.0f%%  %s/%s", 100*ratio(used, total), formatBytes(float64(used)), formatBytes(float64(total)))
}

// procTable is the processes using the most memory; a click opens the
// process manager with open, when it is not nil.
func procTable(c *ui.Context, procs []monitor.Proc, open func()) {
	headText := colors.procHeadText
	table := ui.Column(c).Radius(8).Background(colors.procTable).Padding(4, 0).Clip()
	if open != nil {
		table.Cursor(ui.CursorPointer).Tooltip(locales.OpenProcesses()).Role(ui.RoleButton).Label(locales.OpenProcesses())
		if table.Hovered() {
			table.Background(colors.cardHover)
		}
		if table.Clicked() {
			open()
		}
	}
	table.Children(func() {
		ui.Row(c).Padding(2, 8, 3, 8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, locales.Memory()).Width(52).TextColor(headText).FontSize(11).FontWeight(600)
			ui.Text(c, locales.Cpu()).Width(38).TextColor(headText).FontSize(11).FontWeight(600)
			ui.Text(c, locales.Command()).TextColor(headText).FontSize(11).FontWeight(600)
		})
		for i, p := range procs {
			ui.Row(c.Key(i)).PaddingX(8).Height(19).AlignItems(ui.Center).Children(func() {
				ui.Text(c, formatBytes(float64(p.RSS))).Width(52).FontSize(11.5).FontFeatures("tnum")
				ui.Text(c, fmt.Sprintf("%.1f", p.CPU)).Width(38).FontSize(11.5).FontFeatures("tnum").TextColor(theme.TextMuted)
				ui.Text(c, p.Name).FontSize(11.5).SingleLine().Grow(1).MinWidth(0)
			})
		}
	})
}

func diskTable(c *ui.Context, disks []monitor.Disk) {
	ui.Column(c).Margin(2, 0, 0, 0).Radius(8).Background(colors.diskTable).Padding(4, 0).Clip().Children(func() {
		ui.Row(c).Padding(2, 8, 3, 8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, locales.DiskPath()).Grow(1).FontSize(11).FontWeight(600).TextColor(theme.TextMuted)
			ui.Text(c, locales.DiskFreeSize()).FontSize(11).FontWeight(600).TextColor(theme.TextMuted)
		})
		for i, d := range disks {
			ui.Row(c.Key(i)).PaddingX(8).Height(19).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, d.Mount).FontSize(11.5).SingleLine().Grow(1).MinWidth(0)
				ui.Text(c, formatBytes(float64(d.Avail))+"/"+formatBytes(float64(d.Size))).FontSize(11.5).FontFeatures("tnum").TextColor(theme.TextMuted)
			})
		}
	})
}

// sessionPanel is the list of open sessions: the vertical tabs, or the
// saved connections on the other page of the panel (conntree.go).
func (a *App) sessionPanel(c *ui.Context) {
	ui.Column(c).Fill().Children(func() {
		a.leftPanelHeader(c)
		if a.left.page == leftConnections {
			a.connectionPage(c)
			return
		}
		// No Key: with one, the list follows the chosen session by it, and
		// chooses none once that session is gone, even though a.active
		// already holds the neighbor closeSession picked, which is on the
		// same row. a.active is the app's: closeSession and moveSessions
		// keep it on the right row.
		a.sessList.Selected = &a.active
		// Keep the current session visible while typing elsewhere.
		a.sessList.KeepAccent = true
		a.sessList.Label = func(i int) string { return listLabel(a.sessions[i]) }
		// The rows drag themselves, to reorder and to leave the window
		// (sessiondrag.go), and choose their session as they are clicked.
		a.startListDrop(len(a.sessions))
		chosen := -1
		// A row asks to close its session, which closes once the list is
		// built: closing it in the row would leave the rows after it to
		// build with fewer sessions than the list was given.
		// The same goes for "Close all", in the menu of the list's blank
		// area, with the Layout page of the options below it: a row has
		// its own menu, so a right click on one never shows this one.
		var closing *Session
		closeAll := false
		from := a.active
		list := ui.List(c, &a.sessList, len(a.sessions), func(i int) {
			s := a.sessions[i]
			row, closed := a.sessionRow(c, s, i == a.active)
			switch {
			case closed:
				closing = s
			case !s.isPanelTab() && row.Clicked():
				chosen = i
			}
			a.placeRow(row, i)
		}).Grow(1).Padding(2, 8, 8, 8).ContextMenu(func(m *ui.Menu) {
			if m.Item(locales.CloseAllSessions()).Danger().Disabled(len(a.sessions) == 0).Chosen() {
				closeAll = true
			}
			m.Separator()
			a.layoutMenuItem(m)
		}).Children(func() {
			if len(a.sessions) == 0 {
				widgets.Muted(c, locales.NoSessions()).Padding(8, 10)
			}
		})
		if chosen >= 0 {
			a.chooseRow(c, chosen)
		}
		a.takeListDrop(list)
		a.leavePanelRow(from) // the keys move over a panel row
		a.renameKey(c)
		if later := a.afterList; later != nil {
			a.afterList = nil
			later()
		}
		switch {
		case closeAll:
			a.requestCloseAllSessions()
		case closing != nil:
			a.requestCloseSession(closing)
		}
	})
}

// sessionCount is the number of sessions of the main window in use, which
// its list's header shows: local terminals included, new tabs and panel
// rows left out.
func (a *App) sessionCount() int {
	n := 0
	for _, s := range a.sessions {
		if !s.isNewTab() {
			n++
		}
	}
	return n
}

// sessionRow is the tab of s, a session's or a new tab's dragging it
// (dragRow), or a panel row. It reports whether the user closed it.
func (a *App) sessionRow(c *ui.Context, s *Session, active bool) (row ui.Element, closed bool) {
	if s.isPanelTab() {
		return a.panelRow(c, s)
	}
	row = ui.Row(c).Gap(8).Padding(6, 6, 6, 8).Radius(7)
	hovered := row.Hovered()
	if !active {
		if row.Pressed() {
			row.Background(theme.Text.Alpha(0.10))
		} else if hovered {
			row.Background(colors.cardHover)
		}
	}
	a.dragRow(c, row, s, active)
	if s.isNewTab() {
		row.ContextMenu(func(m *ui.Menu) {
			if m.Item(locales.Close()).Danger().Chosen() {
				closed = true
			}
		})
		row.Children(func() {
			// As wide as a status dot, so that the names line up.
			ui.Box(c).Size(8, 8).Center().Shrink(0).Children(func() {
				ui.Icon(c, icons.Get("app-window")).FontSize(13).TextColor(rowSubColor(active))
			})
			closed = rowText(c, locales.NewTab(), locales.NotConnected(), active, hovered) || closed
		})
		return row, closed
	}
	row.ContextMenu(func(m *ui.Menu) {
		if m.Item(locales.Reconnect()).Chosen() {
			a.reconnect(s)
		}
		if m.Item(locales.DuplicateSession()).Chosen() {
			// In a tab of its own, though a new tab is selected.
			if s.isLocal() {
				a.openLocal(nil)
			} else {
				a.openSessionIn(nil, s.Host)
			}
		}
		a.moveWindowMenu(m, s)
		m.Separator()
		if m.Item(locales.Disconnect()).Disabled(s.status != statusConnected && s.status != statusConnecting).Chosen() {
			a.transfers.cancelSession(s)
			s.stopConnection(true)
			s.status, s.err = statusClosed, nil
		}
		m.Separator()
		a.paneMenu(m, s)
		m.Separator()
		a.renameMenu(m, s)
		m.Separator()
		if m.Item(locales.Close()).Danger().Chosen() {
			closed = true
		}
	})
	// DoubleClicked, not RowDoubleClicked: the row takes the press from
	// the list's, as it drags its session and chooses it (sessionPanel).
	renaming := a.renaming(s)
	if row.DoubleClicked() && !renaming && s.status != statusConnected && s.status != statusConnecting {
		a.reconnect(s)
	}
	if s.name != "" && !renaming {
		row.Tooltip(renamedTooltip(s))
	}
	row.Children(func() {
		sessionMark(c, s, active)
		sub := s.target()
		switch {
		case s.status != statusConnected:
			sub = s.statusText()
		case s.isLocal() && s.programTitle() != "":
			sub = s.programTitle() // the program's own, as a terminal app's tab
		}
		name := func() { a.sessionName(c, s, active) }
		if renaming {
			name = func() { a.renameField(c, active) }
		}
		closed = rowLines(c, name, sub, active, hovered) || closed
	})
	return row, closed
}

// rowText is the name and the line under it of a session row, and its
// close button, which shows on the selected row and the row hovered. It
// reports whether the button was clicked.
func rowText(c *ui.Context, name, sub string, active, hovered bool) bool {
	return rowLines(c, func() { rowName(c, name, active) }, sub, active, hovered)
}

// rowLines is rowText with its name line built by name: the field of a
// row being renamed (rename.go).
func rowLines(c *ui.Context, name func(), sub string, active, hovered bool) bool {
	ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
		name()
		ui.Text(c, sub).FontSize(11.5).SingleLine().TextColor(rowSubColor(active))
	})
	closeBtn := ui.Box(c.Key("x|"+locales.CloseSession())).Size(20, 20).Center().Radius(5).
		Role(ui.RoleButton).Label(locales.CloseSession()).Tooltip(locales.CloseSession()).Shrink(0)
	if !hovered && !active {
		closeBtn.Invisible()
	} else {
		fg := theme.TextMuted
		hoverBg, pressBg := theme.Text.Alpha(0.08), theme.Text.Alpha(0.14)
		if active {
			fg = theme.AccentText.Alpha(0.85)
			hoverBg, pressBg = theme.AccentText.Alpha(0.18), theme.AccentText.Alpha(0.28)
		}
		switch {
		case closeBtn.Pressed():
			closeBtn.Background(pressBg)
			if !active {
				fg = theme.Text
			} else {
				fg = theme.AccentText
			}
		case closeBtn.Hovered():
			closeBtn.Background(hoverBg)
			if !active {
				fg = theme.Text
			} else {
				fg = theme.AccentText
			}
		}
		closeBtn.Children(func() {
			ui.Icon(c, icons.Get("x")).FontSize(13).TextColor(fg)
		})
	}
	return closeBtn.Clicked()
}

// rowName is the name line of a session row.
func rowName(c *ui.Context, name string, active bool) ui.Element {
	t := ui.Text(c, name).SingleLine().FontWeight(500)
	if active {
		t.FontWeight(600)
	}
	return t
}

func rowSubColor(active bool) ui.Color {
	if active {
		return theme.AccentText.Alpha(0.82)
	}
	return theme.TextMuted
}
