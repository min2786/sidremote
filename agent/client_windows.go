//go:build windows

package main

// 서비스 모드일 때 로그인한 사용자 화면에 뜨는 트레이 아이콘.
// 실제 원격 제어는 서비스(작업 프로세스)가 하고, 이 아이콘은 상태 표시·설정 열기만 담당.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"fyne.io/systray"
	"golang.org/x/sys/windows"
)

type clientState struct {
	Version   string `json:"version"`
	AgentID   string `json:"agentId"`
	ServerURL string `json:"serverUrl"`
	Connected bool   `json:"connected"`
	Approved  bool   `json:"approved"`
	Latest    string `json:"latest"`
	UpdReq    bool   `json:"updateRequired"`
	Sessions  []any  `json:"sessions"`
}

func settingsURLFile() string { return filepath.Join(machineConfigDir(), "settings.url") }

func readSettingsURL() string {
	b, err := os.ReadFile(settingsURLFile())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func clientAPI(method, path string) (*clientState, error) {
	u := readSettingsURL()
	if u == "" {
		return nil, fmt.Errorf("서비스가 아직 시작되지 않았습니다")
	}
	pu, err := url.Parse(u)
	if err != nil {
		return nil, err
	}
	key := pu.Query().Get("k")
	req, _ := http.NewRequest(method, pu.Scheme+"://"+pu.Host+path, bytes.NewReader([]byte("{}")))
	req.Header.Set("X-Key", key)
	req.Header.Set("Content-Type", "application/json")
	c := &http.Client{Timeout: 4 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var st clientState
	json.NewDecoder(resp.Body).Decode(&st)
	return &st, nil
}

func runTrayClient(openSettings bool) {
	name, _ := windows.UTF16PtrFromString(`Local\SIDRemoteTray`)
	h, err := windows.CreateMutex(nil, false, name)
	// 업데이트 후 다시 뜬 경우: 이전 트레이가 끝날 때까지 잠깐 기다림
	if err != nil && os.Getenv("SIDREMOTE_TRAY_RELAUNCH") == "1" {
		for i := 0; i < 30 && err != nil; i++ {
			if h != 0 {
				windows.CloseHandle(h)
			}
			time.Sleep(200 * time.Millisecond)
			h, err = windows.CreateMutex(nil, false, name)
		}
	}
	os.Unsetenv("SIDREMOTE_TRAY_RELAUNCH")
	if err != nil {
		// 이미 떠 있음 → 설정 화면만 열기
		if u := readSettingsURL(); u != "" {
			openBrowser(u)
		}
		return
	}
	defer windows.CloseHandle(h)

	open := func() {
		for i := 0; i < 20; i++ {
			if u := readSettingsURL(); u != "" {
				openBrowser(u)
				return
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	if openSettings {
		go open()
	}

	systray.Run(func() {
		systray.SetIcon(iconICO)
		systray.SetTitle("SID Remote")
		systray.SetTooltip("SID Remote")
		systray.SetOnTapped(func() { go open() })
		mVer := systray.AddMenuItem("SID Remote "+Version, "")
		mVer.Disable()
		mStatus := systray.AddMenuItem("연결 확인 중...", "")
		mStatus.Disable()
		systray.AddSeparator()
		mSettings := systray.AddMenuItem("설정 열기", "비밀번호·이름 설정")
		mAdmin := systray.AddMenuItem("관리 페이지 열기", "원격 제어 관리 웹페이지")
		mDisconnect := systray.AddMenuItem("원격 연결 모두 끊기", "")
		mUpdate := systray.AddMenuItem("업데이트 확인", "")
		systray.AddSeparator()
		mQuit := systray.AddMenuItem("트레이 아이콘 닫기", "원격 지원은 계속 동작합니다")

		var serverURL string
		badge := false
		refresh := func() {
			st, err := clientAPI("GET", "/api/state")
			if err != nil || st.Version == "" {
				mStatus.SetTitle("원격 지원 서비스 시작 중...")
				systray.SetTooltip("SID Remote - 서비스 시작 중")
				return
			}
			serverURL = st.ServerURL
			// 서비스가 새 버전으로 업데이트됨 → 트레이 아이콘도 새 실행 파일로 다시 띄움
			if st.Version != Version && Version != "dev" && newerThan(st.Version, Version) {
				exe, _ := os.Executable()
				os.Setenv("SIDREMOTE_TRAY_RELAUNCH", "1")
				if err := startDetached(exe, "--tray"); err == nil {
					systray.Quit()
					os.Exit(0)
				}
			}
			status := "서버 연결 끊김"
			if st.Connected {
				status = "서버 연결됨 (ID " + st.AgentID + ")"
				if !st.Approved {
					status = "관리자 승인 대기 중"
				}
			}
			if st.UpdReq {
				status = "업데이트 필요 (원격 접속 불가)"
			}
			if n := len(st.Sessions); n > 0 {
				status = fmt.Sprintf("원격 제어 중 (%d명)", n)
			}
			mStatus.SetTitle(status)
			systray.SetTooltip("SID Remote - " + status)
			if (st.Latest != "" && newerThan(st.Latest, st.Version)) || st.UpdReq {
				if st.Latest == "" {
					st.Latest = "최신"
				}
				if !badge {
					systray.SetIcon(iconUpdateICO)
					badge = true
				}
				mUpdate.SetTitle("새 버전 " + st.Latest + " 설치")
			} else {
				if badge {
					systray.SetIcon(iconICO)
					badge = false
				}
				mUpdate.SetTitle("업데이트 확인")
			}
		}
		go func() {
			refresh()
			t := time.NewTicker(2 * time.Second)
			for {
				select {
				case <-t.C:
					refresh()
				case <-mSettings.ClickedCh:
					go open()
				case <-mAdmin.ClickedCh:
					if serverURL != "" {
						openBrowser(strings.TrimRight(serverURL, "/") + "/")
					}
				case <-mDisconnect.ClickedCh:
					clientAPI("POST", "/api/disconnect")
				case <-mUpdate.ClickedCh:
					clientAPI("POST", "/api/update")
					go open()
				case <-mQuit.ClickedCh:
					systray.Quit()
					return
				}
			}
		}()
	}, func() {})
}

// ---------- 사용자 모드 → 전체 기능(서비스) 설치 ----------
// 최신 설치파일을 내려받아 관리자 권한으로 실행 (이 컴퓨터에서 '예'를 눌러야 함)
func installFull() error {
	rel, err := latestRelease()
	if err != nil {
		return err
	}
	var setupURL string
	for _, a := range rel.Assets {
		if a.Name == "SIDRemote-Setup.exe" {
			setupURL = a.URL
		}
	}
	if setupURL == "" {
		return fmt.Errorf("설치파일을 찾을 수 없습니다")
	}
	resp, err := httpClient.Get(setupURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	p := filepath.Join(os.TempDir(), "SIDRemote-Setup.exe")
	f, err := os.Create(p)
	if err != nil {
		return err
	}
	if _, err := f.ReadFrom(resp.Body); err != nil {
		f.Close()
		return err
	}
	f.Close()
	verb, _ := syscall.UTF16PtrFromString("runas")
	file, _ := syscall.UTF16PtrFromString(p)
	args, _ := syscall.UTF16PtrFromString("/SILENT /NORESTART")
	shell32 := windows.NewLazySystemDLL("shell32.dll")
	r, _, _ := shell32.NewProc("ShellExecuteW").Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)), uintptr(unsafe.Pointer(args)), 0, 1)
	if r <= 32 {
		return fmt.Errorf("설치가 취소되었습니다")
	}
	log.Printf("full install launched")
	return nil
}
