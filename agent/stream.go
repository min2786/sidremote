package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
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
	msgTile   = 1 // [1][x u16][y u16][w u16][h u16][jpeg...]
	msgEnd    = 2 // [2][frameId u32][tiles u16]
	msgScreen = 3 // [3][json]
	msgBatch  = 4 // [4]{[len u32][msg]}... 중계 모드에서 한 화면 분량을 한 번에
)

type Streamer struct {
	s *Session

	mu      sync.Mutex
	mode    string // all | single
	index   int
	quality string
	rect    Rect

	full      atomic.Bool
	inflight  atomic.Int32
	ackCh     chan struct{}
	lastSendN atomic.Int64
}

func newStreamer(s *Session) *Streamer {
	c := getConfig()
	mons := enumMonitors()
	st := &Streamer{s: s, mode: "single", quality: c.Quality, ackCh: make(chan struct{}, 4)}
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
	if q != "speed" && q != "balanced" && q != "quality" {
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

func qualityParams(q string) (jpegQ int, half bool) {
	switch q {
	case "speed":
		return 50, true
	case "quality":
		return 88, false
	}
	return 70, false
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

	mons := enumMonitors()
	lastEnum := time.Now()
	var prev, scaleBuf []byte
	var lastSig string
	var frameID uint32
	enc := newTileEncoder()
	lastSend := time.Now()

	for {
		select {
		case <-st.s.closed:
			return
		default:
		}
		fps := getConfig().MaxFPS
		if fps < 5 {
			fps = 5
		}
		if fps > 60 {
			fps = 60
		}
		interval := time.Second / time.Duration(fps)
		t0 := time.Now()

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
		mode, index, quality := st.mode, st.index, st.quality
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

		q, half := qualityParams(quality)
		sig := fmt.Sprint(rect, mode, index, quality, mons)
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
		if len(tiles) == 0 {
			sleepRest(t0, interval)
			continue
		}
		out := enc.Encode(pix, stride, tiles, q)
		ok := true
		relay := !st.s.p2p.Load()
		var batch []byte
		if relay {
			batch = make([]byte, 1, 64<<10)
			batch[0] = msgBatch
		}
		for i, t := range tiles {
			if out[i] == nil {
				continue
			}
			m := make([]byte, 9+len(out[i]))
			m[0] = msgTile
			binary.LittleEndian.PutUint16(m[1:], uint16(t.X))
			binary.LittleEndian.PutUint16(m[3:], uint16(t.Y))
			binary.LittleEndian.PutUint16(m[5:], uint16(t.W))
			binary.LittleEndian.PutUint16(m[7:], uint16(t.H))
			copy(m[9:], out[i])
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
		binary.LittleEndian.PutUint16(e[5:], uint16(len(tiles)))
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
		sleepRest(t0, interval)
	}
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

// 병렬 JPEG 인코더
type tileEncoder struct {
	workers int
	pool    sync.Pool
}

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

func (e *tileEncoder) Encode(pix []byte, stride int, tiles []Rect, q int) [][]byte {
	out := make([][]byte, len(tiles))
	var next atomic.Int32
	var wg sync.WaitGroup
	n := min(e.workers, len(tiles))
	for w := 0; w < n; w++ {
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
				for y := 0; y < t.H; y++ {
					src := pix[(t.Y+y)*stride+t.X*4 : (t.Y+y)*stride+(t.X+t.W)*4]
					dst := sub.Pix[y*sub.Stride : y*sub.Stride+t.W*4]
					for x := 0; x < len(src); x += 4 {
						dst[x] = src[x+2]
						dst[x+1] = src[x+1]
						dst[x+2] = src[x]
						dst[x+3] = 255
					}
				}
				buf.Reset()
				if err := jpeg.Encode(&buf, sub, &jpeg.Options{Quality: q}); err == nil {
					out[i] = append([]byte(nil), buf.Bytes()...)
				}
			}
		}()
	}
	wg.Wait()
	return out
}
