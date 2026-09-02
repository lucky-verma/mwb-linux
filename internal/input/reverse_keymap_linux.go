//go:build linux

package input

// reverseVKMap maps Linux evdev KEY_ codes back to Windows VK codes.
var reverseVKMap map[uint16]int32

func init() {
	// Force vkMap to be populated first (it has its own init)
	reverseVKMap = make(map[uint16]int32, len(vkMap))
	for vk, evdev := range vkMap {
		reverseVKMap[evdev] = vk
	}
}

// KeyCodeToVK maps a Linux evdev keycode to a Windows Virtual Key code.
func KeyCodeToVK(code uint16) (int32, bool) {
	vk, ok := reverseVKMap[code]
	return vk, ok
}

// KeyCodeToVKForLayout maps an evdev keycode captured from the local keyboard
// to the Windows VK that selects the same physical key on the remote machine.
// Layout profile remaps take priority over the base US map — e.g. under br the
// ABNT2 / ? key (KEY_RO) must forward as VK_PA1, and on AZERTY the key
// captured as KEY_SEMICOLON is M and must forward as VK_M.
//
// Profiles may map several VKs to one keycode (br: VK_PA1 and VK_OEM_102 both
// target KEY_RO); the smallest VK wins so the outbound choice is deterministic
// and matches what a stock MWB Windows host puts on the wire.
func KeyCodeToVKForLayout(code uint16, layout string) (int32, bool) {
	if overrides, ok := normalizedLayoutOverrides(layout); ok {
		best, found := int32(0), false
		for vk, target := range overrides {
			if target != code {
				continue
			}
			if !found || vk < best {
				best, found = vk, true
			}
		}
		if found {
			return best, true
		}
	}
	return KeyCodeToVK(code)
}
