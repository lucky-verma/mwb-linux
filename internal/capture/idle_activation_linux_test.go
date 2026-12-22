//go:build linux

package capture

import (
	"testing"
	"time"
)

// The local cursor was left on the remote screen and the remote machine's own
// mouse then crossed back. The tracked position never moves in that case.
//
// Device discovery is stubbed in both tests: switching to the remote grabs every
// input device it finds, including those of the machine running the tests.
func TestAcceptsActivationFromRemoteMouseWhileOursIsIdle(t *testing.T) {
	for _, edge := range []string{"left", "right"} {
		c := New(nil, ScreenInfo{Width: 1280, Height: 800}, edge)
		c.pointer = &recordingPointer{}
		c.findDevicesFn = func() ([]string, error) { return nil, nil }
		if !c.switchToRemote(400) {
			t.Fatalf("%s: switch refused", edge)
		}
		c.remoteX = c.remoteW / 2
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
	c.switchToRemote(400)
	c.canReturn = true
	c.lastMotion = time.Now().Add(-time.Minute)
	// Moving to the return edge exits before anything is sent to the remote.
	c.handleRelWithMultiplier(inputEvent{Type: evRel, Code: relX, Value: 4000}, 1)
	if time.Since(c.lastMotion) >= remoteMotionIdle {
		t.Fatal("pointer motion did not restart the idle timer")
	}
}
