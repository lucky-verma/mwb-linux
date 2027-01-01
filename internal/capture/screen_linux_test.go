//go:build linux

package capture

import "testing"

// A tall rotated monitor on the right, and the main one 540 px below its top.
const offsetLayout = `Screen 0: minimum 8 x 8, current 4000 x 2560, maximum 32767 x 32767
DP-2 connected 1440x2560+2560+0 right (normal left inverted right x axis y axis) 600mm x 340mm
   2560x1440     59.95*+ 143.97
DP-3 disconnected (normal left inverted right x axis y axis)
DP-4 connected primary 2560x1440+0+540 (normal left inverted right x axis y axis) 697mm x 393mm
   2560x1440    143.97*+  59.95
HDMI-0 connected (normal left inverted right x axis y axis)
`

func TestEdgeScreen(t *testing.T) {
	offset := parseMonitors(offsetLayout)
	if got := desktopBounds(offset); got != (ScreenInfo{Width: 4000, Height: 2560}) {
		t.Fatalf("full desktop bounds = %+v", got)
	}
	if len(offset) != 2 {
		t.Fatalf("parsed %d monitors, want the 2 active ones", len(offset))
	}
	stacked := []ScreenInfo{{Width: 1920, Height: 1080}, {Y: 1080, Width: 2560, Height: 1440}}
	for _, tt := range []struct {
		name     string
		monitors []ScreenInfo
		edge     string
		want     ScreenInfo
	}{
		{"offset left", offset, "left", ScreenInfo{X: 0, Y: 540, Width: 2560, Height: 1440}},
		{"offset right", offset, "right", ScreenInfo{X: 2560, Y: 0, Width: 1440, Height: 2560}},
		{"stacked left", stacked, "left", ScreenInfo{Width: 1920, Height: 2520}},
		{"stacked right touches only one", stacked, "right", ScreenInfo{Y: 1080, Width: 2560, Height: 1440}},
		{"single", stacked[:1], "right", ScreenInfo{Width: 1920, Height: 1080}},
	} {
		if got, ok := edgeScreen(tt.monitors, tt.edge); !ok || got != tt.want {
			t.Errorf("%s: %+v, %v; want %+v", tt.name, got, ok, tt.want)
		}
	}
	if _, ok := edgeScreen(nil, "left"); ok {
		t.Error("no monitors must fall back to the default")
	}
}

// Leaving at some height and coming back must land at that height.
func TestCrossingHeightWithMonitorOffset(t *testing.T) {
	for _, edge := range []string{"left", "right"} {
		screen, _ := edgeScreen(parseMonitors(offsetLayout), edge)
		c := New(nil, screen, edge)
		for _, y := range []int32{screen.Y, screen.Y + screen.Height/3, screen.Y + screen.Height - 1} {
			fraction := c.entryFraction(y)
			if fraction < 0 || fraction >= 1 {
				t.Fatalf("%s: y=%d leaves at %.2f of the remote height", edge, y, fraction)
			}
			c.remoteY = int32(fraction * float64(c.remoteH))
			x, back := c.SafeEntryPosition()
			if diff := back - y; diff < -3 || diff > 3 {
				t.Errorf("%s: left at y=%d, came back at y=%d", edge, y, back)
			}
			if x < screen.X || x >= screen.X+screen.Width {
				t.Errorf("%s: came back at x=%d, outside the edge monitor", edge, x)
			}
		}
	}
}

func TestEdgeIsOuterSideOfDesktop(t *testing.T) {
	screen, _ := edgeScreen(parseMonitors(offsetLayout), "right")
	c := New(nil, screen, "right")
	if c.edgeDistance(2560) <= rearmDistance {
		t.Error("the border between two local monitors counts as the remote edge")
	}
	if c.edgeDistance(3999) != 0 {
		t.Error("the last desktop column is not the remote edge")
	}
}

// After a reconnect the pointer can still rest on the edge it left through.
// That must not send it straight back to the remote.
func TestNewCapturerDoesNotSwitchUntilPointerLeavesEdge(t *testing.T) {
	c := New(nil, ScreenInfo{Width: 1920, Height: 1080}, "left")
	if c.reachedEdge(0) {
		t.Fatal("switched without the pointer moving to the edge")
	}
	if c.reachedEdge(500) {
		t.Fatal("switched away from the edge")
	}
	if !c.reachedEdge(0) {
		t.Fatal("did not switch when the pointer moved to the edge")
	}
}
