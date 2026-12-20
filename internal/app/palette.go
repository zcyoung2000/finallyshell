package app

import (
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

// The app has a light and a dark look, and shows the one of the system's
// appearance, or the one the user chose in Options › General, which
// forces the app's appearance (options_appearance.go). Each window picks
// its look at the start of each frame (useTheme), from the appearance
// MyGo gives the frame.

const appFontStack = "system-ui, PingFang SC, Microsoft YaHei UI, Noto Sans CJK SC, WenQuanYi Zen Hei"

// newTheme tunes MyGo's light or dark theme toward native macOS craft:
// Apple system palette, softer hairlines, concentric corner radii, slim
// overlay scrollbars, and the platform system font first for optical sizing.
func newTheme(t *ui.Theme) *ui.Theme {
	t.Spacing = 3
	t.FontSize = 13
	t.Radius = 7
	t.Font = appFontStack
	t.FocusRingWidth = 2
	t.FocusRingOffset = 1
	if t.Dark {
		t.Background = ui.Hex("#161618")
		t.Surface = ui.Hex("#242428")
		t.SurfaceHover = ui.Hex("#2e2e33")
		t.SurfacePressed = ui.Hex("#38383e")
		t.Border = ui.Hex("#2d2d32")
		t.Text = ui.Hex("#f5f5f7")
		t.TextMuted = ui.Hex("#8e8e93")
		t.Accent = ui.Hex("#0a84ff")
		t.AccentHover = ui.Hex("#409cff")
		t.AccentPressed = ui.Hex("#0071e3")
		t.AccentText = ui.Hex("#ffffff")
		t.Danger = ui.Hex("#ff453a")
		t.Warning = ui.Hex("#ff9f0a")
		t.Success = ui.Hex("#30d158")
		t.Selection = ui.RGBA(10, 132, 255, 0.30)
		t.Focus = ui.RGBA(10, 132, 255, 0.55)
		t.Scrollbar = ui.RGBA(255, 255, 255, 0.22)
		t.ScrollbarStyle = ui.ScrollbarStyle{
			ThumbWidth: 5,
			TrackWidth: 9,
			Thumb:      ui.RGBA(255, 255, 255, 0.22),
			Hover:      ui.RGBA(255, 255, 255, 0.38),
			Active:     ui.RGBA(255, 255, 255, 0.52),
		}
	} else {
		t.Background = ui.Hex("#ffffff")
		t.Surface = ui.Hex("#f4f4f6")
		t.SurfaceHover = ui.Hex("#eaecef")
		t.SurfacePressed = ui.Hex("#e0e2e7")
		t.Border = ui.Hex("#e4e4e9")
		t.Text = ui.Hex("#1d1d1f")
		t.TextMuted = ui.Hex("#6e6e73")
		t.Accent = ui.Hex("#007aff")
		t.AccentHover = ui.Hex("#0066d6")
		t.AccentPressed = ui.Hex("#0055b8")
		t.AccentText = ui.Hex("#ffffff")
		t.Danger = ui.Hex("#ff3b30")
		t.Warning = ui.Hex("#ff9500")
		t.Success = ui.Hex("#28cd41")
		t.Selection = ui.RGBA(0, 122, 255, 0.18)
		t.Focus = ui.RGBA(0, 122, 255, 0.45)
		t.Scrollbar = ui.RGBA(0, 0, 0, 0.20)
		t.ScrollbarStyle = ui.ScrollbarStyle{
			ThumbWidth: 5,
			TrackWidth: 9,
			Thumb:      ui.RGBA(0, 0, 0, 0.20),
			Hover:      ui.RGBA(0, 0, 0, 0.36),
			Active:     ui.RGBA(0, 0, 0, 0.50),
		}
	}
	return t
}

// The app's two themes, made once: the light one and the dark one.
var (
	lightTheme = newTheme(ui.LightTheme())
	darkTheme  = newTheme(ui.DarkTheme())
)

// theme and colors are the theme and the palette of the window being
// built. useTheme sets them at the start of each window's frame; every
// window builds on the UI thread, one at a time, and all show the same
// appearance.
var (
	theme  = lightTheme
	colors = &lightColors
)

// prefThemeCache avoids allocating a new Theme copy every frame when desktop
// accessibility preferences (HighContrast, TextScale, custom Accent) are active.
var prefThemeCache struct {
	valid bool
	dark  bool
	prefs ui.Preferences
	theme *ui.Theme
}

// useTheme gives the frame c builds the app's theme for its appearance,
// and makes it, with its palette, theme and colors.
func useTheme(c *ui.Context) {
	dark := c.Theme().Dark
	base := lightTheme
	colors = &lightColors
	if dark {
		base = darkTheme
		colors = &darkColors
	}
	p := c.Preferences()
	if p.HighContrast || (p.TextScale > 0 && p.TextScale != 1) {
		if !prefThemeCache.valid || prefThemeCache.dark != dark || prefThemeCache.prefs != p {
			// Preserve the app's curated Apple accent while honoring
			// HighContrast and Dynamic Type scaling.
			adj := p
			adj.Accent = ui.Color{}
			prefThemeCache.valid = true
			prefThemeCache.dark = dark
			prefThemeCache.prefs = p
			prefThemeCache.theme = base.WithPreferences(adj)
		}
		theme = prefThemeCache.theme
	} else {
		theme = base
	}
	c.SetTheme(theme)
}

// useVibrancy reports whether this frame should let the window's native
// translucent sidebar material show through, honoring Reduce Transparency.
func useVibrancy(c *ui.Context) bool {
	return c.Vibrancy() && !c.Preferences().ReduceTransparency
}

// palette is the app's colors besides its theme's, for one appearance.
type palette struct {
	// sidebar is the opaque fallback surface of the side panel when vibrancy
	// is inactive, and of the file editor's chrome.
	sidebar ui.Color
	// card and cardHover are subtle borderless tonal surfaces for grouped
	// elements inside the sidebar and lists; translucent so they adapt over
	// both opaque sidebars and live macOS vibrancy.
	card, cardHover ui.Color
	// panelCard is the gently elevated grouped container surface on the main
	// canvas (Quick Connect host list, grouped panels).
	panelCard ui.Color
	// segmentActive fills the selected pill of a segmented control.
	segmentActive ui.Color
	// tabActive fills the selected pill of the bottom panel's tab strip.
	tabActive ui.Color
	// line divides primary functional regions with a whisper-soft hairline.
	line ui.Color
	// rowLine is an ultra-faint separator between rows when needed.
	rowLine ui.Color
	// frame is a subtle edge where a container needs light definition.
	frame ui.Color
	// procTable and diskTable fill the side panel's monitor cards; procHead
	// and procHeadText style the process table's header.
	procTable, diskTable   ui.Color
	procHead, procHeadText ui.Color
	// cpu, mem and swap fill the side panel's usage bars, with the
	// theme's text over them.
	cpu, mem, swap ui.Color
	// tx and rx are the upload and download speeds.
	tx, rx ui.Color
	// tableHead is the header row of the start page's table; note is the
	// box of details in a dialog.
	tableHead, note ui.Color
	// dangerBanner and warningBanner fill the file editor's notes above
	// the text.
	dangerBanner, warningBanner ui.Color
	// problemText and warningText are the shortcuts page's notes on a
	// key: one that cannot be used, and a conflict.
	problemText, warningText ui.Color
	// activeLine is the line with the caret in the file editor, and
	// lineNumber its line numbers.
	activeLine, lineNumber ui.Color
}

var lightColors = palette{
	sidebar:       ui.Hex("#f5f5f7"),
	card:          ui.RGBA(0, 0, 0, 0.038),
	cardHover:     ui.RGBA(0, 0, 0, 0.068),
	panelCard:     ui.Hex("#fafafa"),
	segmentActive: ui.Hex("#ffffff"),
	tabActive:     ui.RGBA(0, 0, 0, 0.075),
	line:          ui.RGBA(0, 0, 0, 0.075),
	rowLine:       ui.RGBA(0, 0, 0, 0.045),
	frame:         ui.RGBA(0, 0, 0, 0.085),
	procTable:     ui.RGBA(0, 0, 0, 0.038),
	diskTable:     ui.RGBA(0, 0, 0, 0.038),
	procHead:      ui.Transparent,
	procHeadText:  ui.Hex("#6e6e73"),
	cpu:           ui.RGBA(40, 205, 65, 0.34),
	mem:           ui.RGBA(255, 149, 0, 0.30),
	swap:          ui.RGBA(0, 122, 255, 0.24),
	tx:            ui.Hex("#ea580c"),
	rx:            ui.Hex("#16a34a"),
	tableHead:     ui.Hex("#fafafa"),
	note:          ui.Hex("#f5f5f7"),
	dangerBanner:  ui.Hex("#fff2f2"),
	warningBanner: ui.Hex("#fffbeb"),
	problemText:   ui.Hex("#d70015"),
	warningText:   ui.Hex("#b25000"),
	activeLine:    ui.RGBA(0, 0, 0, 0.03),
	lineNumber:    ui.Hex("#98989d"),
}

// darkColors pair with the dark obsidian canvas (#161618): translucent
// tonal cards that sit cleanly over both opaque sidebars and live vibrancy,
// with whisper-soft hairlines instead of harsh high-contrast grid borders.
var darkColors = palette{
	sidebar:       ui.Hex("#1d1d20"),
	card:          ui.RGBA(255, 255, 255, 0.048),
	cardHover:     ui.RGBA(255, 255, 255, 0.082),
	panelCard:     ui.Hex("#1c1c1f"),
	segmentActive: ui.Hex("#323237"),
	tabActive:     ui.RGBA(255, 255, 255, 0.10),
	line:          ui.RGBA(255, 255, 255, 0.075),
	rowLine:       ui.RGBA(255, 255, 255, 0.045),
	frame:         ui.RGBA(255, 255, 255, 0.085),
	procTable:     ui.RGBA(255, 255, 255, 0.048),
	diskTable:     ui.RGBA(255, 255, 255, 0.048),
	procHead:      ui.Transparent,
	procHeadText:  ui.Hex("#8e8e93"),
	cpu:           ui.RGBA(48, 209, 88, 0.34),
	mem:           ui.RGBA(255, 159, 10, 0.34),
	swap:          ui.RGBA(10, 132, 255, 0.36),
	tx:            ui.Hex("#ff9f0a"),
	rx:            ui.Hex("#30d158"),
	tableHead:     ui.Hex("#1c1c1f"),
	note:          ui.Hex("#242428"),
	dangerBanner:  ui.Hex("#3b1d1f"),
	warningBanner: ui.Hex("#3a2c12"),
	problemText:   ui.Hex("#ff6961"),
	warningText:   ui.Hex("#ffd426"),
	activeLine:    ui.RGBA(255, 255, 255, 0.045),
	lineNumber:    ui.Hex("#636366"),
}

// Colors that read on both backgrounds.
var (
	// folderColor is the app's own folder icon.
	folderColor = ui.Hex("#eab308")
	// The side panel's charts: upload and download, and latency.
	txChart, rxChart, latencyChart = ui.Hex("#ff9f0a"), ui.Hex("#30d158"), ui.Hex("#38bdf8")
)

// codeThemes are the file editor's colors on each theme: the editor's
// own, with the app's accent, and the line with the caret faint.
var codeThemes = [2]*editor.Theme{newCodeTheme(lightTheme, &lightColors), newCodeTheme(darkTheme, &darkColors)}

func newCodeTheme(t *ui.Theme, p *palette) *editor.Theme {
	th := editor.DefaultTheme(t)
	th.ActiveLine = p.activeLine
	th.LineNumber = p.lineNumber
	sel := float32(0.18)
	if t.Dark {
		sel = 0.35
	}
	th.Selection = t.Accent.Alpha(sel)
	th.InactiveSelection = t.Accent.Alpha(sel * 0.55)
	return th
}

// codeTheme is the file editor's colors in the window being built.
func codeTheme() *editor.Theme {
	if theme.Dark {
		return codeThemes[1]
	}
	return codeThemes[0]
}
