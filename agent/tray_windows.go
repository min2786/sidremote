//go:build windows

package main

import (
	"fmt"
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
		mDisconnect := systray.AddMenuItem("원격 연결 모두 끊기", "")
		mUpdate := systray.AddMenuItem("업데이트 확인", "")
		mAuto := systray.AddMenuItemCheckbox("Windows 시작 시 자동 실행", "", autostartEnabled())
		systray.AddSeparator()
		mQuit := systray.AddMenuItem("종료", "")

		refresh := func() {
			n := a.hub.ActiveCount()
			status := "서버 연결 끊김"
			if a.hub.connected.Load() {
				if a.hub.approved.Load() {
					status = "서버 연결됨 (ID " + getConfig().AgentID + ")"
				} else {
					status = "관리자 승인 대기 중"
				}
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
				case <-mDisconnect.ClickedCh:
					a.DisconnectAll()
				case <-mUpdate.ClickedCh:
					go a.CheckUpdate(true)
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
