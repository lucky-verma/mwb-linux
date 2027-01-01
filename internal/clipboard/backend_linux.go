//go:build linux

package clipboard

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// useWayland reports whether native Wayland clipboard tools (wl-copy/wl-paste)
// should be used on the current session.
func useWayland() bool {
	if os.Getenv("WAYLAND_DISPLAY") == "" && !strings.EqualFold(os.Getenv("XDG_SESSION_TYPE"), "wayland") {
		return false
	}
	if _, err := exec.LookPath("wl-copy"); err != nil {
		return false
	}
	return true
}

func hasWLPaste() bool {
	if os.Getenv("WAYLAND_DISPLAY") == "" && !strings.EqualFold(os.Getenv("XDG_SESSION_TYPE"), "wayland") {
		return false
	}
	_, err := exec.LookPath("wl-paste")
	return err == nil
}

func (m *Manager) clipboardEnv(wayland bool) []string {
	if wayland {
		return os.Environ()
	}
	return append(os.Environ(), "DISPLAY="+m.display)
}

func (m *Manager) runRead(wayland bool, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), execTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = m.clipboardEnv(wayland)
	return cmd.Output()
}

func (m *Manager) runWrite(wayland bool, stdin []byte, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), execTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = m.clipboardEnv(wayland)
	cmd.Stdin = bytes.NewReader(stdin)
	// Do not use Output/CombinedOutput here. Both wl-copy and xclip fork a
	// background selection-owner process that can keep inherited output pipes
	// open; waiting for pipe EOF would turn a successful set into a timeout.
	return cmd.Run()
}

func (m *Manager) listClipboardTypes() (string, error) {
	// Prefer xclip for polled reads: on GNOME Wayland, wl-paste creates a
	// temporary popup wl_surface on every call to acquire focus, which makes
	// the dock flicker every second. Writes still use wl-copy.
	out, err := m.runRead(false, "xclip", "-selection", "clipboard", "-t", "TARGETS", "-o")
	if err == nil {
		return string(out), nil
	}
	if hasWLPaste() {
		if wlOut, wlErr := m.runRead(true, "wl-paste", "--list-types"); wlErr == nil {
			return string(wlOut), nil
		}
	}
	return "", err
}

func (m *Manager) readClipboardType(mime string) ([]byte, error) {
	out, err := m.runRead(false, "xclip", "-selection", "clipboard", "-t", mime, "-o")
	if err == nil {
		return out, nil
	}
	if hasWLPaste() {
		if wlOut, wlErr := m.runRead(true, "wl-paste", "--type", mime); wlErr == nil {
			return wlOut, nil
		}
	}
	return nil, err
}

func (m *Manager) writeClipboardType(mime string, data []byte) error {
	if useWayland() {
		if err := m.runWrite(true, data, "wl-copy", "--type", mime); err == nil {
			return nil
		}
	}
	if err := m.runWrite(false, data, "xclip", "-selection", "clipboard", "-t", mime, "-i"); err != nil {
		return fmt.Errorf("xclip: %w", err)
	}
	return nil
}

func (m *Manager) readClipboardText() string {
	// Prefer xclip/xsel for polled reads to avoid GNOME Wayland focus flicker.
	for _, args := range [][]string{
		{"xclip", "-selection", "clipboard", "-o"},
		{"xsel", "--clipboard", "--output"},
	} {
		if out, err := m.runRead(false, args[0], args[1:]...); err == nil {
			return string(out)
		}
	}
	if hasWLPaste() {
		// Request text/plain explicitly so a GNOME file selection
		// (x-special/gnome-copied-files) is never read and echoed as text.
		if out, err := m.runRead(true, "wl-paste", "--no-newline", "--type", "text/plain"); err == nil {
			return string(out)
		}
	}
	return ""
}

func (m *Manager) writeClipboardText(text string) error {
	data := []byte(text)
	if useWayland() {
		if err := m.runWrite(true, data, "wl-copy"); err == nil {
			return nil
		}
	}
	for _, args := range [][]string{
		{"xclip", "-selection", "clipboard"},
		{"xsel", "--clipboard", "--input"},
	} {
		if err := m.runWrite(false, data, args[0], args[1:]...); err == nil {
			return nil
		}
	}
	return fmt.Errorf("all clipboard tools failed")
}
