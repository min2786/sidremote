package main

import (
	"context"
	_ "embed"
	"flag"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed assets/icon.ico
var iconICO []byte

//go:embed assets/icon-update.ico
var iconUpdateICO []byte

//go:embed assets/logo.png
var logoPNG []byte

//go:embed assets/symbol.png
var symbolPNG []byte

type App struct {
	ctx         context.Context
	cancel      context.CancelFunc
	hub         *Hub
	settingsURL string

	updMu     sync.Mutex
	updState  atomic.Value // UpdateState
	latestVer atomic.Value // string
}

var sessionsChanged = make(chan struct{}, 1)
var appHub *Hub

func notifySessionsChanged() {
	select {
	case sessionsChanged <- struct{}{}:
	default:
	}
	// 원격 접속 중 표시 (테두리 + 시계 위 상자)
	if appHub != nil {
		overlaySet(appHub.ActiveCount() > 0)
	}
}

func setupLog() {
	p := filepath.Join(configDir(), "agent.log")
	if st, err := os.Stat(p); err == nil && st.Size() > 5<<20 {
		os.Rename(p, p+".1")
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		log.SetOutput(io.MultiWriter(f, os.Stderr))
	}
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
}

func main() {
	tray := flag.Bool("tray", false, "트레이로 조용히 시작")
	updated := flag.Bool("updated", false, "업데이트 직후 실행")
	server := flag.String("server", "", "서버 주소 지정(테스트용)")
	flag.Parse()

	setupDPI()
	setupLog()
	log.Printf("SID Remote %s 시작", Version)
	go cleanupOldExe()

	if !acquireSingleInstance(*updated) {
		// 이미 실행 중 → 설정 화면만 열어줌
		if b, err := os.ReadFile(filepath.Join(configDir(), "settings.url")); err == nil {
			openBrowser(string(b))
		}
		return
	}
	defer releaseSingleInstance()

	loadConfig()
	if *server != "" {
		updateConfig(func(c *Config) { c.ServerURL = *server })
	}

	ctx, cancel := context.WithCancel(context.Background())
	a := &App{ctx: ctx, cancel: cancel, hub: newHub()}
	appHub = a.hub
	a.updState.Store(UpdateState{Phase: "idle"})
	a.latestVer.Store("")
	a.hub.onUpdateRequest = func() { go a.CheckUpdate(updRemote) }

	url, err := a.startSettingsServer()
	if err != nil {
		log.Printf("settings server: %v", err)
	}
	a.settingsURL = url
	os.WriteFile(filepath.Join(configDir(), "settings.url"), []byte(url), 0o600)

	go a.hub.Run(ctx)
	go a.updateLoop()

	if (!*tray && !*updated) || getConfig().PasswordHash == "" {
		go func() {
			time.Sleep(500 * time.Millisecond)
			openBrowser(a.settingsURL)
		}()
	}
	runTray(a)
	a.Quit()
}

func (a *App) DisconnectAll() {
	for _, s := range a.hub.Sessions() {
		s.Close()
	}
}

func (a *App) Quit() {
	a.DisconnectAll()
	a.cancel()
}

func (a *App) Restart(exe string) {
	a.DisconnectAll()
	releaseSingleInstance()
	if err := startDetached(exe, "--tray", "--updated"); err != nil {
		log.Printf("restart: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	os.Exit(0)
}
