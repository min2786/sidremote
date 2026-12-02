//go:build windows

package main

import (
	"errors"
	"sort"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")

	pGetDC                         = user32.NewProc("GetDC")
	pReleaseDC                     = user32.NewProc("ReleaseDC")
	pGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	pEnumDisplayMonitors           = user32.NewProc("EnumDisplayMonitors")
	pGetMonitorInfoW               = user32.NewProc("GetMonitorInfoW")
	pSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	pSetProcessDPIAware            = user32.NewProc("SetProcessDPIAware")
	pOpenInputDesktop              = user32.NewProc("OpenInputDesktop")
	pSetThreadDesktop              = user32.NewProc("SetThreadDesktop")
	pCloseDesktop                  = user32.NewProc("CloseDesktop")

	pCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	pCreateDIBSection   = gdi32.NewProc("CreateDIBSection")
	pSelectObject       = gdi32.NewProc("SelectObject")
	pDeleteObject       = gdi32.NewProc("DeleteObject")
	pDeleteDC           = gdi32.NewProc("DeleteDC")
	pBitBlt             = gdi32.NewProc("BitBlt")
	pGdiFlush           = gdi32.NewProc("GdiFlush")
)

const (
	smXVirtual  = 76
	smYVirtual  = 77
	smCXVirtual = 78
	smCYVirtual = 79
	srcCopy     = 0x00CC0020
)

func setupDPI() {
	// PER_MONITOR_AWARE_V2 = -4 → 물리 픽셀 좌표 사용 (배율 125%/150% 모니터에서도 정확)
	if pSetProcessDpiAwarenessContext.Find() == nil {
		r, _, _ := pSetProcessDpiAwarenessContext.Call(^uintptr(3))
		if r != 0 {
			return
		}
	}
	pSetProcessDPIAware.Call()
}

func gsm(i int) int {
	r, _, _ := pGetSystemMetrics.Call(uintptr(i))
	return int(int32(r))
}

func virtualRect() Rect {
	return Rect{gsm(smXVirtual), gsm(smYVirtual), gsm(smCXVirtual), gsm(smCYVirtual)}
}

type winRect struct{ Left, Top, Right, Bottom int32 }
type monitorInfo struct {
	CbSize    uint32
	RcMonitor winRect
	RcWork    winRect
	DwFlags   uint32
}

var enumCB = syscall.NewCallback(func(hMon, hdc, lprc, lparam uintptr) uintptr {
	list := (*[]Monitor)(unsafe.Pointer(lparam))
	var mi monitorInfo
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	r, _, _ := pGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi)))
	if r != 0 {
		rc := mi.RcMonitor
		*list = append(*list, Monitor{
			Rect:    Rect{int(rc.Left), int(rc.Top), int(rc.Right - rc.Left), int(rc.Bottom - rc.Top)},
			Primary: mi.DwFlags&1 != 0,
		})
	}
	return 1
})

func enumMonitors() []Monitor {
	var list []Monitor
	pEnumDisplayMonitors.Call(0, 0, enumCB, uintptr(unsafe.Pointer(&list)))
	// 왼쪽→오른쪽, 위→아래 순서로 1, 2, 3...
	sort.Slice(list, func(i, j int) bool {
		if list[i].X != list[j].X {
			return list[i].X < list[j].X
		}
		return list[i].Y < list[j].Y
	})
	return list
}

type bitmapInfoHeader struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type gdiCapturer struct {
	desk  deskTracker
	n     int
	memDC uintptr
	bmp   uintptr
	old   uintptr
	bits  unsafe.Pointer
	w, h  int
}

func newCapturer() capturer { return &gdiCapturer{} }

func (c *gdiCapturer) release() {
	desk, n := c.desk, c.n
	defer func() { c.desk, c.n = desk, n }()
	if c.memDC != 0 {
		if c.old != 0 {
			pSelectObject.Call(c.memDC, c.old)
		}
		pDeleteDC.Call(c.memDC)
	}
	if c.bmp != 0 {
		pDeleteObject.Call(c.bmp)
	}
	*c = gdiCapturer{}
}

func (c *gdiCapturer) Close() { c.release() }

// 잠금화면/UAC 등으로 입력 데스크톱이 바뀌면 따라감
func attachInputDesktop() {
	h, _, _ := pOpenInputDesktop.Call(0, 0, 0x10000000) // GENERIC_ALL
	if h != 0 {
		pSetThreadDesktop.Call(h)
		pCloseDesktop.Call(h)
	}
}

func (c *gdiCapturer) Grab(r Rect) ([]byte, int, error) {
	if r.W <= 0 || r.H <= 0 {
		return nil, 0, errors.New("empty rect")
	}
	// 잠금 화면·UAC 로 바뀌었는지 확인 (서비스 모드)
	c.n++
	if machineMode && c.n%3 == 0 && c.desk.sync() {
		c.release()
	}
	screen, _, _ := pGetDC.Call(0)
	if screen == 0 {
		c.desk.sync()
		return nil, 0, errors.New("GetDC failed")
	}
	defer pReleaseDC.Call(0, screen)

	if c.w != r.W || c.h != r.H || c.memDC == 0 {
		c.release()
		dc, _, _ := pCreateCompatibleDC.Call(screen)
		if dc == 0 {
			return nil, 0, errors.New("CreateCompatibleDC failed")
		}
		bi := bitmapInfoHeader{BiWidth: int32(r.W), BiHeight: -int32(r.H), BiPlanes: 1, BiBitCount: 32}
		bi.BiSize = uint32(unsafe.Sizeof(bi))
		var bits unsafe.Pointer
		bmp, _, _ := pCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
		if bmp == 0 {
			pDeleteDC.Call(dc)
			return nil, 0, errors.New("CreateDIBSection failed")
		}
		old, _, _ := pSelectObject.Call(dc, bmp)
		c.memDC, c.bmp, c.old, c.bits, c.w, c.h = dc, bmp, old, bits, r.W, r.H
	}
	ok, _, _ := pBitBlt.Call(c.memDC, 0, 0, uintptr(r.W), uintptr(r.H), screen, uintptr(int32(r.X)), uintptr(int32(r.Y)), srcCopy)
	if ok == 0 {
		c.desk.sync()
		return nil, 0, errors.New("BitBlt failed")
	}
	pGdiFlush.Call()
	stride := r.W * 4
	return unsafe.Slice((*byte)(c.bits), stride*r.H), stride, nil
}
