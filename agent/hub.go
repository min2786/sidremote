package main

import (
	"context"
	"encoding/json"
	"log"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// Hub: 중계 서버(Cloudflare)와의 상시 연결. 신호 교환 및 P2P 실패 시 화면 중계에 사용.
type Hub struct {
	mu       sync.Mutex
	conn     *websocket.Conn
	wmu      sync.Mutex
	sessions map[string]*Session

	connected      atomic.Bool
	approved       atomic.Bool
	updateRequired atomic.Bool  // 서버가 이 버전으로는 원격 접속을 받지 않음
	minVersion     atomic.Value // string
	lastErr        atomic.Value // string

	reconnect chan struct{}

	onUpdateRequest func() // 관리 웹페이지에서 '업데이트' 요청
}

func newHub() *Hub {
	h := &Hub{sessions: map[string]*Session{}, reconnect: make(chan struct{}, 1)}
	h.lastErr.Store("")
	h.minVersion.Store("")
	return h
}

func (h *Hub) MinVersion() string { v, _ := h.minVersion.Load().(string); return v }

func (h *Hub) Reconnect() {
	h.mu.Lock()
	c := h.conn
	h.mu.Unlock()
	if c != nil {
		c.Close()
	}
	select {
	case h.reconnect <- struct{}{}:
	default:
	}
}

func agentURL(c Config) string {
	base := strings.TrimRight(strings.TrimSpace(c.ServerURL), "/")
	base = strings.Replace(base, "https://", "wss://", 1)
	base = strings.Replace(base, "http://", "ws://", 1)
	q := url.Values{}
	q.Set("id", c.AgentID)
	q.Set("secret", c.AgentSecret)
	q.Set("name", c.Name)
	q.Set("version", Version)
	q.Set("os", runtime.GOOS)
	q.Set("mode", runMode())
	q.Set("proto", itoa(ProtoVersion))
	return base + "/ws/agent?" + q.Encode()
}

func (h *Hub) Run(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		c := getConfig()
		d := websocket.Dialer{HandshakeTimeout: 15 * time.Second, EnableCompression: false}
		conn, resp, err := d.DialContext(ctx, agentURL(c), nil)
		if err != nil {
			msg := err.Error()
			if resp != nil && resp.StatusCode == 403 {
				msg = "서버에서 이 컴퓨터를 거부했습니다 (ID 충돌)"
			}
			h.lastErr.Store(msg)
			log.Printf("hub connect: %v", err)
			select {
			case <-time.After(backoff):
			case <-h.reconnect:
			case <-ctx.Done():
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
		h.lastErr.Store("")
		h.mu.Lock()
		h.conn = conn
		h.mu.Unlock()
		h.connected.Store(true)
		stateChanged()
		log.Printf("hub connected")
		h.readLoop(conn)
		h.connected.Store(false)
		stateChanged()
		h.mu.Lock()
		h.conn = nil
		h.mu.Unlock()
		// 서버 연결이 끊기면 중계 중인 세션은 유지 불가 → P2P 세션은 유지
		h.mu.Lock()
		for _, s := range h.sessions {
			if !s.p2p.Load() {
				go s.Close()
			}
		}
		h.mu.Unlock()
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
		}
	}
}

func (h *Hub) readLoop(conn *websocket.Conn) {
	conn.SetReadLimit(4 << 20)
	conn.SetReadDeadline(time.Now().Add(70 * time.Second))
	done := make(chan struct{})
	defer close(done)
	go func() {
		t := time.NewTicker(25 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				h.writeRaw(websocket.TextMessage, []byte("ping"))
			}
		}
	}()
	for {
		typ, data, err := conn.ReadMessage()
		if err != nil {
			log.Printf("hub read: %v", err)
			conn.Close()
			return
		}
		conn.SetReadDeadline(time.Now().Add(70 * time.Second))
		if typ == websocket.BinaryMessage {
			// 중계 모드 파일 조각: [sid 길이][sid][payload]
			if len(data) > 1 && int(data[0])+1 <= len(data) {
				sid := string(data[1 : 1+int(data[0])])
				if s := h.get(sid); s != nil {
					s.xfer.Handle(data[1+int(data[0]):])
				}
			}
			continue
		}
		if string(data) == "pong" {
			continue
		}
		var m struct {
			T        string `json:"t"`
			Sid      string `json:"sid"`
			User     string `json:"user"`
			Approved bool   `json:"approved"`
			Name     string `json:"name"`
			UpdReq   bool   `json:"updateRequired"`
			MinVer   string `json:"minVersion"`
			Rid      string `json:"rid"`
		}
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		switch m.T {
		case "status":
			h.approved.Store(m.Approved)
			stateChanged()
			was := h.updateRequired.Swap(m.UpdReq)
			h.minVersion.Store(m.MinVer)
			if m.UpdReq && !was {
				log.Printf("server requires update (min %s)", m.MinVer)
				overlayNotify("SID Remote 업데이트가 필요합니다 · 지금 버전으로는 원격 접속이 안 됩니다", 15)
				notifySessionsChanged()
			}
		case "get-log": // 관리 페이지의 [로그] 버튼
			rid := m.Rid
			go h.SendJSON(map[string]any{"t": "log", "rid": rid, "text": collectLogs()})
		case "do-update":
			if h.onUpdateRequest != nil {
				h.onUpdateRequest()
			}
		case "open":
			s := newSession(h, m.Sid, m.User)
			h.mu.Lock()
			h.sessions[m.Sid] = s
			h.mu.Unlock()
			s.sendHub(map[string]any{"t": "hello", "name": getConfig().Name, "version": Version, "hasPassword": getConfig().PasswordHash != "", "caps": agentCaps()})
		case "close":
			if s := h.get(m.Sid); s != nil {
				go s.Close()
			}
		default:
			if s := h.get(m.Sid); s != nil {
				s.HandleMessage(data)
			}
		}
	}
}

func (h *Hub) get(sid string) *Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[sid]
}

func (h *Hub) remove(sid string) {
	h.mu.Lock()
	delete(h.sessions, sid)
	h.mu.Unlock()
}

func (h *Hub) Sessions() []*Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]*Session, 0, len(h.sessions))
	for _, s := range h.sessions {
		out = append(out, s)
	}
	return out
}

func (h *Hub) ActiveCount() int {
	n := 0
	for _, s := range h.Sessions() {
		if s.authed.Load() {
			n++
		}
	}
	return n
}

func (h *Hub) writeRaw(typ int, b []byte) error {
	h.mu.Lock()
	c := h.conn
	h.mu.Unlock()
	if c == nil {
		return errNotConnected
	}
	h.wmu.Lock()
	defer h.wmu.Unlock()
	c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return c.WriteMessage(typ, b)
}

func (h *Hub) SendJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return h.writeRaw(websocket.TextMessage, b)
}

// SendBinary: [sid 길이(1)][sid][payload]
func (h *Hub) SendBinary(sid string, payload []byte) error {
	buf := make([]byte, 1+len(sid)+len(payload))
	buf[0] = byte(len(sid))
	copy(buf[1:], sid)
	copy(buf[1+len(sid):], payload)
	return h.writeRaw(websocket.BinaryMessage, buf)
}

type hubErr string

func (e hubErr) Error() string { return string(e) }

const errNotConnected = hubErr("서버에 연결되지 않음")
