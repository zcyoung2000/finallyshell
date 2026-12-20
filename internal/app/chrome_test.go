package app

import (
	"testing"

	"finallyshell/internal/config"
	"finallyshell/locales"

	"github.com/egoist/mygo/ui"
)

// TestHiddenTitleBarClearsSidebarAndCenter verifies that a macOS hidden
// title bar reserves its top drag band in the sidebar (and in the center
// column when the sidebar is moved away), and collapses back to zero when
// the title bar hides (e.g. in full screen).
func TestHiddenTitleBarClearsSidebarAndCenter(t *testing.T) {
	a, p := testApp(t)
	startHosts(a)
	a.NewTab()
	tt := ui.NewTester(a.View, 1280, 820)
	p.tt = tt
	tt.Frame()

	ipNoBar, ok := tt.Find("IP -")
	if !ok {
		t.Fatal("missing IP header without title bar")
	}
	quickNoBar, ok := tt.Find(locales.QuickConnect())
	if !ok {
		t.Fatal("missing Quick connect heading without title bar")
	}

	// Simulate macOS hidden title bar with inset traffic lights (X=16, Y=14 -> Height=40).
	tt.SetTitleBar(ui.TitleBar{Height: 40, Left: 68, Bottom: 26})
	tt.Frame()

	ipWithBar, ok := tt.Find("IP -")
	if !ok {
		t.Fatal("missing IP header with hidden title bar")
	}
	if ipWithBar.Y < 40 {
		t.Errorf("sidebar content overlaps traffic lights: IP at Y=%.1f, want >= 40", ipWithBar.Y)
	}
	if delta := ipWithBar.Y - ipNoBar.Y; delta < 38 || delta > 42 {
		t.Errorf("sidebar shifted by %.1f DIPs, want ~40", delta)
	}

	// The main content on the right does not get a separate top title bar strip.
	quickWithBar, ok := tt.Find(locales.QuickConnect())
	if !ok {
		t.Fatal("missing Quick connect heading with hidden title bar")
	}
	if quickWithBar.Y != quickNoBar.Y {
		t.Errorf("main content unexpectedly shifted from Y=%.1f to Y=%.1f", quickNoBar.Y, quickWithBar.Y)
	}

	// Moving all sidebar blocks to the right leaves no left column: the center
	// area then reserves the top band so traffic lights never overlap content.
	a.setLayout(arrangement{
		blockMonitor:  slotRightTop,
		blockSessions: slotRightBottom,
		blockPanel:    slotUnderTerminal,
	})
	tt.Frame()
	quickNoLeft, ok := tt.Find(locales.QuickConnect())
	if !ok {
		t.Fatal("missing Quick connect heading with right-only layout")
	}
	if quickNoLeft.Y < quickNoBar.Y+38 {
		t.Errorf("center content did not clear traffic lights when left column is empty: Y=%.1f vs %.1f", quickNoLeft.Y, quickNoBar.Y)
	}

	// Full screen hides the title bar (zero metrics); content reclaims the height.
	tt.SetTitleBar(ui.TitleBar{})
	tt.Frame()
	quickFull, _ := tt.Find(locales.QuickConnect())
	if quickFull.Y != quickNoBar.Y {
		t.Errorf("content did not reclaim top space when title bar hid: Y=%.1f, want %.1f", quickFull.Y, quickNoBar.Y)
	}
}

// TestSidebarVibrancyHonorsReduceTransparency ensures vibrancy leaves the
// sidebar transparent over native macOS material, and falls back cleanly to
// opaque colors.sidebar when Reduce Transparency is enabled.
func TestSidebarVibrancyHonorsReduceTransparency(t *testing.T) {
	a, p := testApp(t)
	a.NewTab()
	tt := ui.NewTester(a.View, 1280, 820)
	p.tt = tt

	// Opaque fallback when vibrancy is unavailable.
	tt.Frame()
	if got := pixel(tt, 3, 300, 1); !sameColor(got, lightColors.sidebar) || got.A != 255 {
		t.Fatalf("without vibrancy: sidebar pixel = %v, want opaque %v", got, lightColors.sidebar)
	}

	// Native vibrancy active: sidebar lets the window material show through.
	tt.SetVibrancy(true)
	tt.Frame()
	if got := pixel(tt, 3, 300, 1); got.A != 0 {
		t.Errorf("with vibrancy: sidebar pixel alpha = %d, want 0 (transparent for NSVisualEffectView)", got.A)
	}
	// Main content stays crisply opaque.
	if got := pixel(tt, 300, 300, 1); got.A != 255 {
		t.Errorf("with vibrancy: main content pixel alpha = %d, want 255 (opaque)", got.A)
	}

	// Reduce Transparency forces the opaque fallback surface.
	tt.SetPreferences(ui.Preferences{ReduceTransparency: true})
	tt.Frame()
	if got := pixel(tt, 3, 300, 1); !sameColor(got, lightColors.sidebar) || got.A != 255 {
		t.Errorf("with ReduceTransparency: sidebar pixel = %v, want opaque %v", got, lightColors.sidebar)
	}

	// Same check in dark mode.
	tt.SetDark(true)
	tt.SetPreferences(ui.Preferences{})
	tt.Frame()
	if got := pixel(tt, 3, 300, 1); got.A != 0 {
		t.Errorf("dark mode with vibrancy: sidebar pixel alpha = %d, want 0", got.A)
	}
	tt.SetPreferences(ui.Preferences{ReduceTransparency: true})
	tt.Frame()
	if got := pixel(tt, 3, 300, 1); !sameColor(got, darkColors.sidebar) || got.A != 255 {
		t.Errorf("dark mode ReduceTransparency: sidebar pixel = %v, want opaque %v", got, darkColors.sidebar)
	}
	_ = config.AppearanceDark
}

// TestIdleFramesStayQuiet ensures the redesigned UI schedules no redundant
// animation frames once settled, avoiding any idle CPU/GPU regression.
func TestIdleFramesStayQuiet(t *testing.T) {
	a, p := testApp(t)
	startHosts(a)
	demoSession(a, "web-1", "45.56.78.90")
	a.active = 0
	tt := ui.NewTester(a.View, 1280, 820)
	p.tt = tt
	tt.SetTitleBar(ui.TitleBar{Height: 40, Left: 68, Bottom: 26})
	tt.Frame()
	tt.Frame()
	if tt.FramePending() {
		t.Error("main window still has a pending frame while idle")
	}

	// Render full macOS hidden-titlebar previews with simulated traffic lights
	// at (16, 14) when SHOT_DIR is set for visual inspection.
	for _, dark := range []bool{false, true} {
		mode := "light"
		if dark {
			mode = "dark"
		}
		// Start page preview with simulated macOS traffic lights.
		sa, sp := testApp(t)
		sp.SetLocale("zh-Hans")
		startHosts(sa)
		sa.NewTab()
		stt := ui.NewTester(func(c *ui.Context) {
			sa.View(c)
			ui.Row(c).Absolute().Top(14).Left(16).Gap(8).PassThrough().Children(func() {
				for _, k := range [][2]string{{"#ff5f57", "#e0443e"}, {"#febc2e", "#dea123"}, {"#28c840", "#1aab29"}} {
					ui.Box(c).Size(12, 12).Radius(6).Background(ui.Hex(k[0])).Border(0.5, ui.Hex(k[1]))
				}
			})
		}, 1280, 820)
		stt.SetScale(2)
		stt.SetLocale("zh-Hans")
		stt.SetDark(dark)
		stt.SetTitleBar(ui.TitleBar{Height: 40, Left: 68, Bottom: 26})
		sp.tt = stt
		stt.Frame()
		stt.Frame()
		saveShot(t, stt, "preview-start-"+mode+".png")
	}
}

// TestSecondaryWindowsHiddenTitleBar verifies that Options, Connection Editor,
// and Connection Manager adapt cleanly to the macOS hidden title bar and
// sidebar vibrancy, with no clipped form section headers.
func TestSecondaryWindowsHiddenTitleBar(t *testing.T) {
	drawLights := func(c *ui.Context) {
		ui.Row(c).Absolute().Top(14).Left(16).Gap(8).PassThrough().Children(func() {
			for _, k := range [][2]string{{"#ff5f57", "#e0443e"}, {"#febc2e", "#dea123"}, {"#28c840", "#1aab29"}} {
				ui.Box(c).Size(12, 12).Radius(6).Background(ui.Hex(k[0])).Border(0.5, ui.Hex(k[1]))
			}
		})
	}

	// 1. Options window with hidden title bar + vibrancy.
	a, p := testApp(t)
	p.SetLocale("zh-Hans")
	a.openOptions()
	optView := p.windows[WindowOptions].view
	opt := ui.NewTester(func(c *ui.Context) {
		optView(c)
		drawLights(c)
	}, 780, 620)
	opt.SetScale(2)
	opt.SetLocale("zh-Hans")
	opt.SetDark(true)
	opt.SetTitleBar(ui.TitleBar{Height: 40, Left: 68, Bottom: 26})
	opt.Frame()
	if row, ok := opt.AccessByRole(ui.RoleTreeItem, locales.OptionsGeneral()); !ok || row.Bounds.Y < 40 {
		t.Fatalf("options nav item overlaps traffic lights: ok=%v bounds=%+v", ok, row.Bounds)
	}
	saveShot(t, opt, "preview-options-dark.png")
	opt.SetDark(false)
	opt.Frame()
	saveShot(t, opt, "preview-options-light.png")

	// Verify vibrancy transparency on Options sidebar.
	optPlain := ui.NewTester(optView, 780, 620)
	optPlain.SetTitleBar(ui.TitleBar{Height: 40, Left: 68, Bottom: 26})
	optPlain.SetVibrancy(true)
	optPlain.Frame()
	if got := pixel(optPlain, 10, 500, 1); got.A != 0 {
		t.Errorf("options vibrant sidebar alpha = %d, want 0", got.A)
	}
	if got := pixel(optPlain, 400, 300, 1); got.A != 255 {
		t.Errorf("options content pane alpha = %d, want 255", got.A)
	}

	// 2. Non-modal Connection Editor with hidden title bar.
	startHosts(a)
	h := a.hosts.Live()[0]
	a.openEditor(h, "")
	edView := p.windows[WindowEditor].view
	ed := ui.NewTester(func(c *ui.Context) {
		edView(c)
		drawLights(c)
	}, 700, 640)
	ed.SetScale(2)
	ed.SetLocale("zh-Hans")
	ed.SetDark(true)
	ed.SetTitleBar(ui.TitleBar{Height: 40, Left: 68, Bottom: 26})
	ed.Frame()
	ed.Frame()
	if gen, ok := ed.Find(locales.SectionGeneral()); !ok || gen.H < 12 {
		t.Errorf("editor General section header missing or clipped: ok=%v bounds=%+v", ok, gen)
	}
	saveShot(t, ed, "preview-editor-dark.png")

	// 3. Connection Manager with frameless centered title bar.
	a.showManager(false)
	mgrView := p.windows[WindowManager].view
	mgr := ui.NewTester(func(c *ui.Context) {
		mgrView(c)
		drawLights(c)
	}, 1000, 640)
	mgr.SetScale(2)
	mgr.SetLocale("zh-Hans")
	mgr.SetDark(true)
	mgr.SetTitleBar(ui.TitleBar{Height: 40, Left: 68, Bottom: 26})
	mgr.Frame()
	if titleBox, ok := mgr.Find(locales.ManagerTitle()); !ok || titleBox.Y >= 40 {
		t.Errorf("manager frameless header title missing: ok=%v bounds=%+v", ok, titleBox)
	}
	saveShot(t, mgr, "preview-manager-dark.png")
}
