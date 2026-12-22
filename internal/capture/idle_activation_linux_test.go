//go:build linux

package capture

import (
	"testing"
	"time"
)

// The local cursor was left on the remote screen and the remote machine's own
// mouse then crossed back. The tracked position never moves in that case.
//
// State is set directly instead of crossing for real: a crossing grabs every
// input device on the machine running the tests.
func TestAcceptsActivationFromRemoteMouseWhileOursIsIdle(t *testing.T) {
	for _, edge := range []string{"left", "right"} {
		c := New(nil, ScreenInfo{Width: 1280, Height: 800}, edge)
		c.active = false
		c.remoteX = c.remoteW / 2
		c.lastMotion = time.Now()
		if c.AcceptsActivation() {
			t.Fatalf("%s: accepted an arrival while our own pointer was moving", edge)
		}
		c.lastMotion = time.Now().Add(-remoteMotionIdle)
		if !c.AcceptsActivation() {
			t.Fatalf("%s: rejected the remote mouse while ours was idle", edge)
		}
	}
}

// Pushing our own pointer into the remote's far edge must not bring it home,
// even after a pause: each movement restarts the idle timer.
func TestOwnMotionAtFarEdgeRestartsIdleTimer(t *testing.T) {
	c := New(nil, ScreenInfo{Width: 1280, Height: 800}, "left")
	c.pointer = &recordingPointer{}
	c.findDevicesFn = func() ([]string, error) { return nil, nil }
	c.active = false
	c.canReturn = true
	c.lastMotion = time.Now().Add(-time.Minute)
	// Moving to the return edge exits before anything is sent to the remote.
	c.handleRel(inputEvent{Type: evRel, Code: relX, Value: 4000})
	if time.Since(c.lastMotion) >= remoteMotionIdle {
		t.Fatal("pointer motion did not restart the idle timer")
	}
}
