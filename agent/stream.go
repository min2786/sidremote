package main

import (
	"bytes"

	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"log"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

type Rect struct{ X, Y, W, H int }

type Monitor struct {
	Rect
	Primary bool
}

// 캡처 인터페이스 (OS별 구현)
type capturer interface {
	// BGRA 픽셀, stride(바이트)
	Grab(r Rect) ([]byte, int, error)
	Close()
}

const tileSize = 128

// 바이너리 메시지 타입
const (
	msgTile    = 1 // [1][x u16][y u16][w u16][h u16][jpeg...]
	msgEnd     = 2 // [2][frameId u32][tiles u16]
	msgScreen  = 3 // [3][json]
	msgBatch   = 4 // [4]{[len u32][msg]}... 중계 모드에서 한 화면 분량을 한 번에
	msgTilePNG = 5 // msgTile 과 같지만 무손실(PNG) — 멈춘 부분을 선명하게 다시 보낼 때
)

// 화질 단계 (자동 조절은 이 사이를 오르내림)
type qLevel struct {
	q      int  // JPEG 화질
	half   bool // 해상도 절반
	fps    int  // 최대 초당 프레임
	refine bool // 멈춘 부분 무손실로 다시 보내기
	name   string
}

// 해상도는 항상 원본 유지. 느린 회선에서는 압축을 강하게 하고 프레임을 줄이되(최저 20fps),
// 멈춘 부분은 바로 무손실로 다시 보내 글자가 곧 선명해짐
var qLevels = []qLevel{
	{30, false, 20, true, "아주 느린 회선"},
	{42, false, 20, true, "속도"},
	{55, false, 24, true, "보통"},
	{70, false, 30, true, "균형"},
	{80, false, 30, true, "고화질"},
	{88, false, 60, true, "최고 화질"},
}

// 수동 선택 → 단계
func manualLevel(q string) int {
	switch q {
	case "speed":
		return 1
	case "quality":
		return 4
	}
	return 3
}

type Streamer struct {
	s *Session

	mu      sync.Mutex
	mode    string // all | single
	index   int
	quality string
	rect    Rect

	full     atomic.Bool
	inflight atomic.Int32
	ackCh    chan struct{}

	// 자동 화질: 화면을 보낸 뒤 브라우저가 다 그렸다고 알려 오기까지 걸린 시간으로 회선 상태 판단
	sentMu   sync.Mutex
	sentAt   map[uint32]time.Time
	delayAvg float64 // ms, 지수 이동 평균
	delayMin float64 // ms, 가장 좋았던 값 (회선 기본 지연)
	level    int

	// 접속 종료 때 접속 기록에 남길 품질 통계
	statMu                   sync.Mutex
	statFrames               int                // 보낸 화면 수
	statSecs                 map[int64]struct{} // 화면이 움직인(보낸) 초
	statWorkMs               float64            // 캡처+압축에 쓴 시간 합
	statDelaySum, statDelayN float64
	statBytes                int64
	statLevels               map[int]int
	liveFrames               int // Live() 가 마지막으로 본 statFrames
	liveAt                   time.Time

	// 하드웨어 영상 (video_stream.go)
	vpipe                       *videoPipe
	vkey                        string
	vbr, vfails                 int
	vPause, vLast               time.Time
	vLoss, vFps                 float64
	vStatAt, vDecided, vLevelAt time.Time
	vGood                       int
	videoUsed                   bool
	vStatN, vFpsSum, vLossSum   float64
	vKbpsSum                    float64
	vLabel                      string
	vW, vH                      int
}

// 접속 기록용 요약: "움직일 때 평균 24fps · 지연 35ms · 캡처·압축 18ms · 1920×1080"
// 지금 쓰는 영상 방식과 최근 fps
func (st *Streamer) Live() (string, float64) {
	st.sentMu.Lock()
	vfps, vat := st.vFps, st.vStatAt
	st.sentMu.Unlock()
	st.statMu.Lock()
	defer st.statMu.Unlock()
	if !vat.IsZero() && time.Since(vat) < 5*time.Second { // 하드웨어 영상 중 (브라우저가 2초마다 보고)
		return st.vLabel, vfps
	}
	now := time.Now()
	fps := float64(st.statFrames-st.liveFrames) / now.Sub(st.liveAt).Seconds()
	st.liveFrames, st.liveAt = st.statFrames, now
	return "JPEG", fps
}

func (st *Streamer) Summary() string {
	st.statMu.Lock()
	defer st.statMu.Unlock()
	if st.videoUsed && st.vStatN > 0 {
		return fmt.Sprintf("하드웨어 영상 %s · 평균 %.0ffps · 손실 %.1f%% · %.1fMbps · %d×%d",
			st.vLabel, st.vFpsSum/st.vStatN, st.vLossSum/st.vStatN, st.vKbpsSum/st.vStatN/1000, st.vW, st.vH)
	}
	if st.statFrames == 0 {
		return ""
	}
	secs := len(st.statSecs)
	if secs == 0 {
		secs = 1
	}
	fps := float64(st.statFrames) / float64(secs)
	work := st.statWorkMs / float64(st.statFrames)
	delay := 0.0
	if st.statDelayN > 0 {
		delay = st.statDelaySum / st.statDelayN
	}
	r := st.CurrentRect()
	most, mostN := 0, -1
	for lv, n := range st.statLevels {
		if n > mostN {
			most, mostN = lv, n
		}
	}
	mbps := float64(st.statBytes) * 8 / 1e6 / float64(secs)
	return fmt.Sprintf("움직일 때 평균 %.0ffps · 화면 지연 %.0fms · 캡처·압축 %.0fms · %.1fMbps · %d×%d · 주 화질 '%s'",
		fps, delay, work, mbps, r.W, r.H, qLevels[most].name)
}

func newStreamer(s *Session) *Streamer {
	c := getConfig()
	mons := enumMonitors()
	st := &Streamer{s: s, mode: "single", quality: c.Quality, ackCh: make(chan struct{}, 4), sentAt: map[uint32]time.Time{}, level: 3,
		statSecs: map[int64]struct{}{}, statLevels: map[int]int{}, liveAt: time.Now()}
	for i, m := range mons {
		if m.Primary {
			st.index = i
		}
	}
	st.full.Store(true)
	return st
}

func (st *Streamer) RequestFull() { st.full.Store(true) }

func (st *Streamer) Ack(f uint32) {
	if st.inflight.Add(-1) < 0 {
		st.inflight.Store(0)
	}
	st.sentMu.Lock()
	if t, ok := st.sentAt[f]; ok {
		d := float64(time.Since(t).Microseconds()) / 1000
		delete(st.sentAt, f)
		if st.delayAvg == 0 {
			st.delayAvg = d
		} else {
			st.delayAvg = st.delayAvg*0.8 + d*0.2
		}
		if st.delayMin == 0 || d < st.delayMin {
			st.delayMin = d
		}
		st.statMu.Lock()
		st.statDelaySum += d
		st.statDelayN++
		st.statMu.Unlock()
	}
	st.sentMu.Unlock()
	select {
	case st.ackCh <- struct{}{}:
	default:
	}
}

func (st *Streamer) SetView(mode string, index int) {
	st.mu.Lock()
	if mode == "all" || mode == "single" {
		st.mode = mode
	}
	st.index = index
	st.mu.Unlock()
	st.full.Store(true)
}

func (st *Streamer) SetQuality(q string) {
	if q != "auto" && q != "speed" && q != "balanced" && q != "quality" {
		return
	}
	st.mu.Lock()
	st.quality = q
	st.mu.Unlock()
	st.full.Store(true)
}

func (st *Streamer) CurrentRect() Rect {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.rect
}

// 자동 화질 판단 (1초마다)
//
//	보낸 화면이 그려지기까지 시간이 기본 지연보다 크게 늘면 → 한 단계 낮춤
//	계속 여유가 있으면 → 4초마다 한 단계 올림
func (st *Streamer) adapt(lastChange *time.Time) bool {
	st.sentMu.Lock()
	avg, base := st.delayAvg, st.delayMin
	// 오래된 기록 정리 (응답이 안 온 화면)
	for id, t := range st.sentAt {
		if time.Since(t) > 5*time.Second {
			delete(st.sentAt, id)
		}
	}
	st.sentMu.Unlock()
	if avg == 0 {
		return false
	}
	since := time.Since(*lastChange)
	switch {
	case avg > 700 && st.level > 1 && since > 1500*time.Millisecond:
		st.level -= 2 // 많이 밀리면 두 단계씩 빠르게
	case (avg > base+180 || avg > 400) && st.level > 0 && since > 1500*time.Millisecond:
		st.level--
	case avg < base+60 && st.level < len(qLevels)-1 && since > 4*time.Second:
		st.level++
	default:
		return false
	}
	*lastChange = time.Now()
	// 기본 지연값은 천천히 잊음 (회선이 바뀌는 경우 대비)
	st.sentMu.Lock()
	st.delayMin = st.delayMin*0.9 + st.delayAvg*0.1
	st.sentMu.Unlock()
	return true
}

func (st *Streamer) Run() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer func() {
		if r := recover(); r != nil {
			log.Printf("streamer panic: %v", r)
		}
	}()

	capt := newCapturer()
	defer capt.Close()
	defer func() {
		if st.vpipe != nil {
			st.vpipe.Stop()
		}
	}()

	mons := enumMonitors()
	lastEnum := time.Now()
	var prev, scaleBuf []byte
	var lastSig string
	var frameID uint32
	enc := newTileEncoder()
	lastSend := time.Now()
	lastAdapt, lastLevelChange := time.Now(), time.Now()
	lastLevelSent := -1
	lastCursor := ""
	var ts []tileState // 타일별 상태 (멈춘 부분 선명하게)

	for {
		select {
		case <-st.s.closed:
			return
		default:
		}
		st.mu.Lock()
		quality := st.quality
		st.mu.Unlock()
		auto := quality == "auto"
		if !auto {
			st.level = manualLevel(quality)
		} else if time.Since(lastAdapt) > time.Second && st.vpipe == nil {
			lastAdapt = time.Now()
			st.adapt(&lastLevelChange)
		}
		lv := qLevels[st.level]
		if st.level != lastLevelSent {
			lastLevelSent = st.level
			st.s.sendCtl(map[string]any{"t": "qlevel", "level": st.level, "name": lv.name, "auto": auto})
		}
		fps := getConfig().MaxFPS
		if lv.fps < fps {
			fps = lv.fps
		}
		if fps < 5 {
			fps = 5
		}
		if fps > 60 {
			fps = 60
		}
		interval := time.Second / time.Duration(fps)
		t0 := time.Now()

		// 원격 마우스 커서 모양 (글자 입력 I자, 손가락, 크기 조절 등)
		if c := cursorName(); c != lastCursor {
			lastCursor = c
			st.s.sendCtl(map[string]any{"t": "cursor", "c": c})
		}

		// 하드웨어 영상으로 보낼 수 있으면 그쪽으로 (JPEG 처리는 건너뜀)
		if time.Since(lastEnum) > time.Second {
			mons = enumMonitors()
			lastEnum = time.Now()
		}
		if st.videoStep(mons, auto, &lastSig, &prev) {
			continue
		}

		// 흐름 제어: 브라우저가 그리기를 끝낸(ack) 프레임만큼만 앞서 보냄 → 지연 누적 방지
		if st.inflight.Load() >= 2 {
			if time.Since(lastSend) > 3*time.Second {
				st.inflight.Store(0)
			} else {
				select {
				case <-st.ackCh:
				case <-time.After(10 * time.Millisecond):
				case <-st.s.closed:
					return
				}
				continue
			}
		}
		if st.s.videoBuffered() > 2<<20 {
			time.Sleep(5 * time.Millisecond)
			continue
		}

		if time.Since(lastEnum) > time.Second {
			mons = enumMonitors()
			lastEnum = time.Now()
		}
		st.mu.Lock()
		mode, index := st.mode, st.index
		if index >= len(mons) || index < 0 {
			index = 0
			st.index = 0
		}
		var rect Rect
		if mode == "all" || len(mons) == 0 {
			rect = virtualRect()
		} else {
			rect = mons[index].Rect
		}
		st.rect = rect
		st.mu.Unlock()

		q, half := lv.q, lv.half
		sig := fmt.Sprint(rect, mode, index, quality, half, mons)
		w, h := rect.W, rect.H
		if half {
			w, h = w/2, h/2
		}
		if sig != lastSig {
			lastSig = sig
			info := map[string]any{"w": w, "h": h, "mode": mode, "index": index, "quality": quality, "monitors": monList(mons, virtualRect())}
			jb, _ := json.Marshal(info)
			st.s.sendVideo(append([]byte{msgScreen}, jb...))
			prev = nil
		}

		pix, stride, err := capt.Grab(rect)
		if err != nil {
			time.Sleep(200 * time.Millisecond)
			continue
		}
		if half {
			pix, stride = downscaleHalf(pix, stride, rect.W, rect.H, &scaleBuf)
		}

		forceAll := st.full.Swap(false)
		if prev == nil || len(prev) != w*h*4 {
			prev = make([]byte, w*h*4)
			forceAll = true
		}
		tiles := diffTiles(pix, stride, prev, w, h, forceAll)

		// 타일 상태: 방금 바뀐 곳은 '흐릿함(lossy)'으로 표시
		cols := (w + tileSize - 1) / tileSize
		rows := (h + tileSize - 1) / tileSize
		if len(ts) != cols*rows {
			ts = make([]tileState, cols*rows)
		}
		now := time.Now()
		for _, t := range tiles {
			i := (t.Y/tileSize)*cols + t.X/tileSize
			ts[i] = tileState{lossy: true, changedAt: now}
		}
		// 0.35초 넘게 그대로인 흐릿한 부분은 선명하게(무손실) 다시 보냄 — 한 번에 조금씩
		var refine []Rect
		if lv.refine {
			for i := range ts {
				if len(refine) >= 24 {
					break
				}
				if ts[i].lossy && now.Sub(ts[i].changedAt) > 350*time.Millisecond {
					tx, ty := (i%cols)*tileSize, (i/cols)*tileSize
					refine = append(refine, Rect{tx, ty, min(tileSize, w-tx), min(tileSize, h-ty)})
					ts[i].lossy = false
				}
			}
		}
		if len(tiles) == 0 && len(refine) == 0 {
			// 1초 넘게 화면이 그대로면 초당 20번만 확인 (CPU 절약, 첫 변화는 최대 50ms 안에 잡힘)
			if time.Since(lastSend) > time.Second && interval < 50*time.Millisecond {
				interval = 50 * time.Millisecond
			}
			sleepRest(t0, interval)
			continue
		}
		out := enc.Encode(pix, stride, tiles, q)
		// 선명하게 다시 보낼 부분은 저장해 둔 화면(prev)에서 무손실로
		out = append(out, enc.EncodePNG(prev, w*4, refine)...)
		ntiles := len(tiles) + len(refine)
		ok := true
		relay := !st.s.p2p.Load()
		var batch []byte
		if relay {
			batch = make([]byte, 1, 64<<10)
			batch[0] = msgBatch
		}
		for _, m := range out {
			if m == nil {
				continue
			}
			if relay {
				batch = binary.LittleEndian.AppendUint32(batch, uint32(len(m)))
				batch = append(batch, m...)
				continue
			}
			if err := st.s.sendVideo(m); err != nil {
				ok = false
				break
			}
		}
		if !ok {
			// 전송 실패 → 다음에 전체 다시
			st.full.Store(true)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		frameID++
		e := make([]byte, 7)
		e[0] = msgEnd
		binary.LittleEndian.PutUint32(e[1:], frameID)
		binary.LittleEndian.PutUint16(e[5:], uint16(ntiles))
		if relay {
			batch = binary.LittleEndian.AppendUint32(batch, uint32(len(e)))
			batch = append(batch, e...)
			if err := st.s.sendVideo(batch); err != nil {
				st.full.Store(true)
				time.Sleep(100 * time.Millisecond)
				continue
			}
		} else {
			st.s.sendVideo(e)
		}
		st.inflight.Add(1)
		lastSend = time.Now()
		st.statMu.Lock()
		st.statFrames++
		st.statSecs[lastSend.Unix()] = struct{}{}
		st.statWorkMs += float64(lastSend.Sub(t0).Microseconds()) / 1000
		for _, o := range out {
			st.statBytes += int64(len(o))
		}
		st.statLevels[st.level]++
		st.statMu.Unlock()
		st.sentMu.Lock()
		st.sentAt[frameID] = lastSend
		st.sentMu.Unlock()
		sleepRest(t0, interval)
	}
}

type tileState struct {
	lossy     bool
	changedAt time.Time
}

func monList(mons []Monitor, v Rect) []map[string]any {
	out := make([]map[string]any, 0, len(mons))
	for _, m := range mons {
		out = append(out, map[string]any{"x": m.X - v.X, "y": m.Y - v.Y, "w": m.W, "h": m.H, "primary": m.Primary})
	}
	return out
}

func sleepRest(t0 time.Time, interval time.Duration) {
	if d := interval - time.Since(t0); d > 0 {
		time.Sleep(d)
	}
}

// 바뀐 타일만 골라내고 prev 갱신
func diffTiles(pix []byte, stride int, prev []byte, w, h int, all bool) []Rect {
	var tiles []Rect
	pstride := w * 4
	for ty := 0; ty < h; ty += tileSize {
		th := min(tileSize, h-ty)
		for tx := 0; tx < w; tx += tileSize {
			tw := min(tileSize, w-tx)
			changed := all
			if !changed {
				for y := ty; y < ty+th; y++ {
					a := pix[y*stride+tx*4 : y*stride+(tx+tw)*4]
					b := prev[y*pstride+tx*4 : y*pstride+(tx+tw)*4]
					if !bytes.Equal(a, b) {
						changed = true
						break
					}
				}
			}
			if changed {
				for y := ty; y < ty+th; y++ {
					copy(prev[y*pstride+tx*4:y*pstride+(tx+tw)*4], pix[y*stride+tx*4:y*stride+(tx+tw)*4])
				}
				tiles = append(tiles, Rect{tx, ty, tw, th})
			}
		}
	}
	return tiles
}

func downscaleHalf(pix []byte, stride, w, h int, buf *[]byte) ([]byte, int) {
	nw, nh := w/2, h/2
	need := nw * nh * 4
	if cap(*buf) < need {
		*buf = make([]byte, need)
	}
	out := (*buf)[:need]
	ns := nw * 4
	for y := 0; y < nh; y++ {
		r0 := pix[(2*y)*stride:]
		r1 := pix[(2*y+1)*stride:]
		o := out[y*ns:]
		for x := 0; x < nw; x++ {
			i := x * 8
			j := x * 4
			o[j] = byte((int(r0[i]) + int(r0[i+4]) + int(r1[i]) + int(r1[i+4])) >> 2)
			o[j+1] = byte((int(r0[i+1]) + int(r0[i+5]) + int(r1[i+1]) + int(r1[i+5])) >> 2)
			o[j+2] = byte((int(r0[i+2]) + int(r0[i+6]) + int(r1[i+2]) + int(r1[i+6])) >> 2)
			o[j+3] = 255
		}
	}
	return out, ns
}

// 병렬 타일 인코더. 결과는 바로 보낼 수 있는 메시지: [type][x][y][w][h][이미지...]
type tileEncoder struct {
	workers int
	pool    sync.Pool     // 타일 크기 RGBA 작업 버퍼
	pngBufs pngBufferPool // PNG 압축기 재사용 (타일마다 1MB 넘게 새로 만들지 않게)
}

type pngBufferPool struct{ p sync.Pool }

func (b *pngBufferPool) Get() *png.EncoderBuffer {
	e, _ := b.p.Get().(*png.EncoderBuffer)
	return e
}
func (b *pngBufferPool) Put(e *png.EncoderBuffer) { b.p.Put(e) }

func newTileEncoder() *tileEncoder {
	n := runtime.NumCPU()
	if n > 8 {
		n = 8
	}
	if n < 1 {
		n = 1
	}
	return &tileEncoder{workers: n, pool: sync.Pool{New: func() any {
		return image.NewRGBA(image.Rect(0, 0, tileSize, tileSize))
	}}}
}

const tileHdr = 9

// tiles 를 병렬로 encode 해서 메시지로 만듦. encode 는 buf 뒤에 이미지 바이트를 덧붙이고 메시지 종류를 돌려줌
func (e *tileEncoder) each(pix []byte, stride int, tiles []Rect, encode func(buf *bytes.Buffer, img *image.RGBA) (byte, error)) [][]byte {
	out := make([][]byte, len(tiles))
	var next atomic.Int32
	var wg sync.WaitGroup
	for range min(e.workers, len(tiles)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			img := e.pool.Get().(*image.RGBA)
			defer e.pool.Put(img)
			var buf bytes.Buffer
			for {
				i := int(next.Add(1)) - 1
				if i >= len(tiles) {
					return
				}
				t := tiles[i]
				sub := &image.RGBA{Pix: img.Pix, Stride: img.Stride, Rect: image.Rect(0, 0, t.W, t.H)}
				for y := 0; y < t.H; y++ { // BGRA → RGBA
					src := pix[(t.Y+y)*stride+t.X*4 : (t.Y+y)*stride+(t.X+t.W)*4]
					dst := sub.Pix[y*sub.Stride : y*sub.Stride+t.W*4]
					for x := 0; x < len(src); x += 4 {
						dst[x], dst[x+1], dst[x+2], dst[x+3] = src[x+2], src[x+1], src[x], 255
					}
				}
				buf.Reset()
				buf.Write(make([]byte, tileHdr))
				typ, err := encode(&buf, sub)
				if err != nil {
					continue
				}
				m := bytes.Clone(buf.Bytes())
				m[0] = typ
				binary.LittleEndian.PutUint16(m[1:], uint16(t.X))
				binary.LittleEndian.PutUint16(m[3:], uint16(t.Y))
				binary.LittleEndian.PutUint16(m[5:], uint16(t.W))
				binary.LittleEndian.PutUint16(m[7:], uint16(t.H))
				out[i] = m
			}
		}()
	}
	wg.Wait()
	return out
}

// jpeg.Encode 는 Flush 가 있는 writer 면 중간 버퍼(bufio)를 따로 만들지 않음
type flushBuf struct{ *bytes.Buffer }

func (flushBuf) Flush() error { return nil }

func (e *tileEncoder) Encode(pix []byte, stride int, tiles []Rect, q int) [][]byte {
	opt := &jpeg.Options{Quality: q}
	return e.each(pix, stride, tiles, func(buf *bytes.Buffer, img *image.RGBA) (byte, error) {
		return msgTile, jpeg.Encode(flushBuf{buf}, img, opt)
	})
}

// 무손실(PNG) 인코딩. 사진처럼 복잡해서 너무 커지면 고화질 JPEG 로 대신
func (e *tileEncoder) EncodePNG(pix []byte, stride int, tiles []Rect) [][]byte {
	enc := png.Encoder{CompressionLevel: png.BestSpeed, BufferPool: &e.pngBufs}
	return e.each(pix, stride, tiles, func(buf *bytes.Buffer, img *image.RGBA) (byte, error) {
		if err := enc.Encode(buf, img); err != nil {
			return 0, err
		}
		if buf.Len() > tileHdr+48<<10 {
			// 사진 같은 영역: 무손실은 너무 큼 → 아주 높은 화질 JPEG
			buf.Truncate(tileHdr)
			return msgTile, jpeg.Encode(flushBuf{buf}, img, &jpeg.Options{Quality: 95})
		}
		return msgTilePNG, nil
	})
}
