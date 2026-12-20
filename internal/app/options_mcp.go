package app

import (
	"fmt"
	"strings"
	"time"

	"finallyshell/internal/config"
	"finallyshell/internal/mcp"
	"finallyshell/internal/widgets"
	"finallyshell/locales"

	"github.com/egoist/mygo/ui"
)

// mcpPage is the Options › MCP page: enable/disable local stdio MCP access,
// copy client configuration, choose accessible hosts, and inspect recent calls.
func (a *App) mcpPage(c *ui.Context) {
	m := &a.mcp
	execPath := mcpExecutablePath()
	stdioCmd := mcp.StdioCommand(execPath)

	// 1. Toggle, live status, and one-click stdio config copy actions.
	ui.Column(c).Gap(8).Children(func() {
		ui.Text(c, locales.McpServerHeading()).FontWeight(600)
		enabled := a.settings.MCPEnabled
		if ui.Checkbox(c, &enabled, locales.McpEnable()).Changed() {
			a.changeSettings(func() { a.settings.MCPEnabled = enabled })
			a.applyMCPSettings()
		}
		widgets.Muted(c, locales.McpEnableNote()).FontSize(12).PaddingStart(18)

		// Status indicator pill with one-click copy buttons.
		cmdLabel := locales.McpCopyCmd()
		cfgLabel := locales.McpCopyConfig()
		if !m.copiedAt.IsZero() {
			if rem := 2*time.Second - time.Since(m.copiedAt); rem > 0 {
				switch m.copiedWhat {
				case "cmd":
					cmdLabel = locales.McpCopied()
				case "config":
					cfgLabel = locales.McpCopied()
				}
				c.After(rem + 20*time.Millisecond)
			}
		}

		ui.Column(c).Gap(6).Padding(8, 12).Radius(8).Background(colors.card).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				var dot ui.Color
				var text string
				switch {
				case !a.settings.MCPEnabled:
					dot, text = theme.TextMuted, locales.McpStatusStopped()
				case m.err != nil:
					dot, text = theme.Danger, locales.McpStatusError(m.err.Error())
				case m.server != nil:
					dot, text = theme.Success, locales.McpStatusReady()
				default:
					dot, text = theme.Warning, locales.McpStatusStopped()
				}
				widgets.StatusDot(c, dot)
				st := ui.Text(c, text).FontSize(12.5).FontWeight(500).SingleLine().Grow(1).MinWidth(0)
				if m.err != nil {
					st.TextColor(theme.Danger)
				}
				if ui.Button(c, cmdLabel).FontSize(12).Padding(3, 10).Clicked() {
					c.WriteClipboard(stdioCmd)
					m.copiedAt, m.copiedWhat = time.Now(), "cmd"
				}
				if ui.Button(c, cfgLabel).FontSize(12).Padding(3, 10).Clicked() {
					c.WriteClipboard(mcp.ConfigSnippet(execPath))
					m.copiedAt, m.copiedWhat = time.Now(), "config"
				}
			})
			ui.Text(c, stdioCmd).Font("monospace").FontSize(11.5).TextColor(theme.TextMuted).SingleLine().Selectable().Tooltip(stdioCmd)
		})
	})

	// 2. Host access scope: all saved hosts (default) or explicitly checked hosts.
	ui.Column(c).Gap(8).Padding(10, 0, 0, 0).Children(func() {
		ui.Text(c, locales.McpHostsHeading()).FontWeight(600)
		mode := a.settings.MCPHostMode
		if mode != config.MCPHostsSelected {
			mode = config.MCPHostsAll
		}
		ui.RadioGroup(c, func() {
			ui.Radio(c, &mode, config.MCPHostsAll, locales.McpHostsAll())
			ui.Radio(c, &mode, config.MCPHostsSelected, locales.McpHostsSelected())
		}).Row().Gap(16).Label(locales.McpHostsHeading())
		if mode != a.settings.MCPHostMode {
			a.changeSettings(func() { a.settings.MCPHostMode = mode })
		}

		if mode == config.MCPHostsSelected {
			a.mcpHostPicker(c)
		}
	})

	// 3. Built-in high-risk command protection note.
	ui.Column(c).Gap(6).Padding(10, 0, 0, 0).Children(func() {
		ui.Text(c, locales.McpDangerHeading()).FontWeight(600)
		widgets.Muted(c, locales.McpDangerNote()).FontSize(12)
	})

	// 4. Recent MCP activity / audit log & active controls.
	ui.Column(c).Gap(8).Padding(10, 0, 0, 0).Children(func() {
		active := 0
		var entries []mcp.AuditEntry
		if m.audit != nil {
			active = m.audit.ActiveCount()
			entries = m.audit.Entries()
		}
		pooled := a.mcpPoolCount()

		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, locales.McpAuditHeading()).FontWeight(600).Grow(1)
			if active > 0 {
				if ui.Button(c, locales.McpAuditStopAll(active)).Clicked() {
					m.audit.CancelAll()
				}
			}
			if pooled > 0 {
				if ui.Button(c, locales.McpAuditDisconnectPool(pooled)).Clicked() {
					a.closeMCPPool()
				}
			}
			if len(entries) > 0 {
				if ui.Button(c, locales.McpAuditClear()).Clicked() {
					m.audit.Clear()
				}
			}
		})

		if len(entries) == 0 {
			widgets.Muted(c, locales.McpAuditEmpty()).FontSize(12)
			return
		}
		ui.Scroll(c).MaxHeight(180).Radius(8).Background(colors.card).Padding(6, 8).Children(func() {
			ui.Column(c).Gap(4).Children(func() {
				for _, e := range entries {
					a.mcpAuditRow(c, e)
				}
			})
		})
	})
}

func (a *App) mcpHostPicker(c *ui.Context) {
	hosts := a.hosts.Live()
	if len(hosts) == 0 {
		widgets.Muted(c, locales.McpHostsNone()).FontSize(12)
		return
	}
	selectedCount := 0
	for _, h := range hosts {
		if a.settings.MCPAllowedHosts.Has(h.ID) {
			selectedCount++
		}
	}
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		widgets.Muted(c, locales.McpHostsCount(selectedCount, len(hosts))).FontSize(12).FontFeatures("tnum").Grow(1)
		if ui.Button(c, locales.McpSelectAll()).FontSize(12).Padding(2, 8).Clicked() {
			ids := make([]string, len(hosts))
			for i, h := range hosts {
				ids[i] = h.ID
			}
			a.changeSettings(func() { a.settings.MCPAllowedHosts = config.NewNames(ids...) })
		}
		if ui.Button(c, locales.McpSelectNone()).FontSize(12).Padding(2, 8).Clicked() {
			a.changeSettings(func() { a.settings.MCPAllowedHosts = "" })
		}
	})
	ui.Scroll(c).MaxHeight(190).Radius(8).Background(colors.card).Padding(6, 10).Children(func() {
		ui.Column(c).Gap(5).Children(func() {
			for _, h := range hosts {
				checked := a.settings.MCPAllowedHosts.Has(h.ID)
				folder := a.folderPathLabel(h.Folder)
				meta := h.Target()
				if folder != "" {
					meta = folder + " · " + meta
				}
				ui.Row(c.Key(h.ID)).Gap(8).AlignItems(ui.Center).Children(func() {
					if ui.Checkbox(c, &checked, h.Title()).Changed() {
						a.changeSettings(func() {
							a.settings.MCPAllowedHosts = a.settings.MCPAllowedHosts.Toggle(h.ID)
						})
					}
					widgets.Muted(c, meta).FontSize(11.5).FontFeatures("tnum").SingleLine().Grow(1).MinWidth(0).TextAlign(ui.End)
				})
			}
		})
	})
}

func (a *App) mcpAuditRow(c *ui.Context, e mcp.AuditEntry) {
	var badgeColor ui.Color
	var badgeText string
	switch e.Status {
	case mcp.AuditRunning:
		badgeColor, badgeText = theme.Accent, locales.McpStatusTagRunning()
	case mcp.AuditOK:
		badgeColor, badgeText = theme.Success, locales.McpStatusTagOk()
		if e.HasExit && e.ExitCode != 0 {
			badgeColor = theme.Warning
			badgeText = fmt.Sprintf("exit %d", e.ExitCode)
		}
	case mcp.AuditDenied:
		badgeColor, badgeText = theme.Warning, locales.McpStatusTagDenied()
	default:
		badgeColor, badgeText = theme.Danger, locales.McpStatusTagError()
	}

	detail := e.Detail
	if detail == "" {
		detail = e.Tool
	} else {
		detail = e.Tool + " · " + strings.ReplaceAll(detail, "\n", " ")
	}
	if e.HostName != "" {
		detail = "[" + e.HostName + "] " + detail
	}

	ui.Row(c.Key(e.ID)).Gap(8).Padding(3, 4).AlignItems(ui.Center).Children(func() {
		widgets.Muted(c, e.Time.Format("15:04:05")).FontSize(11).FontFeatures("tnum").Shrink(0)
		ui.Text(c, badgeText).FontSize(10.5).FontWeight(600).TextColor(badgeColor).
			Padding(1, 5).Radius(4).Background(badgeColor.Alpha(0.14)).Shrink(0)
		ui.Text(c, detail).FontSize(12).SingleLine().Grow(1).MinWidth(0).Tooltip(detail)
		if e.Status != mcp.AuditRunning {
			widgets.Muted(c, fmt.Sprintf("%dms", e.DurationMs)).FontSize(11).FontFeatures("tnum").Shrink(0)
		}
	})
}
