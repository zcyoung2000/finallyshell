// Package widgets holds small controls the app's views share. They keep
// no state of their own and take their colors from the window's theme.
package widgets

import (
	"math"
	"strconv"

	"finallyshell/internal/icons"

	"github.com/egoist/mygo/ui"
)

// IconButton is a small square button showing an icon, named by label,
// which is also its tooltip. Ask Clicked on what it returns.
func IconButton(c *ui.Context, icon, label string) ui.Element {
	return IconButtonBadge(c, icon, label, 0)
}

// ToggleIconButton is an IconButton that stays pressed while on, as a
// toggle button: tinted with the accent then. Ask Clicked on what it
// returns, and flip the value.
func ToggleIconButton(c *ui.Context, icon, label string, on bool) ui.Element {
	t := c.Theme()
	b := ui.Box(c.Key(icon+"|"+label)).Size(24, 24).Center().Radius(6).
		Role(ui.RoleToggleButton).Checked(on).Label(label).Tooltip(label).Shrink(0)
	color := t.TextMuted
	switch {
	case on && b.Pressed():
		b.Background(t.Accent.Alpha(0.22))
		color = t.Accent
	case on:
		b.Background(t.Accent.Alpha(0.14))
		color = t.Accent
	case b.Pressed():
		b.Background(t.Text.Alpha(0.12))
		color = t.Text
	case b.Hovered():
		b.Background(t.Text.Alpha(0.065))
		color = t.Text
	}
	b.Children(func() {
		ui.Icon(c, icons.Get(icon)).FontSize(14.5).TextColor(color)
	})
	return b
}

// IconButtonBadge is an IconButton with count in a small badge at its
// top right corner, none for 0.
func IconButtonBadge(c *ui.Context, icon, label string, count int) ui.Element {
	t := c.Theme()
	b := ui.Box(c.Key(icon+"|"+label)).Size(24, 24).Center().Radius(6).
		Role(ui.RoleButton).Label(label).Tooltip(label).Shrink(0)
	color := t.TextMuted
	switch {
	case b.Pressed():
		b.Background(t.Text.Alpha(0.12))
		color = t.Text
	case b.Hovered():
		b.Background(t.Text.Alpha(0.065))
		color = t.Text
	}
	b.Children(func() {
		ui.Icon(c, icons.Get(icon)).FontSize(14.5).TextColor(color)
		if count > 0 {
			text := strconv.Itoa(count)
			if count > 99 {
				text = "99+"
			}
			ui.Text(c, text).FontSize(9).FontWeight(600).FontFeatures("tnum").TextColor(t.AccentText).Background(t.Accent).
				MinWidth(13).Height(13).Radius(6.5).PaddingX(3).TextAlign(ui.Center).
				Absolute().Top(-3).Right(-4).ZIndex(1).AccessHidden(true)
		}
	})
	return b
}

// Muted is text in the theme's secondary color.
func Muted(c *ui.Context, s string) ui.Element {
	return ui.Text(c, s).TextColor(c.Theme().TextMuted)
}

// chartSurfaces returns borderless translucent fills for monitor bars and
// sparkline cards that sit cleanly over both opaque sidebars and vibrancy.
func chartSurfaces(t *ui.Theme) (barTrack, chartCard ui.Color) {
	if t.Dark {
		return ui.RGBA(255, 255, 255, 0.065), ui.RGBA(255, 255, 255, 0.048)
	}
	return ui.RGBA(0, 0, 0, 0.055), ui.RGBA(0, 0, 0, 0.038)
}

// UsageBar is a labeled bar filled to frac, from 0 to 1, with text over
// it, styled as a modern borderless macOS pill gauge.
func UsageBar(c *ui.Context, label string, frac float64, text string, fill ui.Color) {
	frac = math.Max(0, math.Min(1, frac))
	t := c.Theme()
	track, _ := chartSurfaces(t)
	ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
		ui.Text(c, label).Width(34).FontSize(11.5).FontWeight(500).TextColor(t.TextMuted).Shrink(0).SingleLine()
		ui.Box(c).Grow(1).Height(19).Radius(5).Background(track).Clip().Children(func() {
			if frac > 0 {
				ui.Box(c).Absolute().Top(0).Left(0).Bottom(0).WidthPercent(float32(frac * 100)).Radius(5).Background(fill)
			}
			ui.Row(c).Fill().PaddingX(7).AlignItems(ui.Center).ZIndex(1).Children(func() {
				ui.Text(c, text).FontSize(11.5).FontWeight(500).FontFeatures("tnum").SingleLine()
			})
		})
	})
}

// Sparkline draws series as rounded micro-bars side by side, the newest on
// the right, inside a soft borderless tonal card labeled with the peak value.
func Sparkline(c *ui.Context, n int, series [][]float64, colors []ui.Color, format func(float64) string) {
	peak := 0.0
	for _, s := range series {
		for _, v := range s {
			peak = math.Max(peak, v)
		}
	}
	t := c.Theme()
	_, card := chartSurfaces(t)
	peakBg := ui.RGBA(245, 245, 247, 0.86)
	if t.Dark {
		peakBg = ui.RGBA(26, 26, 30, 0.80)
	}
	ui.Box(c).Height(46).Radius(8).Background(card).Clip().Draw(func(p *ui.Painter, r ui.Rect) {
		if peak <= 0 {
			return
		}
		const padX, padTop, padBot float32 = 4, 8, 4
		usableW := r.W - 2*padX
		usableH := r.H - padTop - padBot
		if usableW <= 0 || usableH <= 0 {
			return
		}
		step := usableW / float32(n)
		for si, s := range series {
			for i, v := range s {
				if v <= 0 {
					continue
				}
				x := r.X + padX + float32(n-len(s)+i)*step
				h := max(float32(v/peak)*usableH, 1.5)
				w := max(step*0.62, 1.5)
				if len(series) > 1 {
					w = max(step*0.42, 1.2)
					x += float32(si) * step * 0.45
				}
				rad := min(w/2, 1.5)
				p.Fill(ui.Rect{X: x, Y: r.Y + r.H - padBot - h, W: w, H: h}, colors[si], rad)
			}
		}
	}).Children(func() {
		ui.Text(c, format(peak)).FontSize(10).FontWeight(500).FontFeatures("tnum").TextColor(t.TextMuted).
			Padding(1, 4).Radius(4).Background(peakBg).
			Absolute().Top(3).Left(4).ZIndex(1)
	})
}

// Field is a form row: a label, then what fn builds.
func Field(c *ui.Context, label string, fn func()) {
	ui.Row(c).Gap(10).Children(func() {
		ui.Text(c, label).Width(84).Shrink(0)
		ui.Row(c).Grow(1).Gap(8).Children(fn)
	})
}

// StatusDot is a small colored circle.
func StatusDot(c *ui.Context, color ui.Color) ui.Element {
	return ui.Box(c).Size(8, 8).Radius(4).Background(color).Shrink(0)
}

// MiddleEllipsis shortens s by its middle, with an ellipsis, to fit in
// width DIPs at the font size size, as a long path keeps its start and
// its last folder.
func MiddleEllipsis(c *ui.Context, s string, width, size float32) string {
	fits := func(t string) bool {
		w, _ := c.MeasureText(0, ui.Span{Text: t, Size: size})
		return w <= width
	}
	if fits(s) {
		return s
	}
	r := []rune(s)
	cut := func(keep int) string {
		head := (keep + 1) / 2
		return string(r[:head]) + "…" + string(r[len(r)-(keep-head):])
	}
	lo, hi := 0, len(r)-1 // the runes kept
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if fits(cut(mid)) {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return cut(lo)
}

// MiddleText is s on one line, in a box that grows to the room its row
// leaves, shortened by its middle (MiddleEllipsis) to the width the box
// had in the last frame. Style the box with what it returns; padding
// goes on the text, as pad DIPs on each side.
func MiddleText(c *ui.Context, s string, size, pad float32) ui.Element {
	box := ui.Box(c).Grow(1).MinWidth(0).Clip()
	text := s
	if w := box.Bounds().W - 2*pad - 1; w > 0 {
		text = MiddleEllipsis(c, s, w, size)
	}
	box.Children(func() {
		ui.Text(c, text).FontSize(size).SingleLine().PaddingX(pad)
	})
	return box
}
