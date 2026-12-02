//go:build windows

package main

import (
	"sync"
	"unsafe"
)

var (
	pSendInput      = user32.NewProc("SendInput")
	pMapVirtualKeyW = user32.NewProc("MapVirtualKeyW")
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	mMove       = 0x0001
	mLeftDown   = 0x0002
	mLeftUp     = 0x0004
	mRightDown  = 0x0008
	mRightUp    = 0x0010
	mMiddleDown = 0x0020
	mMiddleUp   = 0x0040
	mXDown      = 0x0080
	mXUp        = 0x0100
	mWheel      = 0x0800
	mHWheel     = 0x1000
	mVirtual    = 0x4000
	mAbsolute   = 0x8000

	kExtended = 0x0001
	kKeyUp    = 0x0002
)

type mouseInput struct {
	Typ       uint32
	_         uint32
	Dx, Dy    int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	_         uint32
	Extra     uintptr
}

type keybdInput struct {
	Typ   uint32
	_     uint32
	Vk    uint16
	Scan  uint16
	Flags uint32
	Time  uint32
	_     uint32
	Extra uintptr
	_     [8]byte
}

func sendMouse(dx, dy int32, data uint32, flags uint32) {
	onInputThread(func() {
		in := mouseInput{Typ: inputMouse, Dx: dx, Dy: dy, MouseData: data, Flags: flags}
		pSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	})
}

func sendKey(vk uint16, up bool, ext bool) {
	onInputThread(func() { sendKeyNow(vk, up, ext) })
}

func sendKeyNow(vk uint16, up bool, ext bool) {
	scan, _, _ := pMapVirtualKeyW.Call(uintptr(vk), 0)
	var f uint32
	if up {
		f |= kKeyUp
	}
	if ext {
		f |= kExtended
	}
	in := keybdInput{Typ: inputKeyboard, Vk: vk, Scan: uint16(scan), Flags: f}
	pSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

type InputState struct {
	mu      sync.Mutex
	keys    map[string]bool
	buttons map[int]bool
}

func newInputState() *InputState {
	return &InputState{keys: map[string]bool{}, buttons: map[int]bool{}}
}

// x, y: 현재 보고 있는 영역 안에서의 0~1 비율
func (s *InputState) MouseMove(r Rect, x, y float64) {
	v := virtualRect()
	if v.W <= 1 || v.H <= 1 {
		return
	}
	x = clamp01(x)
	y = clamp01(y)
	px := float64(r.X) + x*float64(r.W-1)
	py := float64(r.Y) + y*float64(r.H-1)
	nx := int32((px - float64(v.X)) * 65535 / float64(v.W-1))
	ny := int32((py - float64(v.Y)) * 65535 / float64(v.H-1))
	sendMouse(nx, ny, 0, mMove|mAbsolute|mVirtual)
}

func (s *InputState) MouseButton(b int, down bool) {
	s.mu.Lock()
	s.buttons[b] = down
	s.mu.Unlock()
	var f, data uint32
	switch b {
	case 0:
		f = pick(down, mLeftDown, mLeftUp)
	case 1:
		f = pick(down, mMiddleDown, mMiddleUp)
	case 2:
		f = pick(down, mRightDown, mRightUp)
	case 3:
		f, data = pick(down, mXDown, mXUp), 1
	case 4:
		f, data = pick(down, mXDown, mXUp), 2
	default:
		return
	}
	sendMouse(0, 0, data, f)
}

func (s *InputState) Wheel(dx, dy float64) {
	if dy != 0 {
		sendMouse(0, 0, uint32(int32(-dy)), mWheel)
	}
	if dx != 0 {
		sendMouse(0, 0, uint32(int32(dx)), mHWheel)
	}
}

func (s *InputState) Key(code string, down bool) {
	k, ok := keyMap[code]
	if !ok {
		return
	}
	s.mu.Lock()
	if down {
		s.keys[code] = true
	} else {
		delete(s.keys, code)
	}
	s.mu.Unlock()
	sendKey(k.vk, !down, k.ext)
}

func (s *InputState) ReleaseAll() {
	s.mu.Lock()
	keys := s.keys
	btns := s.buttons
	s.keys = map[string]bool{}
	s.buttons = map[int]bool{}
	s.mu.Unlock()
	for code := range keys {
		if k, ok := keyMap[code]; ok {
			sendKey(k.vk, true, k.ext)
		}
	}
	for b, d := range btns {
		if d {
			s.MouseButton(b, false)
		}
	}
}

func pick(c bool, a, b uint32) uint32 {
	if c {
		return a
	}
	return b
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
