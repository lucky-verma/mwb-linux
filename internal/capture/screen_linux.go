//go:build linux

package capture

import (
	"log/slog"
	"os/exec"
	"regexp"
	"strconv"
)

// xrandrMonitor matches an active output: "DP-4 connected primary 2560x1440+0+540".
// The size is as displayed, so a rotated monitor needs no special case.
var xrandrMonitor = regexp.MustCompile(`(?m)^\S+ connected (?:primary )?(\d+)x(\d+)\+(\d+)\+(\d+)`)

// DetectEdgeScreen returns the part of the desktop that borders the remote
// machine: the monitors touching the given side.
func DetectEdgeScreen(edge string) ScreenInfo {
	out, err := exec.Command("xrandr", "--current").Output()
	if err == nil {
		if screen, ok := edgeScreen(parseMonitors(string(out)), edge); ok {
			return screen
		}
	}
	slog.Warn("could not read the monitor layout from xrandr, assuming 1920x1080", "err", err)
	return ScreenInfo{Width: 1920, Height: 1080}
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
