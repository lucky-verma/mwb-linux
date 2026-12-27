//go:build linux

// Package capture monitors the cursor position and evdev input events,
// forwarding them as MWB protocol packets when the cursor crosses a screen edge.
package capture

import (
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lucky-verma/mwb-linux/internal/input"
	"github.com/lucky-verma/mwb-linux/internal/network"
	"github.com/lucky-verma/mwb-linux/internal/protocol"
)

const (
	evKey = 0x01
	evRel = 0x02

	relX     = 0x00
	relY     = 0x01
	relWheel = 0x08

	inputEventSize = 24

	// Default remote screen dimensions — auto-detected from incoming packets
	defaultRemoteWidth  = 1920
	defaultRemoteHeight = 1080

	// Default scaling applied to raw evdev deltas. Approximates libinput's flat
	// profile (speed 0.766 → ~1.766, rounded to 2). Overridable via config.
	defaultAccelMultiplier = 2.0

	// NextMachine landing requests use MWB's 0-65535 absolute coordinate space.
	// A legitimate reclaim must land on the local edge that is physically shared
	// with the remote. The margin is intentionally broad enough for MWB's tiny
	// 2px jump plus rounding, but narrow enough to reject the opposite far edge.
	reclaimEdgeMargin = 8192

	// Land 50 pixels inside the local screen and 8% inside the remote desktop.
	entryClearance      = 50
	remoteEntryFraction = 5243
	rearmDistance       = 20
	remoteReturnMargin  = 32

	// Once our own pointer has been still this long, an arrival must come from
	// the remote machine's own mouse, not from us pushing into its far edge.
	remoteMotionIdle = 500 * time.Millisecond

	// Neither machine follows the mouse while devices are being switched, so
	// anything longer than this is felt as a stall at the screen edge.
	slowIsolation = 100 * time.Millisecond
)

type inputEvent struct {
	Sec   int64
	Usec  int64
	Type  uint16
	Code  uint16
	Value int32
}

// ScreenInfo is the position and size of a screen on the X11 desktop.
type ScreenInfo struct {
	X      int32
	Y      int32
	Width  int32
	Height int32
}

// Capturer monitors input and forwards events to the remote MWB host.
type Capturer struct {
	conn           *network.Conn
	screen         ScreenInfo
	active         bool   // true = cursor is on this machine
	edgeSide       string // "left" or "right"
	mu             sync.Mutex
	grabMu         sync.Mutex                 // serializes isolation changes; never held with mu
	setGrabFn      func(*os.File, bool) error // test seam; nil uses the real ioctl
	findDevicesFn  func() ([]string, error)   // test seam; nil scans /dev/input
	pointer        pointerPositioner          // one persistent X11 connection for edge polling
	native         nativeCapture              // non-nil for compositor-mediated Wayland capture
	backendName    string                     // auto, x11, or portal
	stopCh         chan struct{}
	wg             sync.WaitGroup            // tracks all goroutines for clean Stop()
	devices        map[string]*trackedDevice // open /dev/input/event* fds, keyed by path
	stopped        bool                      // set by Stop(); blocks new goroutines racing wg.Wait
	lastSwitch     time.Time                 // debounce outgoing switches
	switchSent     time.Time                 // when we last sent switch packets
	lastActivated  time.Time                 // when cursor last arrived on this machine
	lastMotion     time.Time                 // when our own pointer last moved the remote cursor
	remoteX        int32                     // virtual cursor position on remote (pixels)
	remoteY        int32                     // virtual cursor position on remote (pixels)
	remoteW        int32                     // detected remote screen width
	remoteH        int32                     // detected remote screen height
	keyboardLayout string                    // canonical layout for the outbound evdev -> VK mapping (host role)
	accelMult      float64                   // scaling applied to raw evdev deltas (config: accel_multiplier)
	edgeY          int32                     // Y position where cursor left local screen
	canSwitch      bool                      // true once cursor has been away from edge since activation
	canReturn      bool                      // true once cursor has moved away from the remote return edge
	hotkeyCtrl     bool                      // tracks Ctrl key state for hotkey detection
	hotkeyAlt      bool                      // tracks Alt key state for hotkey detection
	// OnActivated runs whenever this capturer transitions from remote control
	// back to local ownership, including its own virtual-edge return path.
	OnActivated func()
}

// trackedDevice is one open /dev/input/event* node.
type trackedDevice struct {
	file    *os.File
	grab    bool // keyboard or pointer: suppress it while the cursor is remote
	grabbed bool // whether the exclusive grab is currently held
}

// New creates a new input capturer.
// Nothing needs releasing here: grabs are owned by the previous Capturer's file
// descriptors, and the kernel dropped them when those descriptors closed.
func New(conn *network.Conn, screen ScreenInfo, edgeSide string) *Capturer {
	return &Capturer{
		conn:      conn,
		screen:    screen,
		active:    true,
		edgeSide:  edgeSide,
		stopCh:    make(chan struct{}),
		remoteW:   defaultRemoteWidth,
		remoteH:   defaultRemoteHeight,
		accelMult: defaultAccelMultiplier,
		// canSwitch stays false until the pointer has been away from the edge: on
		// a reconnect it can still rest where it left for the remote.
		backendName: "auto",
	}
}

// SetCaptureBackend selects automatic, X11, or portal capture. Configuration
// validation rejects other values before a Capturer is created.
func (c *Capturer) SetCaptureBackend(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if name == "" {
		name = "auto"
	}
	c.backendName = name
}

// SetKeyboardLayout selects the layout profile used to translate captured
// evdev keycodes into Windows VK codes for the remote machine. The caller
// passes the resolved canonical layout (see input.ResolveKeyboardLayout);
// empty falls back to the base US mapping.
func (c *Capturer) SetKeyboardLayout(layout string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.keyboardLayout = layout
}

// SetActive sets whether this machine currently owns the cursor.
func (c *Capturer) SetActive(active bool) {
	c.mu.Lock()
	if c.active != active {
		slog.Info("cursor ownership changed", "active", active)
	}
	wasActive := c.active
	c.active = active
	shouldEnable := active && !wasActive
	onActivated := c.OnActivated
	if shouldEnable {
		c.switchSent = time.Time{}
		c.lastActivated = time.Now()
		c.canSwitch = false // must move away from local edge before next outbound switch
		c.canReturn = false // must move away from remote edge before next return switch
	}
	c.mu.Unlock()
	// applyIsolation acquires c.mu internally — must be called after unlock.
	// Calling it under the lock caused a deadlock that froze all goroutines.
	if shouldEnable {
		c.recenter()
		c.applyIsolation()
		if onActivated != nil {
			onActivated()
		}
	}
}

// IsActive returns true if cursor is on this machine.
func (c *Capturer) IsActive() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active
}

// SafeEntryPosition returns a cursor position inside from the switch edge,
// safe to move to after MachineSwitched without immediately re-triggering the edge.
func (c *Capturer) SafeEntryPosition() (x, y int32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	y = c.screen.Height / 2
	if c.remoteH > 0 {
		y = max(0, min(c.screen.Height-1, int32(int64(c.remoteY)*int64(c.screen.Height)/int64(c.remoteH))))
	}
	inset := entryInset(c.screen.Width)
	switch c.edgeSide {
	case "left":
		x = c.screen.X + inset
	case "right":
		x = c.screen.X + c.screen.Width - inset
	default:
		x = c.screen.X + c.screen.Width/2
	}
	return x, c.screen.Y + y
}

// recenter runs before releasing grabbed input on every local return path.
func (c *Capturer) recenter() {
	x, y := c.SafeEntryPosition()
	if err := c.Reenter(x, y); err != nil {
		slog.Warn("could not recenter cursor before releasing input", "err", err)
	}
}

// entryInset bounds the shared edge clearance for narrow screens.
func entryInset(width int32) int32 {
	return max(1, min(int32(entryClearance), (width-1)/2))
}

func remoteEntryInset(width int32) int32 {
	return max(1, int32((int64(width)*remoteEntryFraction+32767)/65535))
}

// remoteEntryLocked keeps the initial wire landing and virtual cursor aligned.
func (c *Capturer) remoteEntryLocked() (pixel, wire int32) {
	pixel = remoteEntryInset(c.remoteW)
	if c.edgeSide == "left" {
		pixel = c.remoteW - pixel
	}
	wire = int32(int64(pixel) * 65535 / int64(c.remoteW))
	return
}

// AcceptsReclaim reports whether a remote NextMachine request is returning
// through the edge this Linux screen actually shares with the remote machine.
func (c *Capturer) AcceptsReclaim(requestX int32) bool {
	c.mu.Lock()
	edgeSide := c.edgeSide
	c.mu.Unlock()

	switch edgeSide {
	case "left":
		return requestX <= reclaimEdgeMargin
	case "right":
		return requestX >= 65535-reclaimEdgeMargin
	default:
		return true
	}
}

// AcceptsActivation reports whether a MachineSwitched notification is
// compatible with the edge this Linux screen shares with the remote. Windows can
// emit MachineSwitched from the remote machine's far edge if its matrix wraps or
// is rotated; that must not bring local control back.
//
// The tracked position only describes our own pointer. If that pointer is idle,
// the remote machine's own mouse made the crossing, so the position is
// irrelevant: PowerToys sends MachineSwitched once, and rejecting it would leave
// this cursor captured and invisible until the local mouse is moved back.
func (c *Capturer) AcceptsActivation() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.active {
		return true
	}

	remoteW := c.remoteW
	if remoteW <= 0 {
		remoteW = defaultRemoteWidth
	}

	if !c.lastMotion.IsZero() && time.Since(c.lastMotion) >= remoteMotionIdle {
		return true
	}

	// A smaller landing must not fall inside the accepted return margin.
	margin := min(int32(remoteReturnMargin), remoteEntryInset(remoteW)/2)
	switch c.edgeSide {
	case "left":
		return c.remoteX >= remoteW-margin
	case "right":
		return c.remoteX <= margin
	default:
		return true
	}
}

// UpdateRemoteScreen detects remote screen dimensions from incoming Mouse packets.
// Called by the handler when we receive absolute mouse coordinates from the server.
func (c *Capturer) UpdateRemoteScreen(absX, absY int32) {
	// MWB absolute coords are 0-65535. We can't directly detect resolution from them.
	// But we can detect it from the Matrix/HeartbeatEx packets or config.
	// For now, this is a placeholder — resolution comes from config or is auto-detected.
}

// SetRemoteScreen sets the remote screen dimensions.
func (c *Capturer) SetRemoteScreen(w, h int32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if w > 0 && h > 0 && (w != c.remoteW || h != c.remoteH) {
		c.remoteW = w
		c.remoteH = h
		slog.Info("remote screen dimensions updated", "width", w, "height", h)
	}
}

// SetAccelMultiplier sets the scaling applied to raw evdev deltas before they
// move the remote cursor. Non-positive values are ignored so the default is
// never clobbered by an unset/invalid config value.
func (c *Capturer) SetAccelMultiplier(m float64) {
	if m <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.accelMult = m
	slog.Info("cursor acceleration multiplier set", "accel_multiplier", m)
}

// Reenter places the local pointer safely inside the shared edge. The portal
// backend releases compositor capture at this position; X11 uses its existing
// connection to move the pointer.
func (c *Capturer) Reenter(x, y int32) error {
	c.mu.Lock()
	native := c.native
	pointer := c.pointer
	c.mu.Unlock()
	if native != nil {
		return native.Reenter(x, y)
	}
	if pointer != nil {
		return pointer.MoveTo(x, y)
	}
	return fmt.Errorf("cursor backend unavailable")
}

// Stop signals the capturer to stop and waits for all goroutines to exit.
//
// Closing the device descriptors is what restores local input: the kernel drops
// every EVIOCGRAB held on a descriptor as it closes. There is deliberately no
// separate release step here, because a release step is something that can be
// skipped — which is exactly how the previous xinput-based teardown could leave
// the machine with no mouse and no keyboard.
func (c *Capturer) Stop() {
	close(c.stopCh)
	if c.native != nil {
		if err := c.native.Close(); err != nil {
			slog.Warn("close native capture backend", "backend", c.native.Name(), "err", err)
		}
	}
	// Close all device fds to unblock any goroutines stuck in f.Read().
	// Without this, monitorDevice goroutines block indefinitely and accumulate
	// across reconnect cycles (35 devices × N reconnects = goroutine storm).
	c.mu.Lock()
	c.stopped = true
	for _, d := range c.devices {
		_ = d.file.Close()
	}
	c.devices = nil
	c.mu.Unlock()
	if c.pointer != nil {
		c.pointer.Close()
	}
	c.wg.Wait()
}

// Run starts edge detection polling and evdev monitoring.
// Validates all preconditions before starting any goroutines.
func (c *Capturer) Run() error {
	c.mu.Lock()
	backendName := c.backendName
	c.mu.Unlock()
	usePortal := backendName == "portal" || (backendName == "auto" && portalBackendAvailable() && waylandSessionActive())
	if usePortal {
		native, err := portalCaptureFactory(c)
		if err == nil {
			c.mu.Lock()
			c.native = native
			c.screen = native.Screen()
			c.mu.Unlock()
			if err := native.Start(); err != nil {
				c.mu.Lock()
				c.native = nil
				c.mu.Unlock()
				_ = native.Close()
				return fmt.Errorf("start portal capture: %w", err)
			}
			slog.Info("capture backend selected", "backend", native.Name(), "width", native.Screen().Width, "height", native.Screen().Height)
			return nil
		}
		// Preserve the existing X11 path only when the portal is absent. A denied
		// or broken portal setup is surfaced instead of silently bypassed.
		if backendName == "auto" && errors.Is(err, errPortalCaptureUnavailable) {
			slog.Warn("native Wayland capture is unavailable; keeping the X11 capture path", "err", err)
			return c.runX11()
		}
		return fmt.Errorf("start portal capture: %w", err)
	}

	return c.runX11()
}

func (c *Capturer) runX11() error {
	discover := c.findDevicesFn
	if discover == nil {
		discover = findInputDevices
	}
	devices, err := discover()
	if err != nil {
		return fmt.Errorf("find input devices: %w", err)
	}
	if c.pointer == nil {
		c.pointer, err = newX11Pointer(getDisplay())
		if err != nil {
			return fmt.Errorf("connect to X11 for cursor position: %w", err)
		}
	}
	slog.Info("found input devices", "count", len(devices))

	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		c.pollCursorEdge()
	}()
	for _, d := range devices {
		c.addDevice(d)
	}
	c.mu.Lock()
	targets := 0
	for _, d := range c.devices {
		if d.grab {
			targets++
		}
	}
	c.mu.Unlock()
	slog.Info("classified input devices", "tracked", len(devices), "keyboards_and_pointers", targets)
	slog.Info("capture backend selected", "backend", "x11")
	return nil
}

// addDevice opens, classifies and starts monitoring one device node. Devices
// that cannot be opened are skipped: /dev/input entries appear before udev has
// applied permissions, and a node can vanish between listing and opening.
func (c *Capturer) addDevice(path string) {
	c.mu.Lock()
	_, known := c.devices[path]
	stopped := c.stopped
	c.mu.Unlock()
	if known || stopped {
		return
	}

	// O_NONBLOCK is what makes Stop() able to finish. Opened blocking, the fd is
	// not registered with Go's poller, a parked read(2) is not interrupted by
	// Close(), and monitorDevice only returns once that device happens to emit
	// an event — which silent nodes (power buttons, audio-jack detect) never do.
	// Stop() then waits forever in wg.Wait(). Non-blocking fds go through the
	// poller, where Close() evicts pending reads, with no added input latency.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	grabbable := isGrabTarget(f)

	c.mu.Lock()
	// Re-check under the lock: Stop() may have run, and a concurrent refresh
	// may have added this same path.
	if c.stopped {
		c.mu.Unlock()
		_ = f.Close()
		return
	}
	if _, dup := c.devices[path]; dup {
		c.mu.Unlock()
		_ = f.Close()
		return
	}
	if c.devices == nil {
		c.devices = make(map[string]*trackedDevice)
	}
	c.devices[path] = &trackedDevice{file: f, grab: grabbable}
	// wg.Add must happen under the same lock that guards c.stopped, otherwise
	// it can race an in-progress wg.Wait() in Stop().
	c.wg.Add(1)
	c.mu.Unlock()

	go func() {
		defer c.wg.Done()
		c.monitorDevice(f)
	}()
}

// refreshDevices brings the tracked set in line with what is actually present
// in /dev/input.
//
// Input devices come and go while mwb runs: wireless receivers re-enumerate on
// wake, hubs re-attach, users plug in a second mouse mid-session. A set captured
// once at startup goes stale, and an untracked device is neither forwarded nor
// grabbed — its motion would leak straight to the local display while the cursor
// is on the remote machine.
func (c *Capturer) refreshDevices() {
	discover := c.findDevicesFn
	if discover == nil {
		discover = findInputDevices
	}
	paths, err := discover()
	if err != nil {
		slog.Warn("rescan input devices", "err", err)
		return
	}
	live := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		live[p] = struct{}{}
	}

	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	var gone []*os.File
	for path, d := range c.devices {
		if _, ok := live[path]; !ok {
			gone = append(gone, d.file)
			delete(c.devices, path)
		}
	}
	c.mu.Unlock()

	// Closing releases any grab the kernel still holds on the vanished node and
	// unblocks its monitorDevice goroutine.
	for _, f := range gone {
		_ = f.Close()
	}
	for _, p := range paths {
		c.addDevice(p)
	}
}

// edgeDistance is how far x is from the side shared with the remote, in pixels.
func (c *Capturer) edgeDistance(x int32) int32 {
	switch c.edgeSide {
	case "left":
		return x - c.screen.X
	case "right":
		return c.screen.X + c.screen.Width - 1 - x
	default:
		return math.MaxInt32 // no such edge, so it is never reached
	}
}

// reachedEdge reports whether the pointer moved to the shared edge. It has to
// have been away from it first, which prevents loops after a return.
func (c *Capturer) reachedEdge(x int32) bool {
	distance := c.edgeDistance(x)
	c.mu.Lock()
	defer c.mu.Unlock()
	if distance > rearmDistance {
		c.canSwitch = true
	}
	return c.canSwitch && distance <= 1
}

// entryFraction converts a local height into a share of the remote's height.
func (c *Capturer) entryFraction(y int32) float64 {
	y = max(0, min(c.screen.Height-1, y-c.screen.Y))
	return float64(y) / float64(c.screen.Height)
}

// pollCursorEdge checks the actual cursor position and triggers switches.
func (c *Capturer) pollCursorEdge() {
	slog.Info("edge polling started", "edge", c.edgeSide, "screenWidth", c.screen.Width)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()

	errCount := 0
	for {
		select {
		case <-c.stopCh:
			return
		case <-ticker.C:
			if !c.IsActive() {
				continue
			}
			c.mu.Lock()
			// canSwitch gate handles loop prevention — no time-based cooldown needed
			c.mu.Unlock()
			x, y, err := c.pointer.Position()
			if err != nil {
				errCount++
				if errCount <= 3 {
					slog.Warn("cursor position query failed", "err", err, "count", errCount)
				}
				continue
			}
			if errCount > 0 {
				errCount = 0
			}

			if c.reachedEdge(x) {
				c.switchToRemote(y)
			}
		}
	}
}

// switchToRemote performs the state transition shared by X11 polling and the
// Wayland portal barrier callback. It returns false when a duplicate or stale
// edge notification was ignored.
func (c *Capturer) switchToRemote(y int32) bool {
	now := time.Now()
	c.mu.Lock()
	if !c.active || now.Sub(c.lastSwitch) < 100*time.Millisecond {
		c.mu.Unlock()
		return false
	}
	screen := c.screen
	remoteW := c.remoteW
	remoteH := c.remoteH
	edgeSide := c.edgeSide
	if screen.Height <= 0 || remoteW <= 0 || remoteH <= 0 {
		c.mu.Unlock()
		return false
	}
	c.lastSwitch = now
	c.lastMotion = now

	entryFraction := c.entryFraction(y)
	entryY := int32(entryFraction * 65535)
	pixelX, entryX := c.remoteEntryLocked()

	c.active = false
	c.switchSent = now
	c.edgeY = y
	c.remoteX = pixelX
	c.remoteY = int32(entryFraction * float64(remoteH))
	c.canReturn = false
	c.mu.Unlock()

	slog.Info("screen edge hit, switching to remote", "edge", edgeSide, "y", y)
	c.applyIsolation()

	conn := c.conn
	if conn != nil {
		c.mu.Lock()
		startSender := !c.stopped
		if startSender {
			c.wg.Add(1)
		}
		c.mu.Unlock()
		if startSender {
			go func() {
				defer c.wg.Done()
				for i := 0; i < 5; i++ {
					select {
					case <-c.stopCh:
						return
					default:
					}
					mouse := &protocol.Packet{Type: protocol.Mouse, Src: conn.MachineID, Des: conn.RemoteID}
					mouse.Mouse.X = entryX
					mouse.Mouse.Y = entryY
					mouse.Mouse.DwFlags = protocol.WM_MOUSEMOVE
					_ = conn.SendPacket(mouse)
					time.Sleep(5 * time.Millisecond)
				}
			}()
		}
	}
	return true
}

var (
	displayOnce   sync.Once
	cachedDisplay string
)

// DetectDisplay finds the active X11 display and XAUTHORITY, caches the result,
// and sets XAUTHORITY in the process environment if missing.
// Detection order: DISPLAY env var → loginctl session query → X11 socket scan → ":0".
// Safe to call from multiple goroutines; detection runs exactly once.
func DetectDisplay() string {
	return getDisplay()
}

func getDisplay() string {
	displayOnce.Do(func() {
		detect()
	})
	return cachedDisplay
}

func detect() {

	// 1. Check environment variable (explicit override)
	d := os.Getenv("DISPLAY")

	// 2. Ask loginctl for the active graphical session's display
	if d == "" {
		d = detectDisplayFromLoginctl()
	}

	// 3. Scan X11 sockets as last resort
	if d == "" {
		d = detectDisplayFromSockets()
	}

	// 4. Final fallback
	if d == "" {
		d = ":0"
	}

	cachedDisplay = d
	// Set in process environment so all child commands (xrandr, xdotool, xclip) inherit it
	if err := os.Setenv("DISPLAY", d); err != nil {
		slog.Warn("failed to set DISPLAY env", "err", err)
	}
	slog.Info("X11 display detected", "display", d)

	// Also ensure XAUTHORITY is set — xdotool/xclip need it when running as root
	detectAndSetXauthority(d)
}

// detectDisplayFromLoginctl queries loginctl for an active X11 session.
func detectDisplayFromLoginctl() string {
	out, err := exec.Command("loginctl", "list-sessions", "--no-legend").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 1 {
			continue
		}
		sid := fields[0]
		display, err := exec.Command("loginctl", "show-session", sid, "-p", "Display", "--value").Output()
		if err != nil {
			continue
		}
		d := strings.TrimSpace(string(display))
		if d != "" {
			return d
		}
	}
	return ""
}

// detectDisplayFromSockets checks /tmp/.X11-unix/ for active X server sockets.
func detectDisplayFromSockets() string {
	entries, err := os.ReadDir("/tmp/.X11-unix")
	if err != nil {
		return ""
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "X") {
			return ":" + strings.TrimPrefix(name, "X")
		}
	}
	return ""
}

// detectAndSetXauthority finds the Xauthority file for the given display
// and sets XAUTHORITY in the process environment if not already set.
func detectAndSetXauthority(display string) {
	if os.Getenv("XAUTHORITY") != "" {
		return
	}
	// Common GDM/SDDM paths for UID 1000+ users
	entries, _ := os.ReadDir("/run/user")
	for _, e := range entries {
		// Try GDM path first, then generic .Xauthority
		candidates := []string{
			fmt.Sprintf("/run/user/%s/gdm/Xauthority", e.Name()),
			fmt.Sprintf("/run/user/%s/.Xauthority", e.Name()),
		}
		for _, path := range candidates {
			if _, err := os.Stat(path); err == nil {
				if err := os.Setenv("XAUTHORITY", path); err != nil {
					slog.Warn("failed to set XAUTHORITY env", "err", err)
				} else {
					slog.Info("XAUTHORITY auto-detected", "path", path)
				}
				return
			}
		}
	}
	// Try home directory fallback
	if home := os.Getenv("HOME"); home != "" {
		path := filepath.Join(home, ".Xauthority")
		if _, err := os.Stat(path); err == nil {
			if err := os.Setenv("XAUTHORITY", path); err != nil {
				slog.Warn("failed to set XAUTHORITY env", "err", err)
			} else {
				slog.Info("XAUTHORITY auto-detected", "path", path)
			}
		}
	}
}

// applyIsolation brings the kernel grabs in line with who currently owns the
// cursor: suppressed while the cursor is on the remote machine, live while it
// is local.
//
// Both switch directions land here from different goroutines — pollCursorEdge
// for outbound switches, the network handler via SetActive for returns. The
// desired state is re-derived from c.active *inside* grabMu rather than being
// passed in by the caller. That is what stops a late release belonging to a
// finished switch-back from landing after the grab for the next switch-out and
// leaving local input live while the cursor is on the remote machine, which
// produced a window of dual-cursor movement.
func (c *Capturer) applyIsolation() {
	c.grabMu.Lock()
	defer c.grabMu.Unlock()

	c.mu.Lock()
	native, suppress := c.native != nil, !c.active
	c.mu.Unlock()
	if native {
		return // The compositor owns input isolation during portal capture.
	}
	if suppress {
		// A device plugged in while the cursor was away still has to be grabbed.
		c.refreshDevices()
	}

	start := time.Now()
	changed, total := c.setIsolation(suppress)
	took := time.Since(start)
	if changed == 0 {
		return // already in the desired state
	}
	verb := "released"
	if suppress {
		verb = "grabbed"
	}
	slog.Info(verb+" local input devices", "count", changed, "of", total, "took", took.Round(time.Millisecond))
	if took > slowIsolation {
		slog.Warn("switching input devices was slow; the mouse is frozen meanwhile", "took", took.Round(time.Millisecond))
	}
}

// setIsolation grabs or releases only the devices not already in that state and
// reports how many changed out of how many were eligible.
//
// Skipping devices already in the target state matters: re-grabbing a device
// this process already holds returns EBUSY, which would otherwise be logged as
// a failure and undercount the result.
func (c *Capturer) setIsolation(grab bool) (changed, total int) {
	c.mu.Lock()
	var pending []*trackedDevice
	for _, d := range c.devices {
		if !d.grab {
			continue
		}
		total++
		if d.grabbed != grab {
			pending = append(pending, d)
		}
	}
	c.mu.Unlock()

	apply := c.setGrabFn
	if apply == nil {
		apply = defaultSetGrab
	}
	// Each device gets its own goroutine because releasing a grab blocks in the
	// kernel for about 20 ms. One after another, a desktop with 14 keyboard and
	// pointer nodes left the mouse frozen for 300 ms on every return.
	var wg sync.WaitGroup
	for _, d := range pending {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := apply(d.file, grab); err != nil {
				slog.Warn("set input isolation", "device", d.file.Name(), "grab", grab, "err", err)
				return
			}
			c.mu.Lock()
			d.grabbed = grab
			changed++
			c.mu.Unlock()
		}()
	}
	wg.Wait()
	return changed, total
}

func findInputDevices() ([]string, error) {
	entries, err := os.ReadDir("/dev/input")
	if err != nil {
		return nil, err
	}
	var devices []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "event") {
			devices = append(devices, filepath.Join("/dev/input", e.Name()))
		}
	}
	return devices, nil
}

func (c *Capturer) monitorDevice(f *os.File) {
	defer f.Close() //nolint:errcheck
	slog.Debug("monitoring device", "path", f.Name())
	buf := make([]byte, inputEventSize*32)
	for {
		select {
		case <-c.stopCh:
			return
		default:
		}

		n, err := f.Read(buf)
		if err != nil {
			return
		}

		for off := 0; off+inputEventSize <= n; off += inputEventSize {
			ev := parseEvent(buf[off : off+inputEventSize])
			if ev.Type == uint16(evAbsType) {
				c.mu.Lock()
				d := c.devices[f.Name()]
				recoverAbsolute := d != nil && d.grab && d.grabbed
				c.mu.Unlock()
				if !recoverAbsolute {
					continue
				}
			}
			c.handleEvent(ev)
		}
	}
}

func parseEvent(buf []byte) inputEvent {
	return inputEvent{
		Sec:   int64(binary.LittleEndian.Uint64(buf[0:8])),
		Usec:  int64(binary.LittleEndian.Uint64(buf[8:16])),
		Type:  binary.LittleEndian.Uint16(buf[16:18]),
		Code:  binary.LittleEndian.Uint16(buf[18:20]),
		Value: int32(binary.LittleEndian.Uint32(buf[20:24])),
	}
}

func (c *Capturer) handleEvent(ev inputEvent) {
	if !c.canForwardCapturedInput() {
		return
	}

	switch ev.Type {
	case uint16(evAbsType):
		// Raw absolute movement cannot be forwarded. Return local control
		// explicitly without altering the normal mouse-switching paths.
		slog.Warn("absolute pointer forwarding is unsupported; restoring local input")
		c.SetActive(true)
	case evRel:
		c.handleRel(ev)
	case evKey:
		c.handleKey(ev)
	}
}

func (c *Capturer) canForwardCapturedInput() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active {
		return false
	}
	grace := !c.switchSent.IsZero() && time.Since(c.switchSent) < 100*time.Millisecond
	return !grace
}

// applyAcceleration scales raw evdev deltas by mult. The Windows side does no
// acceleration of its own (absolute positioning), so mult is the only
// cursor-speed control. Sub-pixel results are clamped to ±1 so slow movements
// still register and the cursor can always reach the return edge.
func applyAcceleration(delta int32, mult float64) int32 {
	scaled := float64(delta) * mult
	if scaled > 0 && scaled < 1 {
		return 1
	}
	if scaled < 0 && scaled > -1 {
		return -1
	}
	return int32(scaled)
}

func (c *Capturer) handleRel(ev inputEvent) {
	c.mu.Lock()
	multiplier := c.accelMult
	c.mu.Unlock()
	c.handleRelWithMultiplier(ev, multiplier)
}

func (c *Capturer) handleRelWithMultiplier(ev inputEvent, multiplier float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active {
		return
	}
	if ev.Code == relX || ev.Code == relY {
		c.lastMotion = time.Now()
	}

	switch ev.Code {
	case relX:
		c.remoteX += applyAcceleration(ev.Value, multiplier)
		if c.remoteX < 0 {
			c.remoteX = 0
		}
		if c.remoteX > c.remoteW {
			c.remoteX = c.remoteW
		}
	case relY:
		c.remoteY += applyAcceleration(ev.Value, multiplier)
		if c.remoteY < 0 {
			c.remoteY = 0
		}
		if c.remoteY > c.remoteH {
			c.remoteY = c.remoteH
		}
	case relWheel:
		c.sendMouseLocked(0, 0, ev.Value*120, protocol.WM_MOUSEWHEEL)
		return
	default:
		return
	}

	// Like the local edge gate, require deliberate inward movement before return.
	// This prevents jitter/momentum from the initial switch from bouncing back.
	returnZone := remoteEntryInset(c.remoteW)
	switch c.edgeSide {
	case "left":
		if c.remoteX < c.remoteW-returnZone {
			c.canReturn = true
		}
	case "right":
		if c.remoteX > returnZone {
			c.canReturn = true
		}
	}

	// Check if virtual cursor hit the return edge (opposite of edgeSide)
	switchBack := false
	if c.canReturn {
		switch c.edgeSide {
		case "left":
			// We switched to remote via left edge, return via right edge of remote
			if c.remoteX >= c.remoteW-1 {
				switchBack = true
			}
		case "right":
			if c.remoteX <= 0 {
				switchBack = true
			}
		}
	}

	// Log virtual position periodically for debugging
	if c.remoteX%200 == 0 || switchBack {
		slog.Debug("virtual cursor", "x", c.remoteX, "y", c.remoteY, "switchBack", switchBack)
	}

	if switchBack {
		remY := c.remoteY
		slog.Info("remote edge hit — switching back to local", "remoteX", c.remoteX, "remoteY", remY)
		c.active = true
		onActivated := c.OnActivated
		c.switchSent = time.Time{}
		c.lastActivated = time.Now()
		c.canSwitch = false // block re-trigger until cursor moves away from edge
		c.mu.Unlock()

		// Move cursor away from edge SYNCHRONOUSLY before releasing the grab.
		// Ordering is load-bearing: release first and in-flight physical mouse
		// motion drives the cursor straight back into the edge, bouncing the
		// switch. Move first, then hand input back.
		c.recenter()

		c.applyIsolation()
		if onActivated != nil {
			onActivated()
		}
		c.mu.Lock()
		return
	}

	// Send absolute mouse position to remote
	absX := int32(float64(c.remoteX) / float64(c.remoteW) * 65535)
	absY := int32(float64(c.remoteY) / float64(c.remoteH) * 65535)
	c.sendMouseLocked(absX, absY, 0, protocol.WM_MOUSEMOVE)
}

func (c *Capturer) handleKey(ev inputEvent) {
	// Track Ctrl+Alt across all keyboard device readers.
	c.mu.Lock()
	if ev.Code == 29 || ev.Code == 97 {
		c.hotkeyCtrl = ev.Value == 1
	}
	if ev.Code == 56 || ev.Code == 100 {
		c.hotkeyAlt = ev.Value == 1
	}
	forceReturn := ev.Code == 106 && ev.Value == 1 && c.hotkeyCtrl && c.hotkeyAlt
	c.mu.Unlock()
	if forceReturn {
		if !c.IsActive() {
			slog.Info("hotkey Ctrl+Alt+Right: returning to local")
			c.SetActive(true)
			return
		}
	}

	// Mouse buttons
	if ev.Code >= input.BTN_LEFT && ev.Code <= input.BTN_EXTRA {
		c.mu.Lock()
		if !c.active && c.remoteW > 0 && c.remoteH > 0 {
			flags, buttonID, ok := mouseButtonMessage(ev.Code, ev.Value)
			if !ok {
				c.mu.Unlock()
				return
			}
			// Use current virtual cursor position so clicks register at the
			// correct location on Windows, not always at top-left (0,0).
			absX := int32(float64(c.remoteX) / float64(c.remoteW) * 65535)
			absY := int32(float64(c.remoteY) / float64(c.remoteH) * 65535)
			c.mu.Unlock()
			c.sendMouse(absX, absY, buttonID, flags)
		} else {
			c.mu.Unlock()
		}
		return
	}

	// Keyboard
	if c.IsActive() {
		return
	}

	vk, ok := input.KeyCodeToVKForLayout(ev.Code, c.keyboardLayout)
	if !ok {
		return
	}

	// evdev value: 1 = press, 2 = auto-repeat, 0 = release. Forward repeats as
	// keydowns — an injected key does not auto-repeat on Windows, so a held key
	// only repeats if we resend the press (mirrors MWB's own keyboard hook,
	// which emits a WM_KEYDOWN per hardware repeat).
	var dwFlags int32
	if ev.Value == 0 {
		dwFlags = protocol.LLKHF_UP
	}

	pkt := &protocol.Packet{
		Type: protocol.Keyboard,
		Src:  c.conn.MachineID,
		Des:  c.conn.RemoteID,
	}
	pkt.Keyboard.WVk = vk
	pkt.Keyboard.DwFlags = dwFlags

	if err := c.conn.SendPacket(pkt); err != nil {
		slog.Debug("send keyboard failed", "err", err)
	}
}

func mouseButtonMessage(code uint16, value int32) (flags, buttonID int32, ok bool) {
	pressed := value == 1
	if !pressed && value != 0 {
		return 0, 0, false
	}
	switch code {
	case input.BTN_LEFT:
		if pressed {
			return protocol.WM_LBUTTONDOWN, 0, true
		}
		return protocol.WM_LBUTTONUP, 0, true
	case input.BTN_RIGHT:
		if pressed {
			return protocol.WM_RBUTTONDOWN, 0, true
		}
		return protocol.WM_RBUTTONUP, 0, true
	case input.BTN_MIDDLE:
		if pressed {
			return protocol.WM_MBUTTONDOWN, 0, true
		}
		return protocol.WM_MBUTTONUP, 0, true
	case input.BTN_SIDE, input.BTN_EXTRA:
		buttonID = 1
		if code == input.BTN_EXTRA {
			buttonID = 2
		}
		if pressed {
			return protocol.WM_XBUTTONDOWN, buttonID, true
		}
		return protocol.WM_XBUTTONUP, buttonID, true
	default:
		return 0, 0, false
	}
}

func (c *Capturer) sendMouse(x, y, wheelDelta, flags int32) {
	pkt := &protocol.Packet{
		Type: protocol.Mouse,
		Src:  c.conn.MachineID,
		Des:  c.conn.RemoteID,
	}
	pkt.Mouse.X = x
	pkt.Mouse.Y = y
	pkt.Mouse.WheelDelta = wheelDelta
	pkt.Mouse.DwFlags = flags

	if err := c.conn.SendPacket(pkt); err != nil {
		slog.Debug("send mouse failed", "err", err)
	}
}

// sendMouseLocked sends a mouse packet (caller must hold c.mu).
func (c *Capturer) sendMouseLocked(x, y, wheelDelta, flags int32) {
	pkt := &protocol.Packet{
		Type: protocol.Mouse,
		Src:  c.conn.MachineID,
		Des:  c.conn.RemoteID,
	}
	pkt.Mouse.X = x
	pkt.Mouse.Y = y
	pkt.Mouse.WheelDelta = wheelDelta
	pkt.Mouse.DwFlags = flags

	if err := c.conn.SendPacket(pkt); err != nil {
		slog.Debug("send mouse failed", "err", err)
	}
}
