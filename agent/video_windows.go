//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const ffmpegName = "ffmpeg-sid.exe"

func ffmpegExe() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	p := filepath.Join(filepath.Dir(exe), ffmpegName)
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}

// 좋은 규격 먼저. 같은 규격 안에서는 GPU 직접(복사 없음) → CPU 변환 순서
func videoCandidates() []encCandidate {
	return []encCandidate{
		{"AV1", "av1_nvenc", true, "NVIDIA"},
		{"AV1", "av1_amf", true, "AMD"},
		{"AV1", "av1_amf", false, "AMD"},
		{"H265", "hevc_nvenc", true, "NVIDIA"},
		{"H265", "hevc_amf", true, "AMD"},
		{"H265", "hevc_amf", false, "AMD"},
		{"H265", "hevc_mf", false, "Windows"},
		{"H264", "h264_nvenc", true, "NVIDIA"},
		{"H264", "h264_nvenc", false, "NVIDIA"},
		{"H264", "h264_amf", true, "AMD"},
		{"H264", "h264_amf", false, "AMD"},
		{"H264", "h264_mf", false, "Windows"},
	}
}

// GPU 화면 캡처 (DXGI Desktop Duplication). 커서는 브라우저가 따로 그림
func videoInputArgs(tgt videoTarget, fps int, gpu bool) []string {
	src := fmt.Sprintf("ddagrab=output_idx=%d:framerate=%d:draw_mouse=0:dup_frames=1", tgt.Output, fps)
	a := []string{"-f", "lavfi", "-i", src}
	if !gpu {
		// GPU 화면을 내려받아 압축기가 받는 형식(NV12)으로 변환
		a = append(a, "-vf", "hwdownload,format=bgra,scale=flags=fast_bilinear:out_range=tv,format=nv12")
	}
	return a
}

// ---------- 모니터 ↔ DXGI 출력 번호 ----------
var (
	dxgiDLL             = windows.NewLazySystemDLL("dxgi.dll")
	pCreateDXGIFactory1 = dxgiDLL.NewProc("CreateDXGIFactory1")
	iidDXGIFactory1     = windows.GUID{Data1: 0x770aae78, Data2: 0xf26f, Data3: 0x4dba, Data4: [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
)

type dxgiOutputDesc struct {
	DeviceName [32]uint16
	Rect       winRect
	Attached   int32
	Rotation   uint32
	Monitor    uintptr
}

func comCall(obj uintptr, idx int, args ...uintptr) uintptr {
	vtbl := *(*uintptr)(unsafe.Pointer(obj))
	fn := *(*uintptr)(unsafe.Pointer(vtbl + uintptr(idx)*unsafe.Sizeof(uintptr(0))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{obj}, args...)...)
	return r
}

// 기본 그래픽카드(어댑터 0)에 연결된 화면들의 위치 — ddagrab 의 output_idx 와 같은 순서
func dxgiOutputs() []winRect {
	if pCreateDXGIFactory1.Find() != nil {
		return nil
	}
	var f uintptr
	if r, _, _ := pCreateDXGIFactory1.Call(uintptr(unsafe.Pointer(&iidDXGIFactory1)), uintptr(unsafe.Pointer(&f))); r != 0 || f == 0 {
		return nil
	}
	defer comCall(f, 2) // Release
	var ad uintptr
	if comCall(f, 12, 0, uintptr(unsafe.Pointer(&ad))) != 0 || ad == 0 { // EnumAdapters1(0)
		return nil
	}
	defer comCall(ad, 2)
	var out []winRect
	for i := 0; i < 16; i++ {
		var o uintptr
		if comCall(ad, 7, uintptr(i), uintptr(unsafe.Pointer(&o))) != 0 || o == 0 { // EnumOutputs
			break
		}
		var d dxgiOutputDesc
		comCall(o, 7, uintptr(unsafe.Pointer(&d))) // GetDesc
		comCall(o, 2)
		out = append(out, d.Rect)
	}
	return out
}

func videoTargetFor(r Rect) (videoTarget, bool) {
	for i, o := range dxgiOutputs() {
		if int(o.Left) == r.X && int(o.Top) == r.Y && int(o.Right-o.Left) == r.W && int(o.Bottom-o.Top) == r.H {
			return videoTarget{Output: i, W: r.W, H: r.H}, true
		}
	}
	// 기본 그래픽카드에 연결되지 않은 모니터(또는 회전된 화면) → 기존 방식
	return videoTarget{}, false
}

// 잠금 화면·UAC 확인 창(보안 데스크톱)일 때는 기존 방식으로 보냄
func onDefaultDesktop() bool {
	h, _, _ := pOpenInputDesktop.Call(0, 0, 0x0001) // DESKTOP_READOBJECTS
	if h == 0 {
		return true // 사용자 모드에서는 확인 불가 → 압축 쪽에서 실패하면 자동 전환
	}
	defer pCloseDesktop.Call(h)
	return desktopName(h) == "Default"
}

// ---------- 압축 도구(ffmpeg-sid.exe) 준비 ----------
// v1.2.x 에서 프로그램만 업데이트된 경우 등 압축 도구가 없으면, 지금 버전의 릴리스에서 받아 옴
func ensureFFmpeg() {
	if ffmpegExe() != "" || Version == "dev" {
		return
	}
	req, _ := http.NewRequest("GET", "https://api.github.com/repos/"+UpdateRepo+"/releases/tags/"+Version, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "SIDRemote/"+Version)
	resp, err := httpClient.Do(req)
	if err != nil {
		log.Printf("ffmpeg: 릴리스 확인 실패 %v", err)
		return
	}
	defer resp.Body.Close()
	var rel ghRelease
	if json.NewDecoder(resp.Body).Decode(&rel) != nil {
		return
	}
	if err := syncFFmpeg(&rel); err != nil {
		log.Printf("ffmpeg: %v", err)
	}
}

// 릴리스의 압축 도구가 지금 것과 다르면 내려받아 교체 (체크섬 확인)
func syncFFmpeg(rel *ghRelease) error {
	var url, sumURL string
	for _, a := range rel.Assets {
		switch a.Name {
		case ffmpegName:
			url = a.URL
		case "checksums.txt":
			sumURL = a.URL
		}
	}
	if url == "" || sumURL == "" {
		return nil // 이 릴리스에는 압축 도구가 없음
	}
	sums, err := download(sumURL)
	if err != nil {
		return err
	}
	want := ""
	for _, line := range strings.Split(string(sums), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == ffmpegName {
			want = strings.ToLower(f[0])
		}
	}
	exe, _ := os.Executable()
	dst := filepath.Join(filepath.Dir(exe), ffmpegName)
	if b, err := os.ReadFile(dst); err == nil {
		h := sha256.Sum256(b)
		if hex.EncodeToString(h[:]) == want {
			return nil // 이미 같은 것
		}
	}
	bin, err := download(url)
	if err != nil {
		return err
	}
	h := sha256.Sum256(bin)
	if want == "" || hex.EncodeToString(h[:]) != want {
		return fmt.Errorf("압축 도구 체크섬 불일치")
	}
	tmp := dst + ".new"
	if err := os.WriteFile(tmp, bin, 0o755); err != nil {
		return err
	}
	os.Remove(dst + ".old")
	os.Rename(dst, dst+".old") // 실행 중이어도 이름은 바꿀 수 있음
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	os.Remove(dst + ".old")
	log.Printf("ffmpeg: 압축 도구 준비 완료 (%d KB)", len(bin)/1024)
	probeMu.Lock()
	probeDone = false // 새 도구로 다시 시험
	probeMu.Unlock()
	return nil
}

func download(url string) ([]byte, error) {
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("User-Agent", "SIDRemote/"+Version)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("다운로드 실패 %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 200<<20))
}

// 압축 도구를 '작업 묶음(Job)'에 넣어 이 프로그램이 끝나면 함께 끝나게 함
var childJob = func() windows.Handle {
	j, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	windows.SetInformationJobObject(j, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	return j
}()

func attachChild(cmd *exec.Cmd) {
	if childJob == 0 || cmd.Process == nil {
		return
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		return
	}
	windows.AssignProcessToJobObject(childJob, h)
	windows.CloseHandle(h)
}
