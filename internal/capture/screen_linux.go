//go:build linux

package capture

import (
	"context"
	"log/slog"
	"os/exec"
	"regexp"
	"strconv"
	"time"
)

// xrandrMonitor matches an active output: "DP-4 connected primary 2560x1440+0+540".
// The size is as displayed, so a rotated monitor needs no special case.
var xrandrMonitor = regexp.MustCompile(`(?m)^\S+ connected (?:primary )?(\d+)x(\d+)\+(\d+)\+(\d+)`)

// DetectScreens returns the shared edge and the full desktop used by uinput.
func DetectScreens(edge string) (ScreenInfo, ScreenInfo) {
	DetectDisplay() // xrandr also needs DISPLAY when clipboard sharing is off.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "xrandr", "--current").Output()
	if err == nil {
		monitors := parseMonitors(string(out))
		if screen, ok := edgeScreen(monitors, edge); ok {
			return screen, desktopBounds(monitors)
		}
	}
	slog.Warn("could not read the monitor layout from xrandr, assuming 1920x1080", "err", err)
	fallback := ScreenInfo{Width: 1920, Height: 1080}
	return fallback, fallback
}

func desktopBounds(monitors []ScreenInfo) (screen ScreenInfo) {
	for _, m := range monitors {
		screen.Width = max(screen.Width, m.X+m.Width)
		screen.Height = max(screen.Height, m.Y+m.Height)
	}
	return screen
}

func parseMonitors(xrandr string) []ScreenInfo {
	var monitors []ScreenInfo
	for _, m := range xrandrMonitor.FindAllStringSubmatch(xrandr, -1) {
		var v [4]int32
		for i := range v {
			n, err := strconv.ParseInt(m[i+1], 10, 32)
			if err != nil {
				return nil
			}
			v[i] = int32(n)
		}
		monitors = append(monitors, ScreenInfo{Width: v[0], Height: v[1], X: v[2], Y: v[3]})
	}
	return monitors
}

// edgeScreen joins the monitors that touch the outer left or right side of the
// desktop. Stacked monitors on that side count as one tall screen, as wide as
// the narrowest of them so the entry point is on a monitor at any height.
func edgeScreen(monitors []ScreenInfo, edge string) (ScreenInfo, bool) {
	if len(monitors) == 0 {
		return ScreenInfo{}, false
	}
	side := func(m ScreenInfo) int32 {
		if edge == "right" {
			return m.X + m.Width
		}
		return -m.X
	}
	outer := side(monitors[0])
	for _, m := range monitors[1:] {
		outer = max(outer, side(m))
	}
	var s ScreenInfo
	found := false
	for _, m := range monitors {
		if side(m) != outer {
			continue
		}
		if !found {
			s, found = m, true
			continue
		}
		bottom := max(s.Y+s.Height, m.Y+m.Height)
		s.Y = min(s.Y, m.Y)
		s.Height = bottom - s.Y
		s.Width = min(s.Width, m.Width)
		if edge == "right" {
			s.X = outer - s.Width
		}
	}
	return s, true
}
