//go:build linux

// internal/input/keymap_linux_test.go
package input

import "testing"

func TestVKToKeyCode(t *testing.T) {
	tests := []struct {
		name string
		vk   int32
		want uint16
	}{
		{"VK_A", 0x41, KEY_A},
		{"VK_Z", 0x5A, KEY_Z},
		{"VK_0", 0x30, KEY_0},
		{"VK_9", 0x39, KEY_9},
		{"VK_RETURN", 0x0D, KEY_ENTER},
		{"VK_ESCAPE", 0x1B, KEY_ESC},
		{"VK_SPACE", 0x20, KEY_SPACE},
		{"VK_TAB", 0x09, KEY_TAB},
		{"VK_BACK", 0x08, KEY_BACKSPACE},
		{"VK_LSHIFT", 0xA0, KEY_LEFTSHIFT},
		{"VK_RSHIFT", 0xA1, KEY_RIGHTSHIFT},
		{"VK_LCONTROL", 0xA2, KEY_LEFTCTRL},
		{"VK_RCONTROL", 0xA3, KEY_RIGHTCTRL},
		{"VK_LMENU", 0xA4, KEY_LEFTALT},
		{"VK_RMENU", 0xA5, KEY_RIGHTALT},
		{"VK_LWIN", 0x5B, KEY_LEFTMETA},
		{"VK_F1", 0x70, KEY_F1},
		{"VK_F12", 0x7B, KEY_F12},
		{"VK_LEFT", 0x25, KEY_LEFT},
		{"VK_UP", 0x26, KEY_UP},
		{"VK_RIGHT", 0x27, KEY_RIGHT},
		{"VK_DOWN", 0x28, KEY_DOWN},
		{"VK_DELETE", 0x2E, KEY_DELETE},
		{"VK_INSERT", 0x2D, KEY_INSERT},
		{"VK_HOME", 0x24, KEY_HOME},
		{"VK_END", 0x23, KEY_END},
		{"VK_PRIOR", 0x21, KEY_PAGEUP},
		{"VK_NEXT", 0x22, KEY_PAGEDOWN},
		{"unknown", 0xFFF, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := VKToKeyCode(tt.vk)
			if tt.want == 0 {
				if ok {
					t.Errorf("expected unknown for VK 0x%X", tt.vk)
				}
				return
			}
			if !ok || got != tt.want {
				t.Errorf("VKToKeyCode(0x%X) = %d, %v; want %d, true", tt.vk, got, ok, tt.want)
			}
		})
	}
}

func TestVKToKeyCodeForGermanLayout(t *testing.T) {
	tests := []struct {
		name string
		vk   int32
		want uint16
	}{
		{"VK_Z", 0x5A, KEY_Y},
		{"VK_Y", 0x59, KEY_Z},
		{"VK_OEM_4_ssharp", 0xDB, KEY_MINUS},
		{"VK_OEM_1_udiaeresis", 0xBA, KEY_LEFTBRACE},
		{"VK_OEM_3_odiaeresis", 0xC0, KEY_SEMICOLON},
		{"VK_OEM_7_adiaeresis", 0xDE, KEY_APOSTROPHE},
		{"VK_OEM_PLUS", 0xBB, KEY_RIGHTBRACE},
		{"VK_OEM_6_dead_acute", 0xDD, KEY_EQUAL},
		{"VK_OEM_5_dead_circumflex", 0xDC, KEY_GRAVE},
		{"VK_OEM_2_numbersign", 0xBF, KEY_BACKSLASH},
		{"VK_OEM_MINUS", 0xBD, KEY_SLASH},
		{"VK_OEM_102", 0xE2, KEY_102ND},
		{"VK_2_stays_physical", 0x32, KEY_2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := VKToKeyCodeForLayout(tt.vk, "de")
			if !ok || got != tt.want {
				t.Errorf("VKToKeyCodeForLayout(0x%X, de) = %d, %v; want %d, true", tt.vk, got, ok, tt.want)
			}
		})
	}
}

func TestVKToKeyCodeForUnknownLayoutFallsBack(t *testing.T) {
	got, ok := VKToKeyCodeForLayout(0x5A, "unsupported")
	if !ok || got != KEY_Z {
		t.Errorf("VKToKeyCodeForLayout(0x5A, unsupported) = %d, %v; want %d, true", got, ok, KEY_Z)
	}
}

func TestVKToKeyCodeForCommonLayoutProfiles(t *testing.T) {
	tests := []struct {
		layout string
		vk     int32
		want   uint16
	}{
		{"fr", vkA, KEY_Q},
		{"fr", vkQ, KEY_A},
		{"fr", vkM, KEY_SEMICOLON},
		{"fr", vkOEMComma, KEY_M},
		{"be", vkOEMPlus, KEY_SLASH},
		{"es", vkOEM1, KEY_LEFTBRACE},
		{"es", vkOEMPlus, KEY_RIGHTBRACE},
		{"it", vkOEM4, KEY_MINUS},
		{"gb", vkOEM7, KEY_BACKSLASH},
		{"gb", vkOEM5, KEY_102ND},
		{"pt", vkOEMPlus, KEY_LEFTBRACE},
		{"nordic", vkOEMPlus, KEY_MINUS},
		{"nordic", vkOEM4, KEY_EQUAL},
		{"ch", vkZ, KEY_Y},
		{"ch", vkOEM8, KEY_BACKSLASH},
		{"nl", vkOEMPlus, KEY_SEMICOLON},
	}
	for _, tt := range tests {
		t.Run(tt.layout, func(t *testing.T) {
			got, ok := VKToKeyCodeForLayout(tt.vk, tt.layout)
			if !ok || got != tt.want {
				t.Errorf("VKToKeyCodeForLayout(0x%X, %s) = %d, %v; want %d, true", tt.vk, tt.layout, got, ok, tt.want)
			}
		})
	}
}

func TestCanonicalKeyboardLayout(t *testing.T) {
	tests := map[string]string{
		"":               "",
		"auto":           "auto",
		"de":             "de",
		"de_DE":          "de",
		"de,us":          "de",
		"German":         "de",
		"fr-FR":          "fr",
		"Belgian":        "be",
		"Spanish":        "es",
		"Latin-American": "es",
		"it-IT":          "it",
		"en-GB":          "gb",
		"br":             "br",
		"BRA":            "br",
		"pt_BR":          "br",
		"abnt":           "br",
		"ABNT2":          "br",
		"Portuguese":     "pt",
		"Norwegian":      "nordic",
		"Danish":         "nordic",
		"Swedish":        "nordic",
		"Finnish":        "nordic",
		"Swiss-German":   "ch",
		"Dutch":          "nl",
		"en-US":          "us",
		"us":             "us",
	}
	for input, want := range tests {
		if got := CanonicalKeyboardLayout(input); got != want {
			t.Errorf("CanonicalKeyboardLayout(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestVKToKeyCodeForBrazilianLayout(t *testing.T) {
	tests := []struct {
		name string
		vk   int32
		want uint16
	}{
		// ABNT2: the dedicated / ? key (left of the right Shift) must land on
		// KEY_RO — the br(abnt2) xkb <AB11> slash/question key. VK_ABNT_C1 is what
		// stock MWB on Windows Brazilian layouts sends for it (scancode 0x73,
		// observed on the wire).
		{"VK_ABNT_C1_slash_question", 0xC1, KEY_RO},
		// VK_OEM_102 is the \ | key on Windows Brazilian layouts (scancode
		// 0x56, left of Z). It must keep the base KEY_102ND mapping — br
		// types \ | from <LSGT>.
		{"VK_OEM_102_backslash", 0xE2, KEY_102ND},
		// VK_OEM_2 is the ; : key on ABNT2 (US / position); base mapping.
		{"VK_OEM_2_semicolon", 0xBF, KEY_SLASH},
		// ç and the dead keys ride the base US-position map unchanged.
		{"VK_OEM_1_ccedilla", 0xBA, KEY_SEMICOLON},
		{"VK_OEM_3_apostrophe", 0xC0, KEY_GRAVE},
		{"VK_OEM_4_dead_acute", 0xDB, KEY_LEFTBRACE},
		{"VK_OEM_7_dead_tilde", 0xDE, KEY_APOSTROPHE},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := VKToKeyCodeForLayout(tt.vk, "br")
			if !ok || got != tt.want {
				t.Errorf("VKToKeyCodeForLayout(0x%X, br) = %d, %v; want %d, true", tt.vk, got, ok, tt.want)
			}
		})
	}
}

func TestKeyCodeToVKForBrazilianLayout(t *testing.T) {
	// Host direction: the physical / ? key captured from a local ABNT2
	// keyboard is evdev 89 (KEY_RO) and must forward as VK_ABNT_C1 — the VK a
	// stock MWB Windows host sends for this key; the base map has no entry
	// for KEY_RO and would silently drop the key.
	if vk, ok := KeyCodeToVKForLayout(KEY_RO, "br"); !ok || vk != 0xC1 {
		t.Errorf("KeyCodeToVKForLayout(KEY_RO, br) = %#X, %v; want 0xC1, true", vk, ok)
	}
	// The local \ | key (captured as KEY_102ND) forwards as VK_OEM_102 — the
	// VK Windows Brazilian layouts expect for it (scancode 0x56) — through
	// the base map.
	if vk, ok := KeyCodeToVKForLayout(KEY_102ND, "br"); !ok || vk != 0xE2 {
		t.Errorf("KeyCodeToVKForLayout(KEY_102ND, br) = %#X, %v; want 0xE2, true", vk, ok)
	}
	// Keys outside the br profile still resolve through the base map.
	if vk, ok := KeyCodeToVKForLayout(KEY_A, "br"); !ok || vk != 0x41 {
		t.Errorf("KeyCodeToVKForLayout(KEY_A, br) = %#X, %v; want 0x41, true", vk, ok)
	}
	if vk, ok := KeyCodeToVKForLayout(KEY_SLASH, "br"); !ok || vk != 0xBF {
		t.Errorf("KeyCodeToVKForLayout(KEY_SLASH, br) = %#X, %v; want 0xBF, true", vk, ok)
	}
	// Unknown layout: same as the base map — KEY_RO stays unmapped.
	if _, ok := KeyCodeToVKForLayout(KEY_RO, "unsupported"); ok {
		t.Errorf("KeyCodeToVKForLayout(KEY_RO, unsupported) = ok, want false")
	}
}

func TestUsedKeyCodesIncludeLayoutProfiles(t *testing.T) {
	used := make(map[uint16]bool)
	for _, code := range usedKeyCodes() {
		used[code] = true
	}
	// The virtual keyboard must declare KEY_RO or the kernel discards the
	// injected / ? events on br clients.
	if !used[KEY_RO] {
		t.Errorf("usedKeyCodes() missing KEY_RO (%d)", KEY_RO)
	}
}

// On these layouts Windows puts the - _ key where the US layout has / ?.
func TestMinusKeyOnLayoutsWhereItSitsOnUSSlash(t *testing.T) {
	for _, layout := range []string{"de", "es", "it", "pt", "nordic", "ch", "nl"} {
		if code, ok := VKToKeyCodeForLayout(vkOEMMinus, layout); !ok || code != KEY_SLASH {
			t.Errorf("%s: VK_OEM_MINUS = %d, %v; want KEY_SLASH", layout, code, ok)
		}
		if vk, ok := KeyCodeToVKForLayout(KEY_SLASH, layout); !ok || vk != vkOEMMinus {
			t.Errorf("%s: KEY_SLASH = %#X, %v; want VK_OEM_MINUS", layout, vk, ok)
		}
	}
}

// A key captured on Linux must map to a VK that the same profile maps back to
// that key. A profile that moves a VK away from its US position without filling
// the gap breaks this and sends the wrong character in both directions.
func TestLayoutProfilesRoundTrip(t *testing.T) {
	for layout := range layoutVKOverrides {
		for _, code := range usedKeyCodes() {
			vk, ok := KeyCodeToVKForLayout(code, layout)
			if !ok {
				continue // key does not exist on this layout
			}
			if back, _ := VKToKeyCodeForLayout(vk, layout); back != code {
				t.Errorf("%s: key %d sends %#X, which maps back to key %d", layout, code, vk, back)
			}
		}
	}
}
