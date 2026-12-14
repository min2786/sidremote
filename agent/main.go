package main

import (
	"bytes"
	"context"
	_ "embed"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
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

	updMu      sync.Mutex
	updState   atomic.Value // UpdateState
	onShutdown func()
	latestVer  atomic.Value // string
}

var sessionsChanged = make(chan struct{}, 1)
var appHub *Hub

func notifySessionsChanged() {
	stateChanged()
	select {
	case sessionsChanged <- struct{}{}:
	default:
	}
	// 원격 접속 중 표시 (테두리 + 시계 위 상자)
	if appHub != nil {
		overlaySet(appHub.ActiveCount() > 0)
	}
}

// 관리 페이지로 보낼 기록: 프로그램 기록 끝부분 (+ 서비스 기록)
func collectLogs() string {
	var b strings.Builder
	fmt.Fprintf(&b, "SID Remote %s · %s · %s\n", Version, runMode(), time.Now().Format("2006-01-02 15:04:05"))
	for _, f := range []struct {
		name string
		max  int64
	}{{"agent.log", 400 << 10}, {"service.log", 40 << 10}} {
		if t := tailFile(filepath.Join(configDir(), f.name), f.max); t != "" {
			fmt.Fprintf(&b, "\n===== %s =====\n%s", f.name, t)
		}
	}
	return b.String()
}

func tailFile(p string, limit int64) string {
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	off := max(st.Size()-limit, 0)
	buf := make([]byte, st.Size()-off)
	n, _ := f.ReadAt(buf, off)
	buf = buf[:n]
	if off > 0 { // 잘린 첫 줄은 버림
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			buf = buf[i+1:]
		}
	}
	return strings.ToValidUTF8(string(buf), "")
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
	settings := flag.Bool("settings", false, "설정 화면 열기")
	updated := flag.Bool("updated", false, "업데이트 직후 실행")
	server := flag.String("server", "", "서버 주소 지정(테스트용)")
	install := flag.Bool("install", false, "서비스 설치 (설치파일이 사용)")
	uninstall := flag.Bool("uninstall", false, "서비스 제거 (설치파일이 사용)")
	service := flag.Bool("service", false, "윈도우 서비스로 실행")
	worker := flag.Bool("worker", false, "서비스가 화면 세션에 띄우는 작업 프로세스")
	flag.Parse()

	switch {
	case *install:
		if err := installService(); err != nil {
			fmt.Fprintln(os.Stderr, "서비스 설치 실패:", err)
			os.Exit(1)
		}
		return
	case *uninstall:
		uninstallService()
		return
	case *service:
		runService()
		return
	case *worker:
		machineMode = true
	default:
		// 전체 기능(서비스)이 설치된 컴퓨터 → 사용자 화면에는 트레이 아이콘만
		if serviceInstalled() {
			setupDPI()
			runTrayClient(*settings || !*tray)
			return
		}
	}

	setupDPI()
	setupLog()
	log.Printf("SID Remote %s 시작 (%s)", Version, runMode())
	go cleanupOldExe()

	if machineMode {
		instanceName = `Global\SIDRemoteWorker`
	}
	if !acquireSingleInstance(*updated || machineMode) {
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
	os.WriteFile(filepath.Join(configDir(), "settings.url"), []byte(url), 0o644)

	go a.hub.Run(ctx)
	go a.updateLoop()
	// 하드웨어 영상 압축 준비: 압축 도구 확인 → 이 PC 에서 되는 규격 시험
	go func() {
		time.Sleep(3 * time.Second)
		ensureFFmpeg()
		probeEncoders()
		for { // 확인을 못 끝냈으면(로그인 전 등) 10분마다 다시
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Minute):
			}
			probeEncoders()
		}
	}()

	if machineMode {
		// 서비스가 띄운 작업 프로세스: 트레이 없이 계속 실행, 서비스가 사라지면 종료
		go watchService(ctx, a.Quit)
		<-ctx.Done()
		a.DisconnectAll()
		time.Sleep(300 * time.Millisecond)
		return
	}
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
	if a.onShutdown != nil {
		a.onShutdown()
	}
	if machineMode {
		// 서비스에 다시 시작 요청 → 서비스가 새 실행 파일로 다시 뜨고 작업 프로세스도 새로 띄움
		if err := ipcCall("/restart"); err != nil {
			log.Printf("restart via service: %v", err)
		}
		releaseSingleInstance()
		time.Sleep(300 * time.Millisecond)
		os.Exit(0)
	}
	releaseSingleInstance()
	if err := startDetached(exe, "--tray", "--updated"); err != nil {
		log.Printf("restart: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	os.Exit(0)
}
