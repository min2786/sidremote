package main

// 브라우저 KeyboardEvent.code → Windows 가상키
type vkey struct {
	vk  uint16
	ext bool
}

var keyMap = func() map[string]vkey {
	m := map[string]vkey{
		"Backspace": {0x08, false}, "Tab": {0x09, false}, "Enter": {0x0D, false},
		"ShiftLeft": {0xA0, false}, "ShiftRight": {0xA1, false},
		"ControlLeft": {0xA2, false}, "ControlRight": {0xA3, true},
		"AltLeft": {0xA4, false}, "AltRight": {0xA5, true},
		"Pause": {0x13, false}, "CapsLock": {0x14, false}, "Escape": {0x1B, false},
		"Space": {0x20, false}, "PageUp": {0x21, true}, "PageDown": {0x22, true},
		"End": {0x23, true}, "Home": {0x24, true},
		"ArrowLeft": {0x25, true}, "ArrowUp": {0x26, true}, "ArrowRight": {0x27, true}, "ArrowDown": {0x28, true},
		"PrintScreen": {0x2C, true}, "Insert": {0x2D, true}, "Delete": {0x2E, true},
		"MetaLeft": {0x5B, true}, "MetaRight": {0x5C, true}, "OSLeft": {0x5B, true}, "OSRight": {0x5C, true},
		"ContextMenu":    {0x5D, true},
		"NumpadMultiply": {0x6A, false}, "NumpadAdd": {0x6B, false}, "NumpadSubtract": {0x6D, false},
		"NumpadDecimal": {0x6E, false}, "NumpadDivide": {0x6F, true}, "NumpadEnter": {0x0D, true},
		"NumLock": {0x90, true}, "ScrollLock": {0x91, false},
		"Semicolon": {0xBA, false}, "Equal": {0xBB, false}, "Comma": {0xBC, false}, "Minus": {0xBD, false},
		"Period": {0xBE, false}, "Slash": {0xBF, false}, "Backquote": {0xC0, false},
		"BracketLeft": {0xDB, false}, "Backslash": {0xDC, false}, "BracketRight": {0xDD, false},
		"Quote": {0xDE, false}, "IntlBackslash": {0xE2, false},
		// 한/영, 한자 키
		"Lang1": {0x15, false}, "Lang2": {0x19, false}, "HangulMode": {0x15, false}, "Hanja": {0x19, false},
		"KanaMode": {0x15, false},
	}
	for c := 'A'; c <= 'Z'; c++ {
		m["Key"+string(c)] = vkey{uint16(c), false}
	}
	for d := '0'; d <= '9'; d++ {
		m["Digit"+string(d)] = vkey{uint16(d), false}
		m["Numpad"+string(d)] = vkey{uint16(0x60 + d - '0'), false}
	}
	for i := 1; i <= 24; i++ {
		m["F"+itoa(i)] = vkey{uint16(0x70 + i - 1), false}
	}
	return m
}()
