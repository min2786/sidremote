//go:build windows

package main

// 원격 접속 중 표시: 모든 모니터 가장자리에 연두색 테두리 + 주 모니터 시계 위에 "원격 접속 중" 상자.
// 클릭은 그대로 통과하고, 화면 캡처에서는 제외되어 제어하는 쪽 화면에는 보이지 않음.

import (
	"log"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	pRegisterClassExW         = user32.NewProc("RegisterClassExW")
	pCreateWindowExW          = user32.NewProc("CreateWindowExW")
	pDestroyWindow            = user32.NewProc("DestroyWindow")
	pDefWindowProcW           = user32.NewProc("DefWindowProcW")
	pGetMessageW              = user32.NewProc("GetMessageW")
	pTranslateMessage         = user32.NewProc("TranslateMessage")
	pDispatchMessageW         = user32.NewProc("DispatchMessageW")
	pPostMessageW             = user32.NewProc("PostMessageW")
	pShowWindow               = user32.NewProc("ShowWindow")
	pSetWindowPos             = user32.NewProc("SetWindowPos")
	pSetLayeredWindowAttrs    = user32.NewProc("SetLayeredWindowAttributes")
	pSetWindowDisplayAffinity = user32.NewProc("SetWindowDisplayAffinity")
	pSetWindowRgn             = user32.NewProc("SetWindowRgn")
	pBeginPaint               = user32.NewProc("BeginPaint")
	pEndPaint                 = user32.NewProc("EndPaint")
	pDrawTextW                = user32.NewProc("DrawTextW")
	pGetDpiForSystem          = user32.NewProc("GetDpiForSystem")
	pSetTimer                 = user32.NewProc("SetTimer")
	pGetModuleHandleW         = kernel32.NewProc("GetModuleHandleW")

	pCreateSolidBrush      = gdi32.NewProc("CreateSolidBrush")
	pCreateFontW           = gdi32.NewProc("CreateFontW")
	pSetTextColor          = gdi32.NewProc("SetTextColor")
	pSetBkMode             = gdi32.NewProc("SetBkMode")
	pGetTextExtentPoint32W = gdi32.NewProc("GetTextExtentPoint32W")
	pCreateRoundRectRgn    = gdi32.NewProc("CreateRoundRectRgn")
)

const (
	wmDestroy       = 0x0002
	wmPaint         = 0x000F
	wmNCHitTest     = 0x0084
	wmTimer         = 0x0113
	wmDisplayChange = 0x007E
	wmApp           = 0x8000

	wsPopup         = 0x80000000
	wsExTopmost     = 0x00000008
	wsExTransparent = 0x00000020
	wsExToolWindow  = 0x00000080
	wsExLayered     = 0x00080000
	wsExNoActivate  = 0x08000000

	swpNoMove     = 0x0002
	swpNoSize     = 0x0001
	swpNoActivate = 0x0010
	swpShowWindow = 0x0040

	htTransparent = ^uintptr(0) // -1

	// 색상 (COLORREF = 0x00BBGGRR) — 로고 연두색
	colBorder     = 0x003FC68C // #8CC63F
	colBadge      = 0x002ED2A8 // #A8D22E
	colText       = 0x00072A1F // #1F2A07
	colNotice     = 0x00312D2B // #2B2D31 (알림 바탕)
	colNoticeText = 0x002ED2A8

	badgeText = "원격 접속 중"
)

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type winMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
	_       uint32
}

type paintStruct struct {
	Hdc         uintptr
	Erase       int32
	RcPaint     winRect
	Restore     int32
	IncUpdate   int32
	RgbReserved [32]byte
}

type overlayState struct {
	once       sync.Once
	notice     uintptr
	noticeText string
	ctl        uintptr // 제어용 메시지 창
	windows    []uintptr
	badge      uintptr
	font       uintptr
	visible    bool
	want       bool
	mu         sync.Mutex
}

var ov overlayState

const (
	msgOverlaySet    = wmApp + 1
	msgOverlayNotice = wmApp + 2
)

// overlayNotify: 시계 위에 잠깐 알림 표시 (seconds 초 후 사라짐, 클릭 통과)
func overlayNotify(text string, seconds int) {
	ov.once.Do(func() {
		ready := make(chan struct{})
		go overlayThread(ready)
		<-ready
	})
	ov.mu.Lock()
	ov.noticeText = text
	ctl := ov.ctl
	ov.mu.Unlock()
	if ctl != 0 {
		pPostMessageW.Call(ctl, msgOverlayNotice, uintptr(seconds), 0)
	}
}

// overlaySet: 원격 접속 표시 켜기/끄기 (어느 스레드에서 호출해도 됨)
func overlaySet(on bool) {
	ov.once.Do(func() {
		ready := make(chan struct{})
		go overlayThread(ready)
		<-ready
	})
	ov.mu.Lock()
	ov.want = on
	ctl := ov.ctl
	ov.mu.Unlock()
	if ctl != 0 {
		pPostMessageW.Call(ctl, msgOverlaySet, 0, 0)
	}
}

func overlayThread(ready chan struct{}) {
	runtime.LockOSThread()
	defer func() {
		if r := recover(); r != nil {
			log.Printf("overlay panic: %v", r)
		}
	}()
	hInst, _, _ := pGetModuleHandleW.Call(0)
	brush, _, _ := pCreateSolidBrush.Call(colBorder)
	badgeBrush, _, _ := pCreateSolidBrush.Call(colBadge)
	noticeBrush, _, _ := pCreateSolidBrush.Call(colNotice)
	cls, _ := windows.UTF16PtrFromString("SIDRemoteOverlay")
	badgeCls, _ := windows.UTF16PtrFromString("SIDRemoteBadge")
	noticeCls, _ := windows.UTF16PtrFromString("SIDRemoteNotice")
	proc := syscall.NewCallback(overlayWndProc)
	for _, c := range []struct {
		name  *uint16
		brush uintptr
	}{{cls, brush}, {badgeCls, badgeBrush}, {noticeCls, noticeBrush}} {
		wc := wndClassEx{WndProc: proc, Instance: hInst, Background: c.brush, ClassName: c.name}
		wc.Size = uint32(unsafe.Sizeof(wc))
		pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	}
	// HWND_MESSAGE(-3) 부모 → 화면에 안 보이는 제어용 창
	ctl, _, _ := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), 0, 0, 0, 0, 0, 0, ^uintptr(2), 0, hInst, 0)
	ov.mu.Lock()
	ov.ctl = ctl
	ov.mu.Unlock()
	close(ready)

	var m winMsg
	for {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func overlayWndProc(hwnd, msg, wp, lp uintptr) uintptr {
	switch msg {
	case msgOverlaySet:
		ov.mu.Lock()
		want := ov.want
		ov.mu.Unlock()
		if want && !ov.visible {
			overlayCreate()
			pSetTimer.Call(hwnd, 1, 2000, 0)
		} else if !want && ov.visible {
			overlayDestroy()
		}
		return 0
	case msgOverlayNotice:
		noticeShow(int(wp))
		pSetTimer.Call(hwnd, 2, uintptr(int(wp)*1000), 0)
		return 0
	case wmTimer:
		if wp == 2 {
			pKillTimer.Call(hwnd, 2)
			if ov.notice != 0 {
				pDestroyWindow.Call(ov.notice)
				ov.notice = 0
			}
			return 0
		}
		// 다른 '항상 위' 창에 가려지지 않도록 주기적으로 맨 위로
		if ov.visible {
			for _, w := range ov.windows {
				pSetWindowPos.Call(w, ^uintptr(0), 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
			}
		}
		return 0
	case wmDisplayChange:
		if ov.visible {
			overlayDestroy()
			overlayCreate()
		}
		return 0
	case wmNCHitTest:
		if hwnd != ov.ctl {
			return htTransparent
		}
	case wmPaint:
		if hwnd == ov.notice {
			var ps paintStruct
			hdc, _, _ := pBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
			pSelectObject.Call(hdc, ov.font)
			pSetBkMode.Call(hdc, 1)
			pSetTextColor.Call(hdc, colNoticeText)
			ov.mu.Lock()
			t, _ := windows.UTF16FromString(ov.noticeText)
			ov.mu.Unlock()
			var cr winRect
			getClientRect(hwnd, &cr)
			pDrawTextW.Call(hdc, uintptr(unsafe.Pointer(&t[0])), uintptr(len(t)-1), uintptr(unsafe.Pointer(&cr)), 0x1|0x4|0x20)
			pEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
			return 0
		}
		if hwnd == ov.badge {
			var ps paintStruct
			hdc, _, _ := pBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
			pSelectObject.Call(hdc, ov.font)
			pSetBkMode.Call(hdc, 1) // TRANSPARENT
			pSetTextColor.Call(hdc, colText)
			t, _ := windows.UTF16FromString(badgeText)
			var cr winRect
			getClientRect(hwnd, &cr)
			pDrawTextW.Call(hdc, uintptr(unsafe.Pointer(&t[0])), uintptr(len(t)-1), uintptr(unsafe.Pointer(&cr)), 0x1|0x4|0x20) // CENTER|VCENTER|SINGLELINE
			pEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
			return 0
		}
	}
	r, _, _ := pDefWindowProcW.Call(hwnd, msg, wp, lp)
	return r
}

var pGetClientRect = user32.NewProc("GetClientRect")

func getClientRect(h uintptr, r *winRect) { pGetClientRect.Call(h, uintptr(unsafe.Pointer(r))) }

func dpiScale(v int) int {
	dpi := uintptr(96)
	if pGetDpiForSystem.Find() == nil {
		dpi, _, _ = pGetDpiForSystem.Call()
	}
	return (v*int(dpi) + 48) / 96
}

func makeOverlayWindow(class string, x, y, w, h int) uintptr {
	hInst, _, _ := pGetModuleHandleW.Call(0)
	cls, _ := windows.UTF16PtrFromString(class)
	ex := uintptr(wsExTopmost | wsExTransparent | wsExToolWindow | wsExLayered | wsExNoActivate)
	hwnd, _, _ := pCreateWindowExW.Call(ex, uintptr(unsafe.Pointer(cls)), 0, wsPopup,
		uintptr(int32(x)), uintptr(int32(y)), uintptr(w), uintptr(h), 0, 0, hInst, 0)
	if hwnd == 0 {
		return 0
	}
	pSetLayeredWindowAttrs.Call(hwnd, 0, 255, 0x2) // LWA_ALPHA, 불투명
	// 화면 캡처에서 제외 (Windows 10 2004 이상) → 제어하는 쪽 화면에는 안 보임
	pSetWindowDisplayAffinity.Call(hwnd, 0x11)
	pShowWindow.Call(hwnd, 4) // SW_SHOWNOACTIVATE
	pSetWindowPos.Call(hwnd, ^uintptr(0), 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpShowWindow)
	ov.windows = append(ov.windows, hwnd)
	return hwnd
}

func overlayCreate() {
	ov.visible = true
	t := dpiScale(2) // 테두리 두께 2px (화면 배율 반영)
	if t < 2 {
		t = 2
	}
	ovThick = t
	ovPrimaryWork = winRect{}
	pEnumDisplayMonitors.Call(0, 0, ovEnumCB, 0)
	primaryWork := ovPrimaryWork

	// 시계 위 표시 상자 (주 모니터 작업 영역 오른쪽 아래)
	if ov.font == 0 {
		face, _ := windows.UTF16PtrFromString("Malgun Gothic")
		ov.font, _, _ = pCreateFontW.Call(uintptr(-int32(dpiScale(14))), 0, 0, 0, 700, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(face)))
	}
	tw, th := measureText(badgeText)
	bw := tw + dpiScale(28)
	bh := th + dpiScale(14)
	margin := dpiScale(10)
	bx := int(primaryWork.Right) - bw - margin
	by := int(primaryWork.Bottom) - bh - margin
	ov.badge = makeOverlayWindow("SIDRemoteBadge", bx, by, bw, bh)
	if ov.badge != 0 {
		rad := dpiScale(12)
		rgn, _, _ := pCreateRoundRectRgn.Call(0, 0, uintptr(bw+1), uintptr(bh+1), uintptr(rad), uintptr(rad))
		pSetWindowRgn.Call(ov.badge, rgn, 1)
	}
	log.Printf("overlay on")
}

var (
	ovThick       int
	ovPrimaryWork winRect
	// 콜백은 한 번만 만들어 재사용 (매번 만들면 콜백 슬롯이 고갈됨)
	ovEnumCB = syscall.NewCallback(func(hMon, hdc, lprc, lparam uintptr) uintptr {
		var mi monitorInfo
		mi.CbSize = uint32(unsafe.Sizeof(mi))
		if r, _, _ := pGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi))); r == 0 {
			return 1
		}
		m := mi.RcMonitor
		t := ovThick
		x, y, w, h := int(m.Left), int(m.Top), int(m.Right-m.Left), int(m.Bottom-m.Top)
		makeOverlayWindow("SIDRemoteOverlay", x, y, w, t)     // 위
		makeOverlayWindow("SIDRemoteOverlay", x, y+h-t, w, t) // 아래
		makeOverlayWindow("SIDRemoteOverlay", x, y, t, h)     // 왼쪽
		makeOverlayWindow("SIDRemoteOverlay", x+w-t, y, t, h) // 오른쪽
		if mi.DwFlags&1 != 0 {
			ovPrimaryWork = mi.RcWork
		}
		return 1
	})
)

var pKillTimer = user32.NewProc("KillTimer")

// 시계 위 알림 창 (접속 중 표시가 있으면 그 위에)
func noticeShow(seconds int) {
	if ov.notice != 0 {
		pDestroyWindow.Call(ov.notice)
		ov.notice = 0
	}
	if ov.font == 0 {
		face, _ := windows.UTF16PtrFromString("Malgun Gothic")
		ov.font, _, _ = pCreateFontW.Call(uintptr(-int32(dpiScale(14))), 0, 0, 0, 700, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(face)))
	}
	// 주 모니터 작업 영역
	var work winRect
	pSystemParametersInfoW.Call(0x0030 /* SPI_GETWORKAREA */, 0, uintptr(unsafe.Pointer(&work)), 0)
	ov.mu.Lock()
	text := ov.noticeText
	ov.mu.Unlock()
	tw, th := measureText(text)
	w := tw + dpiScale(32)
	h := th + dpiScale(18)
	margin := dpiScale(10)
	x := int(work.Right) - w - margin
	y := int(work.Bottom) - h - margin
	if ov.badge != 0 {
		y -= th + dpiScale(14) + dpiScale(8) // 접속 중 상자 위로
	}
	before := len(ov.windows)
	ov.notice = makeOverlayWindow("SIDRemoteNotice", x, y, w, h)
	ov.windows = ov.windows[:before] // 접속 표시 창 목록과는 따로 관리
	if ov.notice != 0 {
		rad := dpiScale(12)
		rgn, _, _ := pCreateRoundRectRgn.Call(0, 0, uintptr(w+1), uintptr(h+1), uintptr(rad), uintptr(rad))
		pSetWindowRgn.Call(ov.notice, rgn, 1)
	}
}

var pSystemParametersInfoW = user32.NewProc("SystemParametersInfoW")

func measureText(s string) (int, int) {
	hdc, _, _ := pGetDC.Call(0)
	defer pReleaseDC.Call(0, hdc)
	old, _, _ := pSelectObject.Call(hdc, ov.font)
	defer pSelectObject.Call(hdc, old)
	t, _ := windows.UTF16FromString(s)
	var sz struct{ CX, CY int32 }
	pGetTextExtentPoint32W.Call(hdc, uintptr(unsafe.Pointer(&t[0])), uintptr(len(t)-1), uintptr(unsafe.Pointer(&sz)))
	return int(sz.CX), int(sz.CY)
}

func overlayDestroy() {
	for _, w := range ov.windows {
		pDestroyWindow.Call(w)
	}
	ov.windows = nil
	ov.badge = 0
	ov.visible = false
	log.Printf("overlay off")
}
