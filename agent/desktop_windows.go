//go:build windows

package main

// 잠금 화면·로그인 화면·UAC 확인 창은 별도의 '보안 데스크톱'에 그려짐.
// 캡처·입력 스레드를 지금 입력을 받는 데스크톱으로 옮겨 붙여야 보이고 조작됨 (SYSTEM 권한 필요).

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	pGetUserObjectInformationW = user32.NewProc("GetUserObjectInformationW")
	pGetThreadDesktop          = user32.NewProc("GetThreadDesktop")
	pGetCurrentThreadId        = kernel32.NewProc("GetCurrentThreadId")
)

func desktopName(h uintptr) string {
	var buf [256]uint16
	var need uint32
	r, _, _ := pGetUserObjectInformationW.Call(h, 2 /* UOI_NAME */, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&need)))
	if r == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:])
}

// 스레드별 데스크톱 추적 (LockOSThread 된 고루틴에서만 사용)
type deskTracker struct {
	h    uintptr
	name string
}

// 입력 데스크톱이 바뀌었으면 이 스레드를 옮김. 옮겼으면 true
func (t *deskTracker) sync() bool {
	h, _, _ := pOpenInputDesktop.Call(0, 0, 0x10000000) // GENERIC_ALL
	if h == 0 {
		return false // 권한 없음 (사용자 모드) → 그대로
	}
	name := desktopName(h)
	if t.name == "" {
		cur, _, _ := pGetThreadDesktop.Call(func() uintptr { r, _, _ := pGetCurrentThreadId.Call(); return r }())
		t.name = desktopName(cur)
	}
	if name == t.name {
		pCloseDesktop.Call(h)
		return false
	}
	if r, _, _ := pSetThreadDesktop.Call(h); r == 0 {
		pCloseDesktop.Call(h)
		return false
	}
	if t.h != 0 {
		pCloseDesktop.Call(t.h)
	}
	t.h, t.name = h, name
	return true
}

// ---------- 입력 전용 스레드 ----------
var inputCh = func() chan func() {
	ch := make(chan func(), 512)
	go func() {
		runtime.LockOSThread()
		var t deskTracker
		for fn := range ch {
			t.sync()
			fn()
		}
	}()
	return ch
}()

func onInputThread(fn func()) {
	select {
	case inputCh <- fn:
	default: // 밀리면 버림 (마우스 이동 등)
	}
}

// ---------- 폴더·드라이브 ----------
// 서비스 모드(SYSTEM)일 때는 화면에 로그인한 사용자의 폴더를 써야 함
func consoleUserToken() (windows.Token, bool) {
	if !machineMode {
		return 0, false
	}
	var tok windows.Token
	if err := windows.WTSQueryUserToken(activeSession(), &tok); err != nil {
		return 0, false
	}
	return tok, true
}

func knownFolder(id *windows.KNOWNFOLDERID) string {
	if tok, ok := consoleUserToken(); ok {
		defer tok.Close()
		p, err := tok.KnownFolderPath(id, 0)
		if err == nil {
			return p
		}
		return ""
	}
	p, err := windows.KnownFolderPath(id, 0)
	if err != nil {
		return ""
	}
	return p
}

type place struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func userPlaces() []place {
	var out []place
	for _, f := range []struct {
		n  string
		id *windows.KNOWNFOLDERID
	}{
		{"바탕 화면", windows.FOLDERID_Desktop},
		{"다운로드", windows.FOLDERID_Downloads},
		{"문서", windows.FOLDERID_Documents},
		{"사진", windows.FOLDERID_Pictures},
	} {
		if p := knownFolder(f.id); p != "" {
			out = append(out, place{f.n, p})
		}
	}
	return out
}

func listDrives() []string {
	buf := make([]uint16, 256)
	n, err := windows.GetLogicalDriveStrings(uint32(len(buf)), &buf[0])
	if err != nil {
		return nil
	}
	var out []string
	start := 0
	for i := 0; i < int(n); i++ {
		if buf[i] == 0 {
			if i > start {
				out = append(out, windows.UTF16ToString(buf[start:i]))
			}
			start = i + 1
		}
	}
	return out
}

func defaultReceiveDir() string {
	d := knownFolder(windows.FOLDERID_Desktop)
	if d == "" {
		d = os.TempDir()
	}
	return filepath.Join(d, "SID Remote 받은 파일")
}

// ---------- 다시 시작 ----------
func rebootSystem(force bool) error {
	args := []string{"/r", "/t", "5", "/d", "p:0:0", "/c", "SID Remote: 원격 관리자가 컴퓨터를 다시 시작합니다."}
	if force {
		args = append(args, "/f")
	}
	cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "shutdown.exe"), args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if len(out) > 0 {
			return errors.New(string(out))
		}
		return err
	}
	return nil
}
