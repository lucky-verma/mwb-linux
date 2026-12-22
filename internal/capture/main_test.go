//go:build linux

package capture

import (
	"os"
	"testing"
)

// A test that lets the cursor cross without stubbing setGrabFn would take the
// keyboard and mouse away from whoever is running it. CI has no input devices
// and would pass, so fail loudly before the ioctl instead.
func TestMain(m *testing.M) {
	defaultSetGrab = func(f *os.File, _ bool) error {
		panic("test tried to grab real input device " + f.Name() + "; stub findDevicesFn or setGrabFn")
	}
	os.Exit(m.Run())
}
