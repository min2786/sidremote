package main

// 파일 주고받기. 파일은 서버에 저장되지 않고 두 컴퓨터 사이에서 바로 전달됨
// (P2P 'file' 채널, 안 되면 서버 중계 — 중계 시에도 저장 없이 통과만)
//
// 바이너리 메시지
//   [20][json]            제어 메시지 (양방향)
//   [21][id u32][data]    올리기 조각 (브라우저 → 이 컴퓨터)
//   [22][id u32][data]    내려받기 조각 (이 컴퓨터 → 브라우저)

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"
)

const (
	msgFileCtl  = 20
	msgFilePut  = 21
	msgFileGet  = 22
	fileWindow  = 8 << 20 // 받는 쪽 확인 전에 미리 보낼 수 있는 양
	maxListSize = 5000
)

type fileMsg struct {
	T     string `json:"t"`
	Req   int    `json:"req,omitempty"`
	ID    uint32 `json:"id,omitempty"`
	Path  string `json:"path,omitempty"`
	Dir   string `json:"dir,omitempty"`
	Name  string `json:"name,omitempty"`
	Size  int64  `json:"size,omitempty"`
	N     int64  `json:"n,omitempty"`
	Error string `json:"error,omitempty"`
}

type putState struct {
	f        *os.File
	tmp      string
	final    string
	name     string
	size     int64
	received int64
	lastAck  int64
}

type getState struct {
	cancel chan struct{}
	acked  chan int64
}

type fileXfer struct {
	s    *Session
	mu   sync.Mutex
	puts map[uint32]*putState
	gets map[uint32]*getState
}

func newFileXfer(s *Session) *fileXfer {
	return &fileXfer{s: s, puts: map[uint32]*putState{}, gets: map[uint32]*getState{}}
}

func (x *fileXfer) chunkSize() int {
	if x.s.p2p.Load() {
		return 60 << 10
	}
	return 512 << 10
}

func (x *fileXfer) send(b []byte) error {
	x.s.mu.Lock()
	dc := x.s.fileDC
	x.s.mu.Unlock()
	if x.s.p2p.Load() && dc != nil && dc.ReadyState() == webrtc.DataChannelStateOpen {
		// 보내기 버퍼가 너무 차면 잠깐 기다림
		for dc.BufferedAmount() > 4<<20 {
			select {
			case <-x.s.closed:
				return errors.New("closed")
			case <-time.After(5 * time.Millisecond):
			}
		}
		return dc.Send(b)
	}
	return x.s.hub.SendBinary(x.s.sid, b)
}

func (x *fileXfer) ctl(v fileMsg) {
	b, _ := json.Marshal(v)
	x.send(append([]byte{msgFileCtl}, b...))
}

func (x *fileXfer) Handle(data []byte) {
	if len(data) < 1 || !x.s.authed.Load() {
		return
	}
	switch data[0] {
	case msgFileCtl:
		var m fileMsg
		if json.Unmarshal(data[1:], &m) != nil {
			return
		}
		x.handleCtl(m)
	case msgFilePut:
		if len(data) < 5 {
			return
		}
		x.putChunk(binary.LittleEndian.Uint32(data[1:5]), data[5:])
	}
}

func (x *fileXfer) handleCtl(m fileMsg) {
	switch m.T {
	case "ls":
		go x.list(m.Req, m.Path)
	case "put":
		x.putStart(m)
	case "put-end":
		x.putEnd(m.ID)
	case "get":
		go x.get(m.ID, m.Path)
	case "get-ack":
		x.mu.Lock()
		g := x.gets[m.ID]
		x.mu.Unlock()
		if g != nil {
			select {
			case g.acked <- m.N:
			default:
			}
		}
	case "cancel":
		x.cancel(m.ID)
	}
}

// ---------- 폴더 목록 ----------
type fileEntry struct {
	N string `json:"n"`
	D bool   `json:"d,omitempty"`
	S int64  `json:"s,omitempty"`
	M int64  `json:"m,omitempty"`
}

func (x *fileXfer) list(req int, path string) {
	out := map[string]any{"t": "ls", "req": req, "path": path}
	if path == "" {
		// 처음 화면: 자주 쓰는 폴더 + 드라이브
		out["places"] = userPlaces()
		out["entries"] = []fileEntry{}
		var drives []fileEntry
		for _, d := range listDrives() {
			drives = append(drives, fileEntry{N: d, D: true})
		}
		out["drives"] = drives
		b, _ := json.Marshal(out)
		x.send(append([]byte{msgFileCtl}, b...))
		return
	}
	path = filepath.Clean(path)
	ents, err := os.ReadDir(path)
	if err != nil {
		out["error"] = "폴더를 열 수 없습니다: " + friendlyErr(err)
	} else {
		list := make([]fileEntry, 0, len(ents))
		for _, e := range ents {
			name := e.Name()
			if strings.HasPrefix(name, "$") || name == "desktop.ini" || name == "Thumbs.db" {
				continue
			}
			fe := fileEntry{N: name, D: e.IsDir()}
			if info, err := e.Info(); err == nil {
				fe.M = info.ModTime().Unix()
				if !fe.D {
					fe.S = info.Size()
				}
				// 바로 가기 폴더(심볼릭 링크) 처리
				if info.Mode()&os.ModeSymlink != 0 {
					if st, err := os.Stat(filepath.Join(path, name)); err == nil && st.IsDir() {
						fe.D = true
					}
				}
			}
			list = append(list, fe)
			if len(list) >= maxListSize {
				out["truncated"] = true
				break
			}
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].D != list[j].D {
				return list[i].D
			}
			return strings.ToLower(list[i].N) < strings.ToLower(list[j].N)
		})
		out["entries"] = list
	}
	parent := filepath.Dir(path)
	if parent == path {
		parent = "" // 드라이브 맨 위 → 처음 화면
	}
	out["path"] = path
	out["parent"] = parent
	b, _ := json.Marshal(out)
	x.send(append([]byte{msgFileCtl}, b...))
}

func friendlyErr(err error) string {
	switch {
	case errors.Is(err, os.ErrPermission):
		return "권한이 없습니다"
	case errors.Is(err, os.ErrNotExist):
		return "없는 경로입니다"
	}
	return err.Error()
}

// ---------- 올리기 (브라우저 → 이 컴퓨터) ----------
func safeName(n string) string {
	n = filepath.Base(strings.ReplaceAll(n, "\\", "/"))
	n = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"/\|?*`, r) || r < 32 {
			return '_'
		}
		return r
	}, n)
	n = strings.TrimSpace(strings.TrimRight(n, ". "))
	if n == "" || n == "." || n == ".." {
		n = "파일"
	}
	return n
}

func uniquePath(dir, name string) string {
	p := filepath.Join(dir, name)
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
		return p
	}
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 1; i < 1000; i++ {
		p = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", base, i, ext))
		if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
			return p
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%s-%d%s", base, time.Now().Unix(), ext))
}

func (x *fileXfer) putStart(m fileMsg) {
	dir := m.Dir
	if dir == "" {
		dir = defaultReceiveDir()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		x.ctl(fileMsg{T: "put-err", ID: m.ID, Error: "폴더를 만들 수 없습니다: " + friendlyErr(err)})
		return
	}
	name := safeName(m.Name)
	final := uniquePath(dir, name)
	tmp := final + ".sidpart"
	f, err := os.Create(tmp)
	if err != nil {
		x.ctl(fileMsg{T: "put-err", ID: m.ID, Error: "파일을 만들 수 없습니다: " + friendlyErr(err)})
		return
	}
	x.mu.Lock()
	x.puts[m.ID] = &putState{f: f, tmp: tmp, final: final, name: name, size: m.Size}
	x.mu.Unlock()
	x.ctl(fileMsg{T: "put-ready", ID: m.ID, Path: final})
}

func (x *fileXfer) putChunk(id uint32, data []byte) {
	x.mu.Lock()
	p := x.puts[id]
	x.mu.Unlock()
	if p == nil {
		return
	}
	if _, err := p.f.Write(data); err != nil {
		x.abortPut(id, "저장 실패: "+friendlyErr(err))
		return
	}
	p.received += int64(len(data))
	if p.received-p.lastAck >= 1<<20 {
		p.lastAck = p.received
		x.ctl(fileMsg{T: "put-ack", ID: id, N: p.received})
	}
}

func (x *fileXfer) putEnd(id uint32) {
	x.mu.Lock()
	p := x.puts[id]
	delete(x.puts, id)
	x.mu.Unlock()
	if p == nil {
		return
	}
	p.f.Close()
	if p.size > 0 && p.received != p.size {
		os.Remove(p.tmp)
		x.ctl(fileMsg{T: "put-err", ID: id, Error: "파일이 끝까지 전달되지 않았습니다"})
		return
	}
	if err := os.Rename(p.tmp, p.final); err != nil {
		os.Remove(p.tmp)
		x.ctl(fileMsg{T: "put-err", ID: id, Error: "저장 실패: " + friendlyErr(err)})
		return
	}
	x.ctl(fileMsg{T: "put-done", ID: id, Path: p.final, N: p.received})
	x.s.audit("file-upload", fmt.Sprintf("%s (%s) → %s", p.name, humanSize(p.received), filepath.Dir(p.final)))
	log.Printf("file received: %s (%d bytes)", p.final, p.received)
}

func (x *fileXfer) abortPut(id uint32, msg string) {
	x.mu.Lock()
	p := x.puts[id]
	delete(x.puts, id)
	x.mu.Unlock()
	if p == nil {
		return
	}
	p.f.Close()
	os.Remove(p.tmp)
	if msg != "" {
		x.ctl(fileMsg{T: "put-err", ID: id, Error: msg})
	}
}

// ---------- 내려받기 (이 컴퓨터 → 브라우저) ----------
func (x *fileXfer) get(id uint32, path string) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		x.ctl(fileMsg{T: "get-err", ID: id, Error: "파일을 열 수 없습니다: " + friendlyErr(err)})
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		x.ctl(fileMsg{T: "get-err", ID: id, Error: "파일이 아닙니다"})
		return
	}
	g := &getState{cancel: make(chan struct{}), acked: make(chan int64, 16)}
	x.mu.Lock()
	x.gets[id] = g
	x.mu.Unlock()
	defer func() {
		x.mu.Lock()
		delete(x.gets, id)
		x.mu.Unlock()
	}()
	x.ctl(fileMsg{T: "get-start", ID: id, Name: st.Name(), Size: st.Size()})

	var sent, acked int64
	buf := make([]byte, 5+x.chunkSize())
	buf[0] = msgFileGet
	binary.LittleEndian.PutUint32(buf[1:5], id)
	for {
		// 받는 쪽이 따라올 때까지 기다림 (서버 메모리·버퍼가 쌓이지 않게)
		for sent-acked >= fileWindow {
			select {
			case n := <-g.acked:
				acked = n
			case <-g.cancel:
				return
			case <-x.s.closed:
				return
			case <-time.After(30 * time.Second):
				x.ctl(fileMsg{T: "get-err", ID: id, Error: "응답이 없어 중단했습니다"})
				return
			}
		}
		select {
		case n := <-g.acked:
			acked = n
		case <-g.cancel:
			return
		case <-x.s.closed:
			return
		default:
		}
		n, err := f.Read(buf[5:])
		if n > 0 {
			if e := x.send(append([]byte(nil), buf[:5+n]...)); e != nil {
				return
			}
			sent += int64(n)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			x.ctl(fileMsg{T: "get-err", ID: id, Error: "읽기 실패: " + friendlyErr(err)})
			return
		}
	}
	x.ctl(fileMsg{T: "get-end", ID: id, N: sent})
	x.s.audit("file-download", fmt.Sprintf("%s (%s)", path, humanSize(sent)))
}

func (x *fileXfer) cancel(id uint32) {
	x.mu.Lock()
	g := x.gets[id]
	x.mu.Unlock()
	if g != nil {
		select {
		case <-g.cancel:
		default:
			close(g.cancel)
		}
	}
	x.abortPut(id, "")
}

func (x *fileXfer) Close() {
	x.mu.Lock()
	ids := make([]uint32, 0)
	for id := range x.puts {
		ids = append(ids, id)
	}
	for id := range x.gets {
		ids = append(ids, id)
	}
	x.mu.Unlock()
	for _, id := range ids {
		x.cancel(id)
	}
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1fGB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1fMB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0fKB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%dB", n)
}
