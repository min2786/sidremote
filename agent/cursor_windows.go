//go:build windows

package main

// 원격 컴퓨터의 마우스 커서 모양을 알아내서 브라우저 쪽 커서를 같은 모양으로 바꿈
// (글자 입력 I자, 링크 손가락, 크기 조절 화살표, 기다림 등)

import "unsafe"

var (
	pGetCursorInfo = user32.NewProc("GetCursorInfo")
	pLoadCursorW   = user32.NewProc("LoadCursorW")
)

type cursorInfo struct {
	CbSize  uint32
	Flags   uint32
	HCursor uintptr
	X, Y    int32
}

var cursorMap = func() map[uintptr]string {
	m := map[uintptr]string{}
	for id, css := range map[uintptr]string{
		32512: "default", 32513: "text", 32514: "wait", 32515: "crosshair",
		32642: "nwse-resize", 32643: "nesw-resize", 32644: "ew-resize", 32645: "ns-resize",
		32646: "move", 32648: "not-allowed", 32649: "pointer", 32650: "progress", 32651: "help",
	} {
		h, _, _ := pLoadCursorW.Call(0, id)
		if h != 0 {
			m[h] = css
		}
	}
	return m
}()

func cursorName() string {
	var ci cursorInfo
	ci.CbSize = uint32(unsafe.Sizeof(ci))
	if r, _, _ := pGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r == 0 {
		return "default"
	}
	if c, ok := cursorMap[ci.HCursor]; ok {
		return c
	}
	return "default" // 프로그램 고유 커서는 기본 화살표로
}
