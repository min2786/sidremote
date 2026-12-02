//go:build windows

package main

// 윈도우 서비스 구조
//
//   SIDRemote 서비스 (SYSTEM, 세션 0)
//     └ 현재 화면 세션에 작업 프로세스(--worker)를 SYSTEM 권한으로 띄우고 지켜봄
//        → 잠금 화면, 로그인 화면, UAC 확인 창, 관리자 권한 창까지 캡처·제어 가능
//     └ Ctrl+Alt+Del 보내기 (서비스만 가능), 업데이트 후 다시 시작
//   트레이 아이콘 (사용자 권한, 로그인한 사용자마다) → 작업 프로세스의 설정 화면을 염

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const serviceName = "SIDRemote"

var (
	pWTSGetActiveConsoleSessionId = kernel32.NewProc("WTSGetActiveConsoleSessionId")
	sasDLL                        = windows.NewLazySystemDLL("sas.dll")
	pSendSAS                      = sasDLL.NewProc("SendSAS")
)

// ---------- 설치 / 제거 (설치파일이 관리자 권한으로 실행) ----------
func installService() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if s, err := m.OpenService(serviceName); err == nil {
		s.Control(svc.Stop)
		time.Sleep(time.Second)
		s.Delete()
		s.Close()
		time.Sleep(time.Second)
	}
	s, err := m.CreateService(serviceName, exe, mgr.Config{
		DisplayName:      "SID Remote",
		Description:      "SID Remote 원격 지원 (잠금 화면·관리자 권한 창 제어)",
		StartType:        mgr.StartAutomatic,
		DelayedAutoStart: false,
	}, "--service")
	if err != nil {
		return err
	}
	defer s.Close()
	// 업데이트·오류로 종료되면 자동으로 다시 시작
	s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 2 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 10 * time.Second},
	}, 60)
	s.SetRecoveryActionsOnNonCrashFailures(true)
	// 서비스가 Ctrl+Alt+Del 을 보낼 수 있도록 허용
	if k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System`, registry.SET_VALUE|registry.QUERY_VALUE); err == nil {
		if v, _, err := k.GetIntegerValue("SoftwareSASGeneration"); err != nil || v == 0 {
			k.SetDWordValue("SoftwareSASGeneration", 1)
		}
		k.Close()
	}
	return s.Start()
}

func uninstallService() error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return nil
	}
	defer s.Close()
	s.Control(svc.Stop)
	for i := 0; i < 20; i++ {
		st, err := s.Query()
		if err != nil || st.State == svc.Stopped {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	return s.Delete()
}

// 서비스가 설치되어 있으면 트레이 아이콘만 띄움 (원격 제어는 서비스가 담당)
func serviceInstalled() bool {
	m, err := mgr.Connect()
	if err != nil {
		// 일반 사용자는 서비스 관리자 연결 권한이 제한될 수 있음 → 레지스트리로 확인
		k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\`+serviceName, registry.QUERY_VALUE)
		if err != nil {
			return false
		}
		k.Close()
		return true
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return false
	}
	s.Close()
	return true
}

// ---------- 서비스 본체 ----------
type sidService struct{}

func runService() {
	machineMode = true
	f, err := os.OpenFile(filepath.Join(configDir(), "service.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		if st, _ := f.Stat(); st != nil && st.Size() > 2<<20 {
			f.Truncate(0)
		}
		log.SetOutput(f)
	}
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	log.Printf("service %s 시작", Version)
	go func() {
		// 업데이트 전 실행 파일(.old)은 이전 트레이 아이콘이 다시 뜰 때까지 지울 수 없을 수 있음
		for i := 0; i < 60; i++ {
			exe, _ := os.Executable()
			if err := os.Remove(exe + ".old"); err == nil || errors.Is(err, os.ErrNotExist) {
				return
			}
			time.Sleep(2 * time.Second)
		}
	}()
	if err := svc.Run(serviceName, &sidService{}); err != nil {
		log.Printf("svc.Run: %v", err)
	}
}

func (s *sidService) Execute(args []string, req <-chan svc.ChangeRequest, st chan<- svc.Status) (bool, uint32) {
	st <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sup := &supervisor{poke: make(chan struct{}, 1)}
	ipcAddr, err := sup.startIPC()
	if err != nil {
		log.Printf("ipc: %v", err)
	}
	sup.ipcAddr = ipcAddr
	go sup.run(ctx)
	st <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown | svc.AcceptSessionChange}
	for c := range req {
		switch c.Cmd {
		case svc.Interrogate:
			st <- c.CurrentStatus
		case svc.SessionChange:
			sup.kick()
		case svc.Stop, svc.Shutdown:
			st <- svc.Status{State: svc.StopPending}
			cancel()
			sup.killWorker()
			return false, 0
		}
	}
	return false, 0
}

type supervisor struct {
	mu      sync.Mutex
	proc    windows.Handle
	pid     uint32
	session uint32
	ipcAddr string
	poke    chan struct{}
}

func (s *supervisor) kick() {
	select {
	case s.poke <- struct{}{}:
	default:
	}
}

func activeSession() uint32 {
	r, _, _ := pWTSGetActiveConsoleSessionId.Call()
	return uint32(r)
}

func (s *supervisor) run(ctx context.Context) {
	fails := 0
	for {
		sess := activeSession()
		s.mu.Lock()
		if s.proc != 0 {
			if ev, _ := windows.WaitForSingleObject(s.proc, 0); ev == windows.WAIT_OBJECT_0 {
				var code uint32
				windows.GetExitCodeProcess(s.proc, &code)
				log.Printf("worker exited (%d)", code)
				windows.CloseHandle(s.proc)
				s.proc = 0
			} else if s.session != sess {
				log.Printf("session changed %d → %d", s.session, sess)
				windows.TerminateProcess(s.proc, 0)
				windows.CloseHandle(s.proc)
				s.proc = 0
			}
		}
		need := s.proc == 0 && sess != 0xFFFFFFFF
		s.mu.Unlock()
		if need {
			if err := s.launch(sess); err != nil {
				fails++
				log.Printf("launch worker: %v", err)
			} else {
				fails = 0
			}
		}
		wait := 2 * time.Second
		if fails > 3 {
			wait = 15 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-s.poke:
			time.Sleep(500 * time.Millisecond)
		case <-time.After(wait):
		}
	}
}

func (s *supervisor) killWorker() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proc != 0 {
		windows.TerminateProcess(s.proc, 0)
		windows.CloseHandle(s.proc)
		s.proc = 0
	}
}

// 서비스의 SYSTEM 권한을 복사해 현재 화면 세션에 작업 프로세스를 띄움
func (s *supervisor) launch(session uint32) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &tok); err != nil {
		return fmt.Errorf("OpenProcessToken: %w", err)
	}
	defer tok.Close()
	var dup windows.Token
	if err := windows.DuplicateTokenEx(tok, windows.MAXIMUM_ALLOWED, nil, windows.SecurityImpersonation, windows.TokenPrimary, &dup); err != nil {
		return fmt.Errorf("DuplicateTokenEx: %w", err)
	}
	defer dup.Close()
	if err := windows.SetTokenInformation(dup, windows.TokenSessionId, (*byte)(unsafe.Pointer(&session)), 4); err != nil {
		return fmt.Errorf("SetTokenInformation: %w", err)
	}
	env := append(os.Environ(), "SIDREMOTE_IPC="+s.ipcAddr)
	block := envBlock(env)
	desk, _ := windows.UTF16PtrFromString(`winsta0\default`)
	cmd, _ := windows.UTF16PtrFromString(`"` + exe + `" --worker`)
	si := windows.StartupInfo{Desktop: desk, Flags: windows.STARTF_USESHOWWINDOW, ShowWindow: windows.SW_HIDE}
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation
	err = windows.CreateProcessAsUser(dup, nil, cmd, nil, nil, false,
		windows.CREATE_UNICODE_ENVIRONMENT|windows.CREATE_NO_WINDOW, &block[0], nil, &si, &pi)
	if err != nil {
		return fmt.Errorf("CreateProcessAsUser: %w", err)
	}
	windows.CloseHandle(pi.Thread)
	s.mu.Lock()
	s.proc, s.pid, s.session = pi.Process, pi.ProcessId, session
	s.mu.Unlock()
	log.Printf("worker started pid=%d session=%d", pi.ProcessId, session)
	return nil
}

func envBlock(env []string) []uint16 {
	var b []uint16
	for _, e := range env {
		u, _ := windows.UTF16FromString(e)
		b = append(b, u...)
	}
	return append(b, 0)
}

// ---------- 서비스 ↔ 작업 프로세스 통신 (이 컴퓨터 안에서만) ----------
func (s *supervisor) startIPC() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	key := randHex(24)
	mux := http.NewServeMux()
	ok := func(r *http.Request) bool { return r.Method == "POST" && r.Header.Get("X-Key") == key }
	mux.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) {
		if !ok(r) {
			http.Error(w, "forbidden", 403)
			return
		}
		io.WriteString(w, "pong")
	})
	mux.HandleFunc("/sas", func(w http.ResponseWriter, r *http.Request) {
		if !ok(r) {
			http.Error(w, "forbidden", 403)
			return
		}
		if err := pSendSAS.Find(); err != nil {
			http.Error(w, "이 Windows 에서는 지원되지 않습니다", 500)
			return
		}
		pSendSAS.Call(0) // FALSE: 서비스가 보냄
		io.WriteString(w, "ok")
	})
	mux.HandleFunc("/restart", func(w http.ResponseWriter, r *http.Request) {
		if !ok(r) {
			http.Error(w, "forbidden", 403)
			return
		}
		io.WriteString(w, "ok")
		go func() {
			time.Sleep(300 * time.Millisecond)
			log.Printf("restart requested (update)")
			s.killWorker()
			// '정상 종료' 보고 없이 끝내면 서비스 관리자가 새 실행 파일로 다시 시작함
			os.Exit(3)
		}()
	})
	go http.Serve(ln, mux)
	return ln.Addr().String() + "|" + key, nil
}

// 작업 프로세스 쪽: 서비스에 요청
func ipcCall(path string) error {
	v := os.Getenv("SIDREMOTE_IPC")
	addr, key, found := strings.Cut(v, "|")
	if !found {
		return errors.New("서비스 모드가 아닙니다")
	}
	req, _ := http.NewRequest("POST", "http://"+addr+path, nil)
	req.Header.Set("X-Key", key)
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		return errors.New(strings.TrimSpace(string(b)))
	}
	return nil
}

func canSendSAS() bool { return machineMode && os.Getenv("SIDREMOTE_IPC") != "" }

func sendCtrlAltDel() error {
	if !canSendSAS() {
		return errors.New("전체 기능 설치(서비스 모드)에서만 가능합니다")
	}
	return ipcCall("/sas")
}

// 서비스가 사라지면(제거·중지) 작업 프로세스도 종료
func watchService(ctx context.Context, quit func()) {
	fails := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
		if ipcCall("/ping") != nil {
			fails++
			if fails >= 3 {
				log.Printf("service gone → exit")
				quit()
				return
			}
		} else {
			fails = 0
		}
	}
}

// 설정 파일은 SYSTEM·관리자만 읽고 쓸 수 있게
func protectFile(p string) {
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)")
	if err != nil {
		return
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return
	}
	windows.SetNamedSecurityInfo(p, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

// v1.0.x 사용자 모드 설정 찾기 (가장 최근 것)
func findLegacyConfig() []byte {
	matches, _ := filepath.Glob(filepath.Join(os.Getenv("SystemDrive")+`\`, "Users", "*", "AppData", "Roaming", "SIDRemote", "config.json"))
	var best []byte
	var bestT time.Time
	for _, m := range matches {
		st, err := os.Stat(m)
		if err != nil || !st.ModTime().After(bestT) {
			continue
		}
		if b, err := os.ReadFile(m); err == nil {
			best, bestT = b, st.ModTime()
		}
	}
	if best != nil {
		log.Printf("migrated settings from user profile")
	}
	return best
}
