//go:build !windows

// 개발/테스트용 (윈도우가 아닌 환경). 실제 화면 대신 움직이는 테스트 화면을 보냄.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"time"
)

func setupDPI() {}

func virtualRect() Rect { return Rect{0, 0, 2560, 720} }

func enumMonitors() []Monitor {
	return []Monitor{{Rect{0, 0, 1280, 720}, true}, {Rect{1280, 0, 1280, 720}, false}}
}

type fakeCapturer struct {
	buf []byte
	t0  time.Time
}

func newCapturer() capturer    { return &fakeCapturer{t0: time.Now()} }
func (c *fakeCapturer) Close() {}
func (c *fakeCapturer) Grab(r Rect) ([]byte, int, error) {
	need := r.W * r.H * 4
	if len(c.buf) != need {
		c.buf = make([]byte, need)
	}
	stride := r.W * 4
	// 배경 그라데이션 + 움직이는 상자 (SIDREMOTE_FAKE=heavy: 화면 전체가 계속 바뀜 — 동영상 흉내)
	pos := int(time.Since(c.t0).Milliseconds()/8) % 2560
	if os.Getenv("SIDREMOTE_FAKE") == "heavy" {
		ph := int(time.Since(c.t0).Milliseconds() / 30)
		for y := 0; y < r.H; y++ {
			row := c.buf[y*stride:]
			for x := 0; x < r.W; x++ {
				i := x * 4
				v := (x + r.X) ^ (y + ph)
				row[i], row[i+1], row[i+2], row[i+3] = byte(v*3+ph), byte(v>>1+y), byte(x/5+ph*2), 255
			}
		}
		return c.buf, stride, nil
	}
	for y := 0; y < r.H; y++ {
		row := c.buf[y*stride:]
		for x := 0; x < r.W; x++ {
			gx := x + r.X
			i := x * 4
			if gx >= pos && gx < pos+120 && y > 300 && y < 420 {
				row[i], row[i+1], row[i+2] = 40, 200, 160
			} else {
				row[i], row[i+1], row[i+2] = byte(gx/12), byte(y/4), 60
			}
			row[i+3] = 255
		}
	}
	return c.buf, stride, nil
}

type InputState struct{ mu sync.Mutex }

func newInputState() *InputState                     { return &InputState{} }
func (s *InputState) MouseMove(r Rect, x, y float64) {}
func (s *InputState) MouseButton(b int, down bool)   { log.Printf("mouse %d %v", b, down) }
func (s *InputState) Wheel(dx, dy float64)           { log.Printf("wheel %v %v", dx, dy) }
func (s *InputState) Key(code string, down bool)     { log.Printf("key %s %v", code, down) }
func (s *InputState) ReleaseAll()                    {}

var fakeClip string

func setClipboard(t string) error   { fakeClip = t; return nil }
func getClipboard() (string, error) { return fakeClip, nil }

func autostartEnabled() bool          { return false }
func setAutostart(on bool) error      { return nil }
func acquireSingleInstance(bool) bool { return true }

var instanceName string

func releaseSingleInstance() {}
func openBrowser(url string) { log.Printf("open: %s", url) }
func startDetached(exe string, args ...string) error {
	return exec.Command(exe, args...).Start()
}

func runTray(a *App) {
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt)
	<-c
}

func overlaySet(on bool) { log.Printf("overlay %v", on) }

// ---- 윈도우 전용 기능의 대체 (개발용) ----
type place struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func userPlaces() []place {
	h, _ := os.UserHomeDir()
	return []place{{"홈", h}, {"임시", os.TempDir()}}
}
func listDrives() []string                          { return []string{"/"} }
func defaultReceiveDir() string                     { return filepath.Join(os.TempDir(), "SID Remote 받은 파일") }
func rebootSystem(force bool) error                 { log.Printf("reboot (force=%v)", force); return nil }
func canSendSAS() bool                              { return false }
func sendCtrlAltDel() error                         { return errors.New("지원되지 않습니다") }
func protectFile(p string)                          {}
func findLegacyConfig() []byte                      { return nil }
func serviceInstalled() bool                        { return false }
func installService() error                         { return errors.New("윈도우 전용") }
func uninstallService() error                       { return errors.New("윈도우 전용") }
func runService()                                   {}
func runTrayClient(openSettings bool)               {}
func ipcCall(path string) error                     { return errors.New("서비스 모드가 아닙니다") }
func watchService(ctx context.Context, quit func()) {}
func installFull() error                            { return errors.New("윈도우 전용") }

func overlayNotify(text string, seconds int) { log.Printf("notice: %s", text) }

func cursorName() string { return "default" }

// ---- 영상 압축 (개발용: 시험 화면 + 소프트웨어 압축) ----
func ffmpegExe() string {
	if os.Getenv("SIDREMOTE_NOVIDEO") != "" {
		return ""
	}
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p
	}
	return ""
}

func hideWindow(cmd *exec.Cmd) {}

func videoCandidates() []encCandidate {
	all := []encCandidate{
		{"AV1", "libsvtav1", false, "소프트웨어"},
		{"H265", "libx265", false, "소프트웨어"},
		{"H264", "libx264", false, "소프트웨어"},
	}
	if v := os.Getenv("SIDREMOTE_VCODEC"); v != "" {
		var out []encCandidate
		for _, c := range all {
			if c.Codec == v {
				out = append(out, c)
			}
		}
		return out
	}
	return all
}

func videoInputArgs(tgt videoTarget, fps int, gpu bool) []string {
	return []string{"-re", "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=%dx%d:rate=%d", tgt.W, tgt.H, fps), "-pix_fmt", "yuv420p"}
}

func videoTargetFor(r Rect) (videoTarget, bool) { return videoTarget{Output: 0, W: r.W, H: r.H}, true }
func onDefaultDesktop() bool                    { return true }
func ensureFFmpeg()                             {}
func syncFFmpeg(rel *ghRelease) error           { return nil }
func attachChild(cmd *exec.Cmd)                 {}
