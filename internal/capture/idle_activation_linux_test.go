//go:build linux

package capture

import (
	"testing"
	"time"

	"github.com/lucky-verma/mwb-linux/internal/network"
	"github.com/lucky-verma/mwb-linux/internal/protocol"
)

// The local cursor was left on the remote screen and the remote machine's own
// mouse then crossed back. The tracked position never moves in that case.
func TestAcceptsActivationFromRemoteMouseWhileOursIsIdle(t *testing.T) {
	for _, edge := range []string{"left", "right"} {
		c, grabbed := newFakeIsolated(t, 2)
		pointer := &recordingPointer{}
		c.pointer = pointer
		c.screen = ScreenInfo{Width: 1280, Height: 800}
		c.edgeSide = edge
		c.remoteW = 1920
		c.remoteX = c.remoteW / 2
		c.applyIsolation()
		if grabbed() != 2 {
			t.Fatal("expected mouse and keyboard to be isolated")
		}
		h := network.Handler{ShouldActivate: c.AcceptsActivation, OnActivated: func() { c.SetActive(true) }}
		switched := &protocol.Packet{Type: protocol.MachineSwitched}
		c.lastMotion = time.Now()
		h.HandlePacket(switched)
		if c.IsActive() || grabbed() != 2 || pointer.moved {
			t.Fatalf("%s: accepted an arrival while our own pointer was moving", edge)
		}
		c.lastMotion = time.Now().Add(-remoteMotionIdle)
		h.HandlePacket(switched)
		if !c.IsActive() || !pointer.moved || grabbed() != 0 {
			t.Fatalf("%s: idle return failed to restore the pointer and both devices", edge)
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
