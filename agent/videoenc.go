package main

// 2단계: 하드웨어 영상 압축(H.264 / H.265 / AV1)으로 화면 보내기
//
//   GPU 화면 캡처(DXGI) → 그래픽카드 영상 압축(NVIDIA·AMD·인텔) → WebRTC 영상 트랙 → 브라우저가 GPU 로 재생
//
// FFmpeg(최소 빌드, ffmpeg-sid.exe)를 띄워 캡처·압축을 맡기고, 나온 영상을 WebRTC 로 보냄.
// 이 PC 와 브라우저가 함께 지원하는 가장 좋은 규격을 자동으로 고르고(AV1 > H.265 > H.264),
// 안 되는 경우(구형 PC, 잠금 화면, '모두 보기')에는 기존 방식(JPEG 조각)으로 자동 전환.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type encCandidate struct {
	Codec  string // AV1 | H265 | H264
	Name   string // ffmpeg 인코더 이름
	GPU    bool   // GPU 메모리에서 바로 압축 (복사 없음)
	Vendor string // 표시용
}

func (c encCandidate) Label() string {
	codec := map[string]string{"AV1": "AV1", "H265": "H.265", "H264": "H.264"}[c.Codec]
	return codec + " · " + c.Vendor
}

// 캡처 대상 (모니터)
type videoTarget struct {
	Output int // DXGI 출력 번호
	W, H   int
}

// ---------- 지원 확인 (프로그램 시작 후 한 번, 실제로 몇 프레임 압축해 봄) ----------
var (
	probeMu       sync.Mutex
	probeDone     bool
	probeRunning  bool
	probeAttempts int
	workingEnc    []encCandidate // 잘 되는 순서 (좋은 규격 먼저)
	brokenEnc     = map[string]bool{}
)

func encKey(c encCandidate) string { return fmt.Sprintf("%s/%v", c.Name, c.GPU) }

func probeEncoders() {
	probeMu.Lock()
	if probeDone || probeRunning {
		probeMu.Unlock()
		return
	}
	probeRunning = true
	probeMu.Unlock()
	defer func() {
		probeMu.Lock()
		probeRunning = false
		probeMu.Unlock()
	}()

	exe := ffmpegExe()
	if exe == "" {
		log.Printf("video: ffmpeg 없음 → 기존 방식 사용")
		return
	}
	mons := enumMonitors()
	if len(mons) == 0 {
		return
	}
	if !onDefaultDesktop() {
		return // 잠금·로그인 화면에서는 GPU 캡처가 안 됨 → 다음에
	}
	tgt, ok := videoTargetFor(mons[0].Rect)
	if !ok {
		return
	}
	var ok2 []encCandidate
	seen := map[string]bool{}
	for _, c := range videoCandidates() {
		if seen[c.Codec+c.Name] {
			continue // 같은 인코더가 GPU 방식으로 이미 되면 CPU 방식은 확인 안 함
		}
		args := buildArgs(c, tgt, 30, 4_000_000)
		args = append(args[:len(args)-1], "-frames:v", "20", "-f", "null", "-")
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		cmd := exec.CommandContext(ctx, exe, args...)
		hideWindow(cmd)
		var errb bytes.Buffer
		cmd.Stderr = &errb
		t0 := time.Now()
		err := cmd.Run()
		cancel()
		if err == nil {
			ok2 = append(ok2, c)
			seen[c.Codec+c.Name] = true
			log.Printf("video: %s 사용 가능 (%s, %dms)", c.Name, map[bool]string{true: "GPU 직접", false: "CPU 변환"}[c.GPU], time.Since(t0).Milliseconds())
		} else {
			msg := strings.TrimSpace(errb.String())
			if len(msg) > 160 {
				msg = msg[len(msg)-160:]
			}
			log.Printf("video: %s(%v) 불가: %v %s", c.Name, c.GPU, err, msg)
		}
	}
	probeMu.Lock()
	workingEnc = ok2
	probeAttempts++
	// 로그인 화면 등에서 확인하면 모두 실패할 수 있음 → 나중에 다시 확인 (3번까지)
	probeDone = len(ok2) > 0 || probeAttempts >= 3
	probeMu.Unlock()
	if len(ok2) == 0 {
		log.Printf("video: 쓸 수 있는 하드웨어 압축 없음 (%d번째 확인) → 기존 방식 사용", probeAttempts)
	}
}

// 브라우저가 받을 수 있는 규격 중 이 PC 에서 되는 가장 좋은 것
func pickEncoder(browser []string) (encCandidate, bool) {
	probeMu.Lock()
	defer probeMu.Unlock()
	if !probeDone {
		return encCandidate{}, false
	}
	can := map[string]bool{}
	for _, b := range browser {
		can[strings.ToUpper(b)] = true
	}
	for _, c := range workingEnc {
		if can[c.Codec] && !brokenEnc[encKey(c)] {
			return c, true
		}
	}
	return encCandidate{}, false
}

func markBroken(c encCandidate) {
	probeMu.Lock()
	brokenEnc[encKey(c)] = true
	probeMu.Unlock()
}

// ---------- ffmpeg 명령 ----------
func buildArgs(c encCandidate, tgt videoTarget, fps, bitrate int) []string {
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-fflags", "nobuffer", "-flags", "low_delay"}
	args = append(args, videoInputArgs(tgt, fps, c.GPU)...)
	args = append(args, "-an")
	args = append(args, encoderArgs(c, bitrate, fps)...)
	switch c.Codec {
	case "H264":
		args = append(args, "-bsf:v", "h264_metadata=aud=insert", "-f", "h264")
	case "H265":
		args = append(args, "-bsf:v", "hevc_metadata=aud=insert", "-f", "hevc")
	case "AV1":
		args = append(args, "-f", "ivf")
	}
	return append(args, "pipe:1")
}

func encoderArgs(c encCandidate, bitrate, fps int) []string {
	b := fmt.Sprint(bitrate)
	buf := fmt.Sprint(bitrate / 2) // 0.5초 분량 — 지연을 작게
	g := fmt.Sprint(fps * 2)       // 2초마다 기준 화면 (중간에 화면이 깨져도 금방 복구)
	a := []string{"-c:v", c.Name}
	switch {
	case strings.HasSuffix(c.Name, "_nvenc"):
		a = append(a, "-preset", "p1", "-tune", "ull", "-zerolatency", "1", "-rc", "cbr", "-delay", "0", "-forced-idr", "1")
		if c.Codec == "H264" {
			a = append(a, "-profile:v", "baseline")
		}
	case strings.HasSuffix(c.Name, "_amf"):
		if c.Codec == "H264" {
			a = append(a, "-usage", "ultralowlatency", "-quality", "speed", "-profile:v", "constrained_baseline")
		} else {
			a = append(a, "-usage", "lowlatency", "-quality", "speed")
		}
		a = append(a, "-rc", "cbr")
	case strings.HasSuffix(c.Name, "_mf"):
		a = append(a, "-hw_encoding", "1", "-scenario", "display_remoting", "-rate_control", "cbr")
	case c.Name == "libx264":
		a = append(a, "-preset", "ultrafast", "-tune", "zerolatency", "-profile:v", "baseline")
	case c.Name == "libx265":
		a = append(a, "-preset", "ultrafast", "-tune", "zerolatency", "-x265-params", "bframes=0:log-level=error")
	case c.Name == "libsvtav1":
		a = append(a, "-preset", "12", "-svtav1-params", "pred-struct=1:rc=2")
	}
	a = append(a, "-b:v", b, "-maxrate", b, "-bufsize", buf, "-bf", "0", "-g", g)
	return a
}

// ---------- 실행 중인 영상 압축 ----------
type videoPipe struct {
	cand    encCandidate
	cmd     *exec.Cmd
	started time.Time
	done    chan struct{}
	frames  atomic.Int64
	stderr  bytes.Buffer
	mu      sync.Mutex
}

func startVideoPipe(c encCandidate, tgt videoTarget, fps, bitrate int, onSample func([]byte)) (*videoPipe, error) {
	exe := ffmpegExe()
	if exe == "" {
		return nil, errors.New("ffmpeg 없음")
	}
	p := &videoPipe{cand: c, started: time.Now(), done: make(chan struct{})}
	p.cmd = exec.Command(exe, buildArgs(c, tgt, fps, bitrate)...)
	hideWindow(p.cmd)
	out, err := p.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p.cmd.Stderr = &limitedWriter{p: p}
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}
	attachChild(p.cmd) // 프로그램이 갑자기 끝나도 압축 도구가 남지 않게
	go func() {
		defer close(p.done)
		var rerr error
		if c.Codec == "AV1" {
			rerr = readIVF(out, func(b []byte) { p.frames.Add(1); onSample(b) })
		} else {
			rerr = readAnnexB(out, c.Codec == "H265", func(b []byte) { p.frames.Add(1); onSample(b) })
		}
		p.cmd.Wait()
		if rerr != nil && rerr != io.EOF {
			log.Printf("video: 읽기 오류 %v", rerr)
		}
	}()
	return p, nil
}

type limitedWriter struct{ p *videoPipe }

func (w *limitedWriter) Write(b []byte) (int, error) {
	w.p.mu.Lock()
	if w.p.stderr.Len() < 4096 {
		w.p.stderr.Write(b)
	}
	w.p.mu.Unlock()
	return len(b), nil
}

func (p *videoPipe) Dead() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func (p *videoPipe) ErrText() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.TrimSpace(p.stderr.String())
}

func (p *videoPipe) Stop() {
	if p.cmd.Process != nil {
		p.cmd.Process.Kill()
	}
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
	}
}

// H.264/H.265 Annex-B: 접근 단위 구분자(AUD) 기준으로 한 화면씩 잘라 냄
func readAnnexB(r io.Reader, hevc bool, emit func([]byte)) error {
	br := bufio.NewReaderSize(r, 1<<20)
	var stream []byte
	var au []byte
	buf := make([]byte, 256<<10)
	isAUD := func(nal []byte) bool {
		if len(nal) == 0 {
			return false
		}
		if hevc {
			return (nal[0]>>1)&0x3f == 35
		}
		return nal[0]&0x1f == 9
	}
	flushNAL := func(nal []byte) {
		if isAUD(nal) {
			if len(au) > 0 {
				emit(au)
				au = nil
			}
			return
		}
		au = append(au, 0, 0, 0, 1)
		au = append(au, nal...)
	}
	for {
		n, err := br.Read(buf)
		stream = append(stream, buf[:n]...)
		// 완성된 NAL 들을 꺼냄 (마지막 것은 다음 시작 코드가 올 때까지 보류)
		for {
			s1, l1 := findStart(stream, 0)
			if s1 < 0 {
				break
			}
			s2, _ := findStart(stream, s1+l1)
			if s2 < 0 {
				if s1 > 0 {
					stream = stream[s1:]
				}
				break
			}
			flushNAL(stream[s1+l1 : s2])
			stream = stream[s2:]
		}
		if err != nil {
			if s1, l1 := findStart(stream, 0); s1 >= 0 {
				flushNAL(stream[s1+l1:])
			}
			if len(au) > 0 {
				emit(au)
			}
			return err
		}
	}
}

func findStart(b []byte, from int) (int, int) {
	for i := from; i+3 <= len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 {
			if b[i+2] == 1 {
				if i > from && b[i-1] == 0 {
					return i - 1, 4
				}
				return i, 3
			}
		}
	}
	return -1, 0
}

// AV1 IVF: 32바이트 머리 + (크기 4 + 시각 8 + 데이터) 반복
func readIVF(r io.Reader, emit func([]byte)) error {
	br := bufio.NewReaderSize(r, 1<<20)
	hdr := make([]byte, 32)
	if _, err := io.ReadFull(br, hdr); err != nil {
		return err
	}
	fh := make([]byte, 12)
	for {
		if _, err := io.ReadFull(br, fh); err != nil {
			return err
		}
		n := binary.LittleEndian.Uint32(fh[:4])
		if n > 32<<20 {
			return errors.New("잘못된 IVF 프레임")
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(br, data); err != nil {
			return err
		}
		emit(data)
	}
}

// 화면 크기·프레임에 맞춘 비트레이트 (1080p 30fps 기준 약 5Mbps)
var videoRateFactor = []float64{0.15, 0.3, 0.5, 0.75, 1.0, 1.4}

func videoBitrate(w, h, fps, level int) int {
	base := float64(w*h*fps) * 0.08
	b := int(base * videoRateFactor[level])
	if b < 400_000 {
		b = 400_000
	}
	if b > 30_000_000 {
		b = 30_000_000
	}
	return b
}
