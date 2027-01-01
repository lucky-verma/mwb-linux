//go:build linux

package clipboard

import (
	"bytes"
	"crypto/rand"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lucky-verma/mwb-linux/internal/filetransfer"
)

func fileChannelPayload(t *testing.T, name string, body []byte) []byte {
	t.Helper()
	header, err := filetransfer.EncodeHeader(filetransfer.Header{Size: int64(len(body)), Name: name})
	if err != nil {
		t.Fatal(err)
	}
	// The encrypted MWB stream carries whole AES blocks; the receiver discards
	// zero padding beyond the declared body size.
	paddedLen := (len(body) + 15) / 16 * 16
	payload := make([]byte, len(header)+paddedLen)
	copy(payload, header)
	copy(payload[len(header):], body)
	return payload
}

func TestHandleFileChannelStagesUntilPaste(t *testing.T) {
	root := filepath.Join(t.TempDir(), "hidden-cache", "mwb", "clipboard")
	m := NewManager(nil, "")
	m.stageRoot = root

	var published string
	m.setFileClipboard = func(path string) error {
		published = path
		return nil
	}

	body := []byte("remote file contents")
	res, err := m.HandleFileChannel(bytes.NewReader(fileChannelPayload(t, "proposal.docx", body)), 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Path == "" || published != res.Path {
		t.Fatalf("published path = %q, result path = %q", published, res.Path)
	}
	if !strings.HasPrefix(res.Path, root+string(filepath.Separator)) {
		t.Fatalf("file was not staged below private root: %q", res.Path)
	}
	got, err := os.ReadFile(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("staged body = %q, want %q", got, body)
	}
}

func largePNG(t *testing.T, width, height int) []byte {
	t.Helper()
	imageData := image.NewNRGBA(image.Rect(0, 0, width, height))
	if _, err := rand.Read(imageData.Pix); err != nil {
		t.Fatal(err)
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, imageData); err != nil {
		t.Fatal(err)
	}
	if encoded.Len() <= maxInlineSize {
		t.Fatalf("test image is %d bytes, want more than the inline limit", encoded.Len())
	}
	return encoded.Bytes()
}

func TestHandleFileChannelLargeImageUsesWaylandClipboard(t *testing.T) {
	data := largePNG(t, 1024, 512)
	commands := &fakeClipboardCommands{}
	m := &Manager{
		backend:   testWaylandBackend(commands, "Hyprland"),
		stageRoot: filepath.Join(t.TempDir(), "clipboard"),
	}
	res, err := m.HandleFileChannel(bytes.NewReader(fileChannelPayload(t, "image", data)), 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Path != "" || len(commands.inputs) != 1 {
		t.Fatalf("image result path=%q, Wayland writes=%d; want one in-memory clipboard write", res.Path, len(commands.inputs))
	}
	call := commands.inputs[0]
	if call.name != "wl-copy" || len(call.args) != 2 || call.args[0] != "--type" || call.args[1] != "image/png" || !bytes.Equal(call.data, data) {
		t.Fatalf("unexpected Wayland image write: command=%q args=%v bytes=%d", call.name, call.args, len(call.data))
	}
}

func TestHandleFileChannelKeepsOnlyNewestClipboardItem(t *testing.T) {
	m := NewManager(nil, "")
	m.stageRoot = filepath.Join(t.TempDir(), "clipboard")
	m.setFileClipboard = func(string) error { return nil }

	first, err := m.HandleFileChannel(bytes.NewReader(fileChannelPayload(t, "first.txt", []byte("one"))), 0)
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.HandleFileChannel(bytes.NewReader(fileChannelPayload(t, "second.txt", []byte("two"))), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(first.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("previous staged file still exists: %v", err)
	}
	if _, err := os.Stat(second.Path); err != nil {
		t.Fatalf("newest staged file missing: %v", err)
	}
}

func TestHandleFileChannelPublishFailureLeavesNoNewFile(t *testing.T) {
	m := NewManager(nil, "")
	m.stageRoot = filepath.Join(t.TempDir(), "clipboard")
	m.setFileClipboard = func(string) error { return errors.New("selection owner unavailable") }

	_, err := m.HandleFileChannel(bytes.NewReader(fileChannelPayload(t, "failed.txt", []byte("data"))), 0)
	if err == nil {
		t.Fatal("expected publish error")
	}
	entries, readErr := os.ReadDir(m.stageRoot)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("failed transfer left %d staged entries", len(entries))
	}
}

func TestHandleFileChannelPeerErrorLeavesClipboardUntouched(t *testing.T) {
	m := NewManager(nil, "")
	m.stageRoot = filepath.Join(t.TempDir(), "clipboard")
	published := false
	m.setFileClipboard = func(string) error {
		published = true
		return nil
	}

	name := `C:\Downloads\large.exe - File too big (greater than 100MB), please drag and drop the file instead!`
	_, err := m.HandleFileChannel(bytes.NewReader(fileChannelPayload(t, name, nil)), 0)
	if !errors.Is(err, filetransfer.ErrPeerRejected) {
		t.Fatalf("err = %v, want ErrPeerRejected", err)
	}
	if published {
		t.Fatal("peer error was published to the Linux clipboard")
	}
	entries, readErr := os.ReadDir(m.stageRoot)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("peer error left %d staged entries", len(entries))
	}
}

func TestFileClipboardPayloadEscapesPath(t *testing.T) {
	got := fileClipboardPayload("/tmp/a b#c.txt", uriListTarget)
	if got != "file:///tmp/a%20b%23c.txt\r\n" {
		t.Fatalf("payload = %q", got)
	}
}

func TestGNOMEFileClipboardPayload(t *testing.T) {
	got := fileClipboardPayload("/tmp/a b.txt", gnomeFileTarget)
	if got != "copy\nfile:///tmp/a%20b.txt" {
		t.Fatalf("payload = %q", got)
	}
	if target := preferredFileClipboardTarget("ubuntu:GNOME"); target != gnomeFileTarget {
		t.Fatalf("GNOME target = %q", target)
	}
	if target := preferredFileClipboardTarget("KDE"); target != uriListTarget {
		t.Fatalf("KDE target = %q", target)
	}
}
