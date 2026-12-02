//go:build windows

package main

import (
	"fmt"
	"strings"
	"time"

	"fyne.io/systray"
)

func runTray(a *App) {
	systray.Run(func() {
		systray.SetIcon(iconICO)
		systray.SetTitle("SID Remote")
		systray.SetTooltip("SID Remote")
		systray.SetOnTapped(func() { openBrowser(a.settingsURL) })

		mVer := systray.AddMenuItem("SID Remote "+Version, "")
		mVer.Disable()
		mStatus := systray.AddMenuItem("서버 연결 중...", "")
		mStatus.Disable()
		systray.AddSeparator()
		mSettings := systray.AddMenuItem("설정 열기", "비밀번호·이름 설정")
		mAdmin := systray.AddMenuItem("관리 페이지 열기", "원격 제어 관리 웹페이지")
		mDisconnect := systray.AddMenuItem("원격 연결 모두 끊기", "")
		mUpdate := systray.AddMenuItem("업데이트 확인", "")
		mAuto := systray.AddMenuItemCheckbox("Windows 시작 시 자동 실행", "", autostartEnabled())
		systray.AddSeparator()
		mQuit := systray.AddMenuItem("종료", "")

		badge := false
		refresh := func() {
			if v := a.UpdateAvailable(); v != "" || a.hub.updateRequired.Load() {
				if v == "" {
					v = "최신"
				}
				if !badge {
					systray.SetIcon(iconUpdateICO)
					badge = true
				}
				mUpdate.SetTitle("새 버전 " + v + " 설치")
			} else {
				if badge {
					systray.SetIcon(iconICO)
					badge = false
				}
				mUpdate.SetTitle("업데이트 확인")
			}
			n := a.hub.ActiveCount()
			status := "서버 연결 끊김"
			if a.hub.connected.Load() {
				if a.hub.approved.Load() {
					status = "서버 연결됨 (ID " + getConfig().AgentID + ")"
				} else {
					status = "관리자 승인 대기 중"
				}
			}
			if a.hub.updateRequired.Load() {
				status = "업데이트 필요 (원격 접속 불가)"
			}
			if n > 0 {
				status = fmt.Sprintf("원격 제어 중 (%d명)", n)
				systray.SetTooltip(fmt.Sprintf("SID Remote - 원격 제어 중 (%d명)", n))
			} else {
				systray.SetTooltip("SID Remote - " + status)
			}
			mStatus.SetTitle(status)
		}
		go func() {
			t := time.NewTicker(2 * time.Second)
			for {
				select {
				case <-t.C:
					refresh()
				case <-sessionsChanged:
					refresh()
				case <-mSettings.ClickedCh:
					openBrowser(a.settingsURL)
				case <-mAdmin.ClickedCh:
					openBrowser(strings.TrimRight(getConfig().ServerURL, "/") + "/")
				case <-mDisconnect.ClickedCh:
					a.DisconnectAll()
				case <-mUpdate.ClickedCh:
					go a.CheckUpdate(updLocal)
					openBrowser(a.settingsURL) // 진행 상황 표시
				case <-mAuto.ClickedCh:
					on := !mAuto.Checked()
					if setAutostart(on) == nil {
						if on {
							mAuto.Check()
						} else {
							mAuto.Uncheck()
						}
					}
				case <-mQuit.ClickedCh:
					a.Quit()
					systray.Quit()
					return
				}
			}
		}()
	}, func() {})
}
