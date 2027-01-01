// internal/network/handler_test.go
package network

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/lucky-verma/mwb-linux/internal/input"
	"github.com/lucky-verma/mwb-linux/internal/protocol"
)

// MockInputDevice records calls for testing.
type MockInputDevice struct {
	MouseMoves  []struct{ X, Y int32 }
	ButtonDowns []uint16
	ButtonUps   []uint16
	Wheels      []int32
	KeyDowns    []uint16
	KeyUps      []uint16
}

func (m *MockInputDevice) MoveTo(x, y int32) error {
	m.MouseMoves = append(m.MouseMoves, struct{ X, Y int32 }{x, y})
	return nil
}
func (m *MockInputDevice) ButtonDown(btn uint16) error {
	m.ButtonDowns = append(m.ButtonDowns, btn)
	return nil
}
func (m *MockInputDevice) ButtonUp(btn uint16) error {
	m.ButtonUps = append(m.ButtonUps, btn)
	return nil
}
func (m *MockInputDevice) Wheel(delta int32) error {
	m.Wheels = append(m.Wheels, delta)
	return nil
}
func (m *MockInputDevice) HWheel(delta int32) error {
	return nil
}
func (m *MockInputDevice) KeyDown(code uint16) error {
	m.KeyDowns = append(m.KeyDowns, code)
	return nil
}
func (m *MockInputDevice) KeyUp(code uint16) error {
	m.KeyUps = append(m.KeyUps, code)
	return nil
}

func keyboardPacket(vk, flags int32) *protocol.Packet {
	return &protocol.Packet{
		Type:     protocol.Keyboard,
		Keyboard: protocol.KeyboardData{WVk: vk, DwFlags: flags},
	}
}

func mouseButtonPacket(flags, button int32) *protocol.Packet {
	return &protocol.Packet{
		Type:  protocol.Mouse,
		Mouse: protocol.MouseData{DwFlags: flags, WheelDelta: button},
	}
}

func TestResetInputReleasesHeldInput(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, Keyboard: mock}
	h.HandlePacket(keyboardPacket(0x5B, 0)) // Left Super; its key-up never arrives.
	h.HandlePacket(keyboardPacket(0x4C, 0))
	h.HandlePacket(keyboardPacket(0x4C, 0)) // Repeat must still be injected.
	h.HandlePacket(keyboardPacket(0x41, 0))
	h.HandlePacket(keyboardPacket(0x41, protocol.LLKHF_UP))
	h.HandlePacket(keyboardPacket(0xA2, 0)) // Flushed before the mouse packet.
	for _, pkt := range []*protocol.Packet{
		mouseButtonPacket(protocol.WM_LBUTTONDOWN, 0),
		mouseButtonPacket(protocol.WM_LBUTTONDOWN, 0),
		mouseButtonPacket(protocol.WM_RBUTTONDOWN, 0),
		mouseButtonPacket(protocol.WM_MBUTTONDOWN, 0),
		mouseButtonPacket(protocol.WM_XBUTTONDOWN, 1),
		mouseButtonPacket(protocol.WM_XBUTTONDOWN, 2),
		mouseButtonPacket(protocol.WM_RBUTTONUP, 0),
	} {
		h.HandlePacket(pkt)
	}

	if err := h.ResetInput(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(mock.KeyUps)
	wantKeys := []uint16{input.KEY_A, input.KEY_L, input.KEY_LEFTMETA, input.KEY_LEFTCTRL}
	slices.Sort(wantKeys)
	if !reflect.DeepEqual(mock.KeyUps, wantKeys) {
		t.Errorf("KeyUps = %v, want %v", mock.KeyUps, wantKeys)
	}
	slices.Sort(mock.ButtonUps)
	wantButtons := []uint16{input.BTN_LEFT, input.BTN_RIGHT, input.BTN_MIDDLE, input.BTN_SIDE, input.BTN_EXTRA}
	slices.Sort(wantButtons)
	if !reflect.DeepEqual(mock.ButtonUps, wantButtons) {
		t.Errorf("ButtonUps = %v, want %v", mock.ButtonUps, wantButtons)
	}
	if count := len(mock.KeyDowns); count != 5 {
		t.Errorf("KeyDowns count = %d, want 5 (including repeat and deferred Ctrl)", count)
	}
	if err := h.ResetInput(); err != nil {
		t.Fatal(err)
	}
	if len(mock.KeyUps) != len(wantKeys) || len(mock.ButtonUps) != len(wantButtons) {
		t.Fatal("second reset released already-cleared input")
	}
}

func TestHideMouseDiscardsPendingCtrl(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, Keyboard: mock}
	h.HandlePacket(keyboardPacket(0x5B, 0))
	h.HandlePacket(mouseButtonPacket(protocol.WM_LBUTTONDOWN, 0))
	h.HandlePacket(keyboardPacket(0xA2, 0))
	h.HandlePacket(&protocol.Packet{Type: protocol.HideMouse})

	if want := []uint16{input.KEY_LEFTMETA}; !reflect.DeepEqual(mock.KeyDowns, want) {
		t.Errorf("KeyDowns = %v, want %v (no pending Ctrl injection)", mock.KeyDowns, want)
	}
	if want := []uint16{input.KEY_LEFTMETA}; !reflect.DeepEqual(mock.KeyUps, want) {
		t.Errorf("KeyUps = %v, want %v", mock.KeyUps, want)
	}
	if want := []uint16{input.BTN_LEFT}; !reflect.DeepEqual(mock.ButtonUps, want) {
		t.Errorf("ButtonUps = %v, want %v", mock.ButtonUps, want)
	}
	h.HandlePacket(keyboardPacket(0x41, 0))
	if want := []uint16{input.KEY_LEFTMETA, input.KEY_A}; !reflect.DeepEqual(mock.KeyDowns, want) {
		t.Errorf("KeyDowns after reentry = %v, want %v", mock.KeyDowns, want)
	}
}

func TestResetInputClearsAltGrSuppression(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, Keyboard: mock}
	h.HandlePacket(keyboardPacket(0xA2, 0))
	h.HandlePacket(keyboardPacket(0xA5, protocol.LLKHF_EXTENDED))
	if err := h.ResetInput(); err != nil {
		t.Fatal(err)
	}
	h.HandlePacket(keyboardPacket(0xA2, protocol.LLKHF_UP))
	if want := []uint16{input.KEY_RIGHTALT, input.KEY_LEFTCTRL}; !reflect.DeepEqual(mock.KeyUps, want) {
		t.Errorf("KeyUps = %v, want %v (new Ctrl-up must not be suppressed)", mock.KeyUps, want)
	}
}

type failingInputDevice struct {
	MockInputDevice
	downErr error
	upErr   error
}

func (m *failingInputDevice) KeyDown(code uint16) error {
	_ = m.MockInputDevice.KeyDown(code)
	return m.downErr
}

func (m *failingInputDevice) ButtonDown(button uint16) error {
	_ = m.MockInputDevice.ButtonDown(button)
	return m.downErr
}

func (m *failingInputDevice) KeyUp(code uint16) error {
	_ = m.MockInputDevice.KeyUp(code)
	return m.upErr
}

func (m *failingInputDevice) ButtonUp(button uint16) error {
	_ = m.MockInputDevice.ButtonUp(button)
	return m.upErr
}

func TestResetInputRetriesFailedReleases(t *testing.T) {
	writeErr := errors.New("input write failed")
	mock := &failingInputDevice{downErr: writeErr, upErr: writeErr}
	h := &Handler{Mouse: mock, Keyboard: mock}
	h.HandlePacket(keyboardPacket(0x5B, 0))
	h.HandlePacket(keyboardPacket(0x4C, 0))
	h.HandlePacket(mouseButtonPacket(protocol.WM_LBUTTONDOWN, 0))
	h.HandlePacket(mouseButtonPacket(protocol.WM_RBUTTONDOWN, 0))
	// Failed normal releases must not discard potentially held state either.
	h.HandlePacket(keyboardPacket(0x4C, protocol.LLKHF_UP))
	h.HandlePacket(mouseButtonPacket(protocol.WM_RBUTTONUP, 0))
	mock.KeyUps, mock.ButtonUps = nil, nil

	if err := h.ResetInput(); !errors.Is(err, writeErr) {
		t.Fatalf("ResetInput error = %v, want %v", err, writeErr)
	}
	if len(mock.KeyUps) != 2 || len(mock.ButtonUps) != 2 {
		t.Fatalf("cleanup stopped early: key releases=%v, button releases=%v", mock.KeyUps, mock.ButtonUps)
	}

	mock.upErr = nil
	if err := h.ResetInput(); err != nil {
		t.Fatal(err)
	}
	if len(mock.KeyUps) != 4 || len(mock.ButtonUps) != 4 {
		t.Fatalf("failed releases were not retried: keys=%v, buttons=%v", mock.KeyUps, mock.ButtonUps)
	}
	if err := h.ResetInput(); err != nil {
		t.Fatal(err)
	}
	if len(mock.KeyUps) != 4 || len(mock.ButtonUps) != 4 {
		t.Fatal("successful retries were not cleared")
	}
}

func TestResetInputRetriesFailedCtrlTapRelease(t *testing.T) {
	mock := &failingInputDevice{upErr: errors.New("release failed")}
	h := &Handler{Mouse: mock, Keyboard: mock}
	h.HandlePacket(keyboardPacket(0xA2, 0))
	h.HandlePacket(keyboardPacket(0xA2, protocol.LLKHF_UP))

	mock.upErr = nil
	if err := h.ResetInput(); err != nil {
		t.Fatal(err)
	}
	if want := []uint16{input.KEY_LEFTCTRL, input.KEY_LEFTCTRL}; !reflect.DeepEqual(mock.KeyUps, want) {
		t.Errorf("KeyUps = %v, want %v (retry the failed Ctrl tap release)", mock.KeyUps, want)
	}
}

func TestHandleMouseMove(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, Keyboard: mock}

	pkt := &protocol.Packet{Type: protocol.Mouse}
	pkt.Mouse.X = 32768
	pkt.Mouse.Y = 16384
	pkt.Mouse.DwFlags = protocol.WM_MOUSEMOVE

	h.HandlePacket(pkt)

	if len(mock.MouseMoves) != 1 {
		t.Fatalf("expected 1 move, got %d", len(mock.MouseMoves))
	}
	if mock.MouseMoves[0].X != 32768 || mock.MouseMoves[0].Y != 16384 {
		t.Errorf("move = (%d,%d), want (32768,16384)", mock.MouseMoves[0].X, mock.MouseMoves[0].Y)
	}
}

func sendMove(h *Handler, x, y int32) {
	p := &protocol.Packet{Type: protocol.Mouse}
	p.Mouse.X, p.Mouse.Y, p.Mouse.DwFlags = x, y, protocol.WM_MOUSEMOVE
	h.HandlePacket(p)
}

func TestRelativeMouseNeverInjectsMarkers(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, DesktopWidth: 1920, DesktopHeight: 1080}
	sendMove(h, 30000, 40000)
	sendMove(h, -100010, 100005)
	last := mock.MouseMoves[len(mock.MouseMoves)-1]
	if last.X != 29659 || last.Y != 40303 {
		t.Fatalf("relative move landed at %+v", last)
	}
	for _, flag := range []int32{protocol.WM_LBUTTONDOWN, protocol.WM_LBUTTONUP} {
		p := mouseButtonPacket(flag, 0)
		p.Mouse.X, p.Mouse.Y = 100000, 100000
		h.HandlePacket(p)
	}
	if len(mock.MouseMoves) != 2 || len(mock.ButtonDowns) != 1 || len(mock.ButtonUps) != 1 {
		t.Fatalf("relative click must stay at the current pointer: %+v", mock)
	}
}

func TestRelativeReturnUsesOnlySharedEdge(t *testing.T) {
	for _, edge := range []string{"left", "right"} {
		t.Run(edge, func(t *testing.T) {
			mock := &MockInputDevice{}
			h := &Handler{Mouse: mock, DesktopWidth: 4000, DesktopHeight: 2560, RemoteEdge: edge}
			var returns []int32
			h.OnReturn = func(x, y int32) error {
				if y != 32768 {
					t.Errorf("height changed to %d", y)
				}
				returns = append(returns, x)
				return nil
			}
			toward, entry := int32(-104000), int32(32)
			if edge == "right" {
				toward, entry = -toward, 65535-entry
			}
			h.HandlePacket(&protocol.Packet{Type: protocol.MachineSwitched})
			sendMove(h, entry, 32768)
			sendMove(h, toward, 100000) // entry jitter must not bounce
			sendMove(h, 100000, 100010)
			if got := mock.MouseMoves[len(mock.MouseMoves)-1]; got.Y <= 32768 || got.X <= 0 || got.X >= 65535 {
				t.Fatalf("motion alongside the shared edge = %+v", got)
			}
			sendMove(h, 100000, -100010)
			sendMove(h, -toward, 100000) // far edge
			if len(returns) != 0 {
				t.Fatalf("premature return: %v", returns)
			}
			sendMove(h, toward, 100000)
			sendMove(h, toward, 100000)
			if len(returns) != 1 || returns[0] <= 0 || returns[0] >= 65535 || (returns[0] > 32768) != (edge == "left") {
				t.Fatalf("expected one return inside the Windows edge, got %v", returns)
			}
		})
	}
}

func TestRelativeMoveAfterDisconnectUsesFreshPosition(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, DesktopWidth: 4000, DesktopHeight: 2560, InboundMultiplier: 2}
	sendMove(h, 64000, 1000)
	if err := h.ResetInput(); err != nil {
		t.Fatal(err)
	}
	sendMove(h, 100010, -100010)
	if got := mock.MouseMoves[1]; got.X != 33096 || got.Y != 32256 {
		t.Fatalf("relative move without an entry packet = %+v", got)
	}
	sendMove(h, -12, 65570)
	if got := mock.MouseMoves[2]; got.X != 0 || got.Y != 65535 {
		t.Fatalf("out-of-bounds absolute position = %+v", got)
	}
}

func TestInboundMultiplier_DefaultMirrors(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, Keyboard: mock} // unset -> treated as 1.0
	sendMove(h, 5000, 5000)
	sendMove(h, 5300, 5200)
	last := mock.MouseMoves[len(mock.MouseMoves)-1]
	if last.X != 5300 || last.Y != 5200 {
		t.Errorf("default move = (%d,%d), want (5300,5200) 1:1 mirror", last.X, last.Y)
	}
}

func TestInboundMultiplier_ScalesDeltas(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, Keyboard: mock, InboundMultiplier: 2.0}
	sendMove(h, 10000, 10000) // seeds (snap to position)
	sendMove(h, 10100, 10080) // delta (100,80) * 2 -> (200,160) => (10200,10160)
	if mock.MouseMoves[0].X != 10000 || mock.MouseMoves[0].Y != 10000 {
		t.Errorf("seed move = (%d,%d), want (10000,10000)", mock.MouseMoves[0].X, mock.MouseMoves[0].Y)
	}
	last := mock.MouseMoves[len(mock.MouseMoves)-1]
	if last.X != 10200 || last.Y != 10160 {
		t.Errorf("scaled move = (%d,%d), want (10200,10160)", last.X, last.Y)
	}
}

func TestInboundMultiplierCanReachDock(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, InboundMultiplier: 0.5}
	sendMove(h, 2000, 30000)
	sendMove(h, 0, 30100)
	if got := mock.MouseMoves[1]; got.X != 0 || got.Y != 30050 {
		t.Fatalf("left edge = %+v, want (0, 30050)", got)
	}
	sendMove(h, 30000, 64000)
	sendMove(h, 30100, 65535)
	if got := mock.MouseMoves[3]; got.X != 30050 || got.Y != 65535 {
		t.Fatalf("bottom edge = %+v, want (30050, 65535)", got)
	}
}

func TestInboundMultiplier_JumpSnaps(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, Keyboard: mock, InboundMultiplier: 3.0}
	sendMove(h, 10000, 10000)
	sendMove(h, 60000, 60000) // delta > threshold => snap, not scaled
	last := mock.MouseMoves[len(mock.MouseMoves)-1]
	if last.X != 60000 || last.Y != 60000 {
		t.Errorf("jump move = (%d,%d), want (60000,60000) snapped", last.X, last.Y)
	}
}

func TestHandleMachineSwitchedActivatesWhenAccepted(t *testing.T) {
	mock := &MockInputDevice{}
	activated := false
	h := &Handler{
		Mouse:          mock,
		Keyboard:       mock,
		OnActivated:    func() { activated = true },
		ShouldActivate: func() bool { return true },
	}

	h.HandlePacket(&protocol.Packet{Type: protocol.MachineSwitched})
	if !activated {
		t.Fatal("expected accepted MachineSwitched to activate local control")
	}
}

func TestHandleMachineSwitchedIgnoresRejectedFarEdge(t *testing.T) {
	mock := &MockInputDevice{}
	activated := false
	h := &Handler{
		Mouse:          mock,
		Keyboard:       mock,
		OnActivated:    func() { activated = true },
		ShouldActivate: func() bool { return false },
	}

	h.HandlePacket(&protocol.Packet{Type: protocol.MachineSwitched})
	if activated {
		t.Fatal("rejected MachineSwitched should not activate local control")
	}
}

func TestHandleNextMachineReclaimsWhenAccepted(t *testing.T) {
	mock := &MockInputDevice{}
	reclaimed := false
	h := &Handler{
		Mouse:       mock,
		Keyboard:    mock,
		OnReclaimed: func() { reclaimed = true },
		ShouldReclaim: func(requestX, requestY, targetID int32) bool {
			return requestX == 1200 && requestY == 30000 && targetID == 2
		},
	}

	pkt := &protocol.Packet{Type: protocol.NextMachine}
	pkt.Mouse.X = 1200
	pkt.Mouse.Y = 30000
	pkt.Mouse.WheelDelta = 2

	h.HandlePacket(pkt)
	if !reclaimed {
		t.Fatal("expected accepted NextMachine to reclaim local control")
	}
}

func TestHandleNextMachineIgnoresRejectedFarEdge(t *testing.T) {
	mock := &MockInputDevice{}
	reclaimed := false
	h := &Handler{
		Mouse:         mock,
		Keyboard:      mock,
		OnReclaimed:   func() { reclaimed = true },
		ShouldReclaim: func(requestX, requestY, targetID int32) bool { return false },
	}

	pkt := &protocol.Packet{Type: protocol.NextMachine}
	pkt.Mouse.X = 65000
	pkt.Mouse.Y = 30000
	pkt.Mouse.WheelDelta = 2

	h.HandlePacket(pkt)
	if reclaimed {
		t.Fatal("rejected NextMachine should not reclaim local control")
	}
}

func TestBothActivationPacketsSignalCommonActivation(t *testing.T) {
	mock := &MockInputDevice{}
	activations := 0
	h := &Handler{
		Mouse:          mock,
		Keyboard:       mock,
		OnBecameActive: func() { activations++ },
	}

	h.HandlePacket(&protocol.Packet{Type: protocol.MachineSwitched})
	h.HandlePacket(&protocol.Packet{Type: protocol.NextMachine})

	if activations != 2 {
		t.Fatalf("common activations = %d, want one for each accepted packet form", activations)
	}
}

func TestHandleMouseButtons(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, Keyboard: mock}

	pkt := &protocol.Packet{Type: protocol.Mouse}
	pkt.Mouse.DwFlags = protocol.WM_LBUTTONDOWN
	h.HandlePacket(pkt)
	if len(mock.ButtonDowns) != 1 || mock.ButtonDowns[0] != input.BTN_LEFT {
		t.Errorf("expected BTN_LEFT down, got %v", mock.ButtonDowns)
	}

	pkt.Mouse.DwFlags = protocol.WM_LBUTTONUP
	h.HandlePacket(pkt)
	if len(mock.ButtonUps) != 1 || mock.ButtonUps[0] != input.BTN_LEFT {
		t.Errorf("expected BTN_LEFT up, got %v", mock.ButtonUps)
	}
}

func TestHandleKeyboard(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, Keyboard: mock}

	expectedCode, ok := input.VKToKeyCode(0x41)
	if !ok {
		t.Fatal("VKToKeyCode(0x41) should map VK_A")
	}

	// Key down: VK_A (0x41)
	pkt := &protocol.Packet{Type: protocol.Keyboard}
	pkt.Keyboard.WVk = 0x41
	pkt.Keyboard.DwFlags = 0

	h.HandlePacket(pkt)
	if len(mock.KeyDowns) != 1 || mock.KeyDowns[0] != expectedCode {
		t.Errorf("expected keycode %d down, got %v", expectedCode, mock.KeyDowns)
	}

	// Key up: VK_A with LLKHF_UP (0x80)
	pkt.Keyboard.DwFlags = protocol.LLKHF_UP
	h.HandlePacket(pkt)
	if len(mock.KeyUps) != 1 || mock.KeyUps[0] != expectedCode {
		t.Errorf("expected keycode %d up, got %v", expectedCode, mock.KeyUps)
	}
}

func TestHandleKeyboardGermanLayout(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, Keyboard: mock, KeyboardLayout: "de"}

	pkt := &protocol.Packet{Type: protocol.Keyboard}
	pkt.Keyboard.WVk = 0x5A // VK_Z; German layout should inject the physical Y key.

	h.HandlePacket(pkt)
	if len(mock.KeyDowns) != 1 || mock.KeyDowns[0] != input.KEY_Y {
		t.Errorf("expected KEY_Y down for German VK_Z, got %v", mock.KeyDowns)
	}
}

func TestHandleKeyboardGermanAltGrDropsSyntheticCtrl(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, Keyboard: mock, KeyboardLayout: "de"}
	sendKey := func(vk, flags int32) {
		pkt := &protocol.Packet{Type: protocol.Keyboard}
		pkt.Keyboard.WVk = vk
		pkt.Keyboard.DwFlags = flags
		h.HandlePacket(pkt)
	}

	sendKey(0xA2, 0)                       // Windows AltGr synthetic Ctrl down.
	sendKey(0xA5, protocol.LLKHF_EXTENDED) // Right Alt down.
	sendKey(0x51, 0)                       // German AltGr+Q => @.
	sendKey(0x51, protocol.LLKHF_UP)
	sendKey(0xA5, protocol.LLKHF_UP)
	sendKey(0xA2, protocol.LLKHF_UP)

	if want := []uint16{input.KEY_RIGHTALT, input.KEY_Q}; !reflect.DeepEqual(mock.KeyDowns, want) {
		t.Errorf("KeyDowns = %v, want %v", mock.KeyDowns, want)
	}
	if want := []uint16{input.KEY_Q, input.KEY_RIGHTALT}; !reflect.DeepEqual(mock.KeyUps, want) {
		t.Errorf("KeyUps = %v, want %v", mock.KeyUps, want)
	}
}

func TestHandleKeyboardCtrlShortcutStillWorks(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, Keyboard: mock}
	sendKey := func(vk, flags int32) {
		pkt := &protocol.Packet{Type: protocol.Keyboard}
		pkt.Keyboard.WVk = vk
		pkt.Keyboard.DwFlags = flags
		h.HandlePacket(pkt)
	}

	sendKey(0xA2, 0)
	sendKey(0x41, 0)
	sendKey(0x41, protocol.LLKHF_UP)
	sendKey(0xA2, protocol.LLKHF_UP)

	if want := []uint16{input.KEY_LEFTCTRL, input.KEY_A}; !reflect.DeepEqual(mock.KeyDowns, want) {
		t.Errorf("KeyDowns = %v, want %v", mock.KeyDowns, want)
	}
	if want := []uint16{input.KEY_A, input.KEY_LEFTCTRL}; !reflect.DeepEqual(mock.KeyUps, want) {
		t.Errorf("KeyUps = %v, want %v", mock.KeyUps, want)
	}
}

func TestHandleKeyboardPendingCtrlFlushesBeforeMouse(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, Keyboard: mock}

	ctrl := &protocol.Packet{Type: protocol.Keyboard}
	ctrl.Keyboard.WVk = 0xA2
	h.HandlePacket(ctrl)

	mouse := &protocol.Packet{Type: protocol.Mouse}
	mouse.Mouse.DwFlags = protocol.WM_LBUTTONDOWN
	h.HandlePacket(mouse)

	if want := []uint16{input.KEY_LEFTCTRL}; !reflect.DeepEqual(mock.KeyDowns, want) {
		t.Errorf("KeyDowns = %v, want %v", mock.KeyDowns, want)
	}
	if len(mock.ButtonDowns) != 1 || mock.ButtonDowns[0] != input.BTN_LEFT {
		t.Errorf("ButtonDowns = %v, want [%d]", mock.ButtonDowns, input.BTN_LEFT)
	}
}

func TestHandleKeyboardPendingCtrlFlushesBeforeKeyUp(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, Keyboard: mock}

	ctrl := &protocol.Packet{Type: protocol.Keyboard}
	ctrl.Keyboard.WVk = 0xA2
	h.HandlePacket(ctrl)

	aUp := &protocol.Packet{Type: protocol.Keyboard}
	aUp.Keyboard.WVk = 0x41
	aUp.Keyboard.DwFlags = protocol.LLKHF_UP
	h.HandlePacket(aUp)

	if want := []uint16{input.KEY_LEFTCTRL}; !reflect.DeepEqual(mock.KeyDowns, want) {
		t.Errorf("KeyDowns = %v, want %v", mock.KeyDowns, want)
	}
	if want := []uint16{input.KEY_A}; !reflect.DeepEqual(mock.KeyUps, want) {
		t.Errorf("KeyUps = %v, want %v", mock.KeyUps, want)
	}
}

func TestHandleMouseWheel(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, Keyboard: mock}

	pkt := &protocol.Packet{Type: protocol.Mouse}
	pkt.Mouse.DwFlags = protocol.WM_MOUSEWHEEL
	pkt.Mouse.WheelDelta = 120

	h.HandlePacket(pkt)
	if len(mock.Wheels) != 1 || mock.Wheels[0] != 1 {
		t.Errorf("expected wheel=1, got %v", mock.Wheels)
	}
}

func TestHandleRightButton(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, Keyboard: mock}

	pkt := &protocol.Packet{Type: protocol.Mouse}
	pkt.Mouse.DwFlags = protocol.WM_RBUTTONDOWN
	h.HandlePacket(pkt)
	if len(mock.ButtonDowns) != 1 || mock.ButtonDowns[0] != input.BTN_RIGHT {
		t.Errorf("expected BTN_RIGHT down, got %v", mock.ButtonDowns)
	}
}

func TestHandleMiddleButton(t *testing.T) {
	mock := &MockInputDevice{}
	h := &Handler{Mouse: mock, Keyboard: mock}

	pkt := &protocol.Packet{Type: protocol.Mouse}
	pkt.Mouse.DwFlags = protocol.WM_MBUTTONDOWN
	h.HandlePacket(pkt)
	if len(mock.ButtonDowns) != 1 || mock.ButtonDowns[0] != input.BTN_MIDDLE {
		t.Errorf("expected BTN_MIDDLE down, got %v", mock.ButtonDowns)
	}
}
