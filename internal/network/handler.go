// internal/network/handler.go
package network

import (
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/lucky-verma/mwb-linux/internal/input"
	"github.com/lucky-verma/mwb-linux/internal/protocol"
)

// MouseDevice is the interface for mouse injection.
type MouseDevice interface {
	MoveTo(x, y int32) error
	ButtonDown(button uint16) error
	ButtonUp(button uint16) error
	Wheel(delta int32) error
	HWheel(delta int32) error
}

// KeyboardDevice is the interface for keyboard injection.
type KeyboardDevice interface {
	KeyDown(code uint16) error
	KeyUp(code uint16) error
}

// ClipboardHandler handles clipboard packets.
type ClipboardHandler interface {
	HandlePacket(pkt *protocol.Packet)
}

// Handler processes incoming MWB packets and injects input events.
type Handler struct {
	Mouse     MouseDevice
	Keyboard  KeyboardDevice
	Clipboard ClipboardHandler // optional clipboard handler
	// OnBecameActive is called for either accepted activation packet. MWB can
	// return the cursor with MachineSwitched or NextMachine depending on screen
	// topology and connection direction; clipboard activation needs both.
	OnBecameActive func()
	OnActivated    func() // called when remote sends MachineSwitched
	// ShouldActivate optionally rejects MachineSwitched packets from the wrong edge.
	ShouldActivate func() bool
	OnReclaimed    func() // called when server sends NextMachine from the shared edge
	// ShouldReclaim optionally rejects NextMachine packets from the wrong edge.
	ShouldReclaim func(requestX, requestY, targetID int32) bool
	ActivatedAt   *time.Time // when cursor last arrived — skip mouse injection briefly

	// InboundMultiplier scales Windows->Linux cursor movement. 1.0 = mirror
	// Windows 1:1 (the default). Inbound is absolute, so this applies a constant
	// gain to per-packet deltas rather than a true acceleration curve.
	InboundMultiplier float64
	// KeyboardLayout selects the inbound Windows VK -> Linux evdev mapping.
	KeyboardLayout  string
	pendingCtrl     bool
	pendingCtrlCode uint16
	suppressCtrlUp  bool
	heldKeys        map[uint16]struct{}
	heldButtons     map[uint16]struct{}
	// inbound cursor tracking (single-goroutine receive loop, no lock needed)
	inX, inY         int32 // current injected absolute position (0-65535)
	lastInX, lastInY int32 // last absolute position reported by the remote
	inSeeded         bool  // false until the first inbound move seeds the tracker
}

// HandlePacket dispatches a packet to the appropriate handler.
func (h *Handler) HandlePacket(pkt *protocol.Packet) {
	if pkt.Type != protocol.Keyboard && pkt.Type != protocol.HideMouse {
		if err := h.flushPendingCtrl(); err != nil {
			slog.Error("keyboard input error", "err", err)
		}
	}
	switch pkt.Type {
	case protocol.Mouse:
		h.handleMouse(pkt)
	case protocol.Keyboard:
		h.handleKeyboard(pkt)
	case protocol.MachineSwitched:
		if h.ShouldActivate != nil && !h.ShouldActivate() {
			slog.Debug("MachineSwitched ignored — remote cursor is not on our shared edge", "src", pkt.Src)
			return
		}
		slog.Info("MachineSwitched: cursor switched to us", "src", pkt.Src)
		now := time.Now()
		h.ActivatedAt = &now
		h.inSeeded = false // reseed inbound tracker so the entry move snaps, not scales
		if h.OnBecameActive != nil {
			h.OnBecameActive()
		}
		if h.OnActivated != nil {
			h.OnActivated()
		}
	case protocol.HideMouse:
		slog.Debug("HideMouse received — cursor leaving us", "src", pkt.Src)
		if err := h.ResetInput(); err != nil {
			slog.Error("release input on cursor departure", "err", err)
		}
	case protocol.NextMachine:
		if h.ShouldReclaim != nil && !h.ShouldReclaim(pkt.Mouse.X, pkt.Mouse.Y, pkt.Mouse.WheelDelta) {
			slog.Debug("NextMachine ignored — requested landing point is not on our shared edge",
				"targetID", pkt.Mouse.WheelDelta, "requestX", pkt.Mouse.X, "requestY", pkt.Mouse.Y)
			return
		}
		slog.Info("NextMachine accepted — server wants us to take cursor back",
			"src", pkt.Src, "des", pkt.Des, "targetID", pkt.Mouse.WheelDelta,
			"requestX", pkt.Mouse.X, "requestY", pkt.Mouse.Y)
		// Server's cursor hit the edge shared with us — reclaim local control.
		if h.OnBecameActive != nil {
			h.OnBecameActive()
		}
		if h.OnReclaimed != nil {
			h.OnReclaimed()
		}
	case protocol.ClipboardText, protocol.ClipboardImage, protocol.ClipboardDataEnd,
		protocol.Clipboard, protocol.ClipboardAsk, protocol.ClipboardPush:
		if h.Clipboard != nil {
			h.Clipboard.HandlePacket(pkt)
		}
	case protocol.Hello, protocol.Awake, protocol.HandshakeAck:
		// expected control packets — ignore silently
	default:
		slog.Debug("unhandled packet type", "type", pkt.Type)
	}
}

func (h *Handler) handleMouse(pkt *protocol.Packet) {
	md := pkt.Mouse
	var err error
	switch int(md.DwFlags) {
	case protocol.WM_MOUSEMOVE:
		err = h.moveInbound(md.X, md.Y)
	case protocol.WM_LBUTTONDOWN:
		if err = h.moveInbound(md.X, md.Y); err == nil {
			err = h.buttonDown(input.BTN_LEFT)
		}
	case protocol.WM_LBUTTONUP:
		if err = h.moveInbound(md.X, md.Y); err == nil {
			err = h.buttonUp(input.BTN_LEFT)
		}
	case protocol.WM_RBUTTONDOWN:
		if err = h.moveInbound(md.X, md.Y); err == nil {
			err = h.buttonDown(input.BTN_RIGHT)
		}
	case protocol.WM_RBUTTONUP:
		if err = h.moveInbound(md.X, md.Y); err == nil {
			err = h.buttonUp(input.BTN_RIGHT)
		}
	case protocol.WM_MBUTTONDOWN:
		if err = h.moveInbound(md.X, md.Y); err == nil {
			err = h.buttonDown(input.BTN_MIDDLE)
		}
	case protocol.WM_MBUTTONUP:
		if err = h.moveInbound(md.X, md.Y); err == nil {
			err = h.buttonUp(input.BTN_MIDDLE)
		}
	case protocol.WM_XBUTTONDOWN:
		if err = h.moveInbound(md.X, md.Y); err == nil {
			// WheelDelta holds which X-button: 1=XBUTTON1 (BTN_SIDE), 2=XBUTTON2 (BTN_EXTRA)
			btn := uint16(input.BTN_SIDE)
			if md.WheelDelta == 2 {
				btn = input.BTN_EXTRA
			}
			err = h.buttonDown(btn)
		}
	case protocol.WM_XBUTTONUP:
		if err = h.moveInbound(md.X, md.Y); err == nil {
			btn := uint16(input.BTN_SIDE)
			if md.WheelDelta == 2 {
				btn = input.BTN_EXTRA
			}
			err = h.buttonUp(btn)
		}
	case protocol.WM_MOUSEWHEEL:
		delta := md.WheelDelta / 120
		if delta == 0 && md.WheelDelta > 0 {
			delta = 1
		} else if delta == 0 && md.WheelDelta < 0 {
			delta = -1
		}
		err = h.Mouse.Wheel(delta)
	case protocol.WM_MOUSEHWHEEL:
		delta := md.WheelDelta / 120
		if delta == 0 && md.WheelDelta > 0 {
			delta = 1
		} else if delta == 0 && md.WheelDelta < 0 {
			delta = -1
		}
		err = h.Mouse.HWheel(delta)
	default:
		slog.Debug("unhandled mouse event", "flags", md.DwFlags)
		return
	}
	if err != nil {
		slog.Error("mouse input error", "err", err)
	}
}

// inboundJumpThreshold (in 0-65535 space) separates ordinary per-packet motion
// from a teleport (e.g. the cursor entering from a screen edge). A jump is
// snapped to the reported position rather than scaled, so switch-in never sends
// the cursor flying.
const inboundJumpThreshold = 4096

// moveInbound injects an inbound (Windows->Linux) absolute cursor update,
// applying InboundMultiplier as a constant gain. With multiplier 1.0 it tracks
// the remote position exactly (identical to a 1:1 mirror).
func (h *Handler) moveInbound(mdX, mdY int32) error {
	mult := h.InboundMultiplier
	if mult <= 0 {
		mult = 1.0
	}
	jump := !h.inSeeded ||
		abs32(mdX-h.lastInX) > inboundJumpThreshold ||
		abs32(mdY-h.lastInY) > inboundJumpThreshold
	if jump || mult == 1.0 {
		// Snap to the reported position: on a teleport, or when no gain is asked
		// for (keeps absolute mirroring exact and drift-free at multiplier 1.0).
		h.inX, h.inY = mdX, mdY
	} else {
		h.inX = clamp65535(h.inX + int32(float64(mdX-h.lastInX)*mult))
		h.inY = clamp65535(h.inY + int32(float64(mdY-h.lastInY)*mult))
	}
	h.lastInX, h.lastInY = mdX, mdY
	h.inSeeded = true
	return h.Mouse.MoveTo(h.inX, h.inY)
}

func abs32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

func clamp65535(v int32) int32 {
	if v < 0 {
		return 0
	}
	if v > 65535 {
		return 65535
	}
	return v
}

func (h *Handler) handleKeyboard(pkt *protocol.Packet) {
	kd := pkt.Keyboard
	slog.Debug("keyboard packet", "vk", kd.WVk, "flags", kd.DwFlags, "layout", h.KeyboardLayout)
	keyCode, ok := h.keyCodeForPacket(kd)
	if !ok {
		slog.Debug("unknown VK code", "vk", kd.WVk, "keyboardLayout", h.KeyboardLayout)
		return
	}
	isUp := (kd.DwFlags & protocol.LLKHF_UP) != 0
	if h.handlePendingCtrl(kd.WVk, kd.DwFlags, keyCode, isUp) {
		return
	}
	if err := h.flushPendingCtrl(); err != nil {
		slog.Error("keyboard input error", "err", err)
		return
	}
	var err error
	if isUp {
		err = h.keyUp(keyCode)
	} else {
		err = h.keyDown(keyCode)
	}
	if err != nil {
		slog.Error("keyboard input error", "err", err)
	}
}

func (h *Handler) flushPendingCtrl() error {
	if !h.pendingCtrl {
		return nil
	}
	h.pendingCtrl = false
	return h.keyDown(h.pendingCtrlCode)
}

func (h *Handler) keyDown(code uint16) error {
	if h.heldKeys == nil {
		h.heldKeys = make(map[uint16]struct{})
	}
	// A failed SYN_REPORT can leave the preceding key event applied.
	h.heldKeys[code] = struct{}{}
	return h.Keyboard.KeyDown(code)
}

func (h *Handler) keyUp(code uint16) error {
	if err := h.Keyboard.KeyUp(code); err != nil {
		return err
	}
	delete(h.heldKeys, code)
	return nil
}

func (h *Handler) buttonDown(button uint16) error {
	if h.heldButtons == nil {
		h.heldButtons = make(map[uint16]struct{})
	}
	h.heldButtons[button] = struct{}{}
	return h.Mouse.ButtonDown(button)
}

func (h *Handler) buttonUp(button uint16) error {
	if err := h.Mouse.ButtonUp(button); err != nil {
		return err
	}
	delete(h.heldButtons, button)
	return nil
}

// ResetInput releases injected input and discards connection-scoped state.
// Like HandlePacket, it must only be called by the receive-loop goroutine.
// Failed releases remain tracked so a later reset can retry them.
func (h *Handler) ResetInput() error {
	h.pendingCtrl = false
	h.pendingCtrlCode = 0
	h.suppressCtrlUp = false
	h.ActivatedAt = nil
	h.inSeeded = false

	var err error
	for code := range h.heldKeys {
		if releaseErr := h.keyUp(code); releaseErr != nil {
			err = errors.Join(err, fmt.Errorf("release key %d: %w", code, releaseErr))
		}
	}
	for button := range h.heldButtons {
		if releaseErr := h.buttonUp(button); releaseErr != nil {
			err = errors.Join(err, fmt.Errorf("release button %d: %w", button, releaseErr))
		}
	}
	return err
}

func (h *Handler) keyCodeForPacket(kd protocol.KeyboardData) (uint16, bool) {
	switch kd.WVk {
	case 0x10:
		return input.KEY_LEFTSHIFT, true
	case 0x11:
		if kd.DwFlags&protocol.LLKHF_EXTENDED != 0 {
			return input.KEY_RIGHTCTRL, true
		}
		return input.KEY_LEFTCTRL, true
	case 0x12:
		if kd.DwFlags&protocol.LLKHF_EXTENDED != 0 {
			return input.KEY_RIGHTALT, true
		}
		return input.KEY_LEFTALT, true
	default:
		return input.VKToKeyCodeForLayout(kd.WVk, h.KeyboardLayout)
	}
}

func (h *Handler) handlePendingCtrl(vk, flags int32, keyCode uint16, isUp bool) bool {
	if isCtrlVK(vk) {
		if isUp {
			if h.pendingCtrl {
				h.pendingCtrl = false
				if err := h.keyDown(keyCode); err != nil {
					slog.Error("keyboard input error", "err", err)
					return true
				}
				if err := h.keyUp(keyCode); err != nil {
					slog.Error("keyboard input error", "err", err)
				}
				return true
			}
			if h.suppressCtrlUp {
				h.suppressCtrlUp = false
				return true
			}
			return false
		}
		h.pendingCtrl = true
		h.pendingCtrlCode = keyCode
		return true
	}
	if !isUp && isRightAltVK(vk, flags) && h.pendingCtrl {
		h.pendingCtrl = false
		h.suppressCtrlUp = true
	}
	return false
}

func isCtrlVK(vk int32) bool {
	return vk == 0x11 || vk == 0xA2 || vk == 0xA3
}

func isRightAltVK(vk, flags int32) bool {
	return vk == 0xA5 || (vk == 0x12 && flags&protocol.LLKHF_EXTENDED != 0)
}
