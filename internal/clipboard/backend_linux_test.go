//go:build linux

package clipboard

import (
	"os"
	"path/filepath"
	"testing"
)

func installStub(t *testing.T, dir, name, script string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestUseWayland(t *testing.T) {
	dir := t.TempDir()
	installStub(t, dir, "wl-copy", "exit 0")
	installStub(t, dir, "wl-paste", "exit 0")

	t.Setenv("PATH", dir)
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	t.Setenv("XDG_SESSION_TYPE", "wayland")
	if !useWayland() {
		t.Fatal("expected useWayland() == true when WAYLAND_DISPLAY and wl-clipboard are present")
	}

	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("XDG_SESSION_TYPE", "x11")
	if useWayland() {
		t.Fatal("expected useWayland() == false on X11 session")
	}

	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	t.Setenv("PATH", t.TempDir())
	if useWayland() {
		t.Fatal("expected useWayland() == false when wl-copy/wl-paste are missing")
	}
}

func TestWaylandClipboardCommands(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	stdinFile := filepath.Join(dir, "stdin")

	installStub(t, dir, "wl-copy", `printf '%s\n' "$@" > "$TEST_ARGS"; /bin/cat > "$TEST_STDIN"`)
	installStub(t, dir, "wl-paste", `printf '%s\n' "$@" > "$TEST_ARGS"
if [ "$1" = "--list-types" ]; then
  printf 'text/plain\nimage/png\n'
elif [ "$1" = "--type" ] && [ "$2" = "image/png" ]; then
  printf 'PNGDATA'
elif [ "$1" = "--no-newline" ] && [ "$2" = "--type" ] && [ "$3" = "text/plain" ]; then
  printf 'hello wayland'
fi`)

	t.Setenv("PATH", dir)
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	t.Setenv("XDG_SESSION_TYPE", "wayland")
	t.Setenv("TEST_ARGS", argsFile)
	t.Setenv("TEST_STDIN", stdinFile)

	m := &Manager{display: ":0"}

	// No xclip in PATH: falls back to wl-paste with explicit text/plain.
	if got := m.readClipboardText(); got != "hello wayland" {
		t.Fatalf("readClipboardText() = %q, want %q", got, "hello wayland")
	}
	if args, _ := os.ReadFile(argsFile); string(args) != "--no-newline\n--type\ntext/plain\n" {
		t.Fatalf("wl-paste text args = %q, want --no-newline --type text/plain", args)
	}

	if err := m.writeClipboardText("copied"); err != nil {
		t.Fatalf("writeClipboardText() error: %v", err)
	}
	if got, _ := os.ReadFile(stdinFile); string(got) != "copied" {
		t.Fatalf("wl-copy stdin = %q, want %q", got, "copied")
	}

	types, err := m.listClipboardTypes()
	if err != nil || types != "text/plain\nimage/png\n" {
		t.Fatalf("listClipboardTypes() = (%q, %v)", types, err)
	}

	img, err := m.readClipboardType("image/png")
	if err != nil || string(img) != "PNGDATA" {
		t.Fatalf("readClipboardType(image/png) = (%q, %v)", img, err)
	}

	if err := m.writeClipboardType("image/png", []byte("OUTPNG")); err != nil {
		t.Fatalf("writeClipboardType() error: %v", err)
	}
	if args, _ := os.ReadFile(argsFile); string(args) != "--type\nimage/png\n" {
		t.Fatalf("wl-copy type args = %q, want --type\\nimage/png\\n", args)
	}
	if got, _ := os.ReadFile(stdinFile); string(got) != "OUTPNG" {
		t.Fatalf("wl-copy type stdin = %q, want OUTPNG", got)
	}
}

func TestClipboardFallsBackToXclip(t *testing.T) {
	dir := t.TempDir()
	// Wayland tool fails; xclip should be used as fallback.
	installStub(t, dir, "wl-copy", "exit 1")
	installStub(t, dir, "wl-paste", "exit 1")
	installStub(t, dir, "xclip", `if [ "$3" = "-o" ]; then printf 'from xclip'; else /bin/cat > /dev/null; fi`)

	t.Setenv("PATH", dir)
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	t.Setenv("XDG_SESSION_TYPE", "wayland")

	m := &Manager{display: ":0"}
	if got := m.readClipboardText(); got != "from xclip" {
		t.Fatalf("readClipboardText() = %q, want %q", got, "from xclip")
	}
	if err := m.writeClipboardText("fallback"); err != nil {
		t.Fatalf("writeClipboardText() error: %v", err)
	}
}
