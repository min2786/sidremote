package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

//go:embed assets/settings.html
var settingsHTML []byte

// 이 컴퓨터에서만 열리는 설정 화면 (127.0.0.1 + 임의 토큰)
func (a *App) startSettingsServer() (string, error) {
	// 고정 포트 우선 → 업데이트로 다시 시작해도 열려 있던 설정 화면이 그대로 이어짐
	ln, err := net.Listen("tcp", "127.0.0.1:47821")
	if err != nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		return "", err
	}
	key := getConfig().SettingsKey
	if key == "" {
		key = randHex(16)
		updateConfig(func(c *Config) { c.SettingsKey = key })
	}
	mux := http.NewServeMux()

	authed := func(r *http.Request) bool {
		return r.URL.Query().Get("k") == key || r.Header.Get("X-Key") == key
	}
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(v)
	}

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" || !authed(r) {
			http.Error(w, "트레이 아이콘에서 '설정 열기'를 눌러 주세요.", 403)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(settingsHTML)
	})
	mux.HandleFunc("/logo.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(logoPNG)
	})
	mux.HandleFunc("/symbol.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(symbolPNG)
	})
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		if !authed(r) {
			http.Error(w, "forbidden", 403)
			return
		}
		writeJSON(w, a.stateSnapshot())
	})
	// SSE: 상태가 바뀔 때마다 화면으로 바로 밀어줌 (업데이트 진행, 연결 상태, 접속자 등)
	mux.HandleFunc("/api/events", func(w http.ResponseWriter, r *http.Request) {
		if !authed(r) {
			http.Error(w, "forbidden", 403)
			return
		}
		fl, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "stream unsupported", 500)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/event-stream; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		h.Set("Connection", "keep-alive")
		// 연결이 끊기면(업데이트로 다시 시작 등) 브라우저가 0.7초 뒤 자동으로 다시 연결
		io.WriteString(w, "retry: 700\n\n")
		var last []byte
		heartbeat := time.NewTicker(15 * time.Second)
		defer heartbeat.Stop()
		for {
			wait := stateWait()
			b, _ := json.Marshal(a.stateSnapshot())
			if !bytes.Equal(b, last) {
				last = b
				fmt.Fprintf(w, "event: state\ndata: %s\n\n", b)
				fl.Flush()
			}
			select {
			case <-r.Context().Done():
				return
			case <-wait:
				time.Sleep(50 * time.Millisecond) // 잇따른 변화는 한 번에
			case <-heartbeat.C:
				io.WriteString(w, ": ping\n\n")
				fl.Flush()
			case <-time.After(3 * time.Second): // 알림이 없는 변화(서버 연결 등)도 놓치지 않게
			}
		}
	})
	post := func(path string, fn func(w http.ResponseWriter, body map[string]any)) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			// 다른 사이트에서의 요청(CSRF) 차단: 사용자 정의 헤더 필수
			if r.Method != "POST" || r.Header.Get("X-Key") != key {
				http.Error(w, "forbidden", 403)
				return
			}
			var body map[string]any
			json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body)
			fn(w, body)
		})
	}
	post("/api/save", func(w http.ResponseWriter, b map[string]any) {
		str := func(k string) string { s, _ := b[k].(string); return strings.TrimSpace(s) }
		name := str("name")
		server := strings.TrimRight(str("serverUrl"), "/")
		pw, _ := b["password"].(string)
		if name == "" || utf8.RuneCountInString(name) > 40 {
			writeJSON(w, map[string]any{"ok": false, "error": "컴퓨터 이름은 1~40자로 입력하세요."})
			return
		}
		if server != "" && !strings.HasPrefix(server, "https://") && !strings.HasPrefix(server, "http://") {
			writeJSON(w, map[string]any{"ok": false, "error": "서버 주소는 https:// 로 시작해야 합니다."})
			return
		}
		var hash string
		if pw != "" {
			if utf8.RuneCountInString(pw) < 4 {
				writeJSON(w, map[string]any{"ok": false, "error": "비밀번호는 4자 이상으로 정하세요."})
				return
			}
			h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
			if err != nil {
				writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			hash = string(h)
		}
		old := getConfig()
		err := updateConfig(func(c *Config) {
			c.Name = name
			if server != "" {
				c.ServerURL = server
			}
			if hash != "" {
				c.PasswordHash = hash
			}
			if q := str("quality"); q == "auto" || q == "speed" || q == "balanced" || q == "quality" {
				if q != c.Quality {
					c.QualityPicked = true
				}
				c.Quality = q
			}
			if f, ok := b["maxFps"].(float64); ok && f >= 5 && f <= 60 {
				c.MaxFPS = int(f)
			}
		})
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if v, ok := b["autostart"].(bool); ok && v != autostartEnabled() {
			setAutostart(v)
		}
		nc := getConfig()
		if nc.Name != old.Name || nc.ServerURL != old.ServerURL {
			a.hub.Reconnect()
		}
		if hash != "" {
			// 비밀번호가 바뀌면 기존 원격 연결 종료
			a.DisconnectAll()
		}
		writeJSON(w, map[string]any{"ok": true})
	})
	post("/api/disconnect", func(w http.ResponseWriter, b map[string]any) {
		a.DisconnectAll()
		writeJSON(w, map[string]any{"ok": true})
	})
	post("/api/install-full", func(w http.ResponseWriter, b map[string]any) {
		if machineMode {
			writeJSON(w, map[string]any{"ok": true})
			return
		}
		if err := installFull(); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})
	post("/api/update", func(w http.ResponseWriter, b map[string]any) {
		go a.CheckUpdate(updLocal) // 진행 상황은 /api/state 로 실시간 확인
		writeJSON(w, map[string]any{"ok": true})
	})

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	a.onShutdown = func() { srv.Close() } // 다시 시작 전에 SSE 연결을 닫아 화면이 바로 알아채게
	go srv.Serve(ln)
	return "http://" + ln.Addr().String() + "/?k=" + key, nil
}

func (a *App) stateSnapshot() map[string]any {
	c := getConfig()
	sess := []map[string]any{}
	for _, s := range a.hub.Sessions() {
		if !s.authed.Load() {
			continue
		}
		sess = append(sess, map[string]any{"user": s.user, "since": s.started.Format("15:04:05"), "transport": s.Transport()})
	}
	lastErr, _ := a.hub.lastErr.Load().(string)
	return map[string]any{
		"version": Version, "agentId": c.AgentID, "name": c.Name, "serverUrl": c.ServerURL,
		"connected": a.hub.connected.Load(), "approved": a.hub.approved.Load(), "lastError": lastErr,
		"hasPassword": c.PasswordHash != "", "quality": c.Quality, "maxFps": c.MaxFPS,
		"autostart": autostartEnabled(), "sessions": sess, "update": a.UpdateState(), "latest": a.UpdateAvailable(), "mode": runMode(),
		"updateRequired": a.hub.updateRequired.Load(), "minVersion": a.hub.MinVersion(),
	}
}

// ---- 상태 변화 알림 (SSE 로 화면에 바로 전달) ----
var (
	stateMu sync.Mutex
	stateCh = make(chan struct{})
)

func stateChanged() {
	stateMu.Lock()
	close(stateCh)
	stateCh = make(chan struct{})
	stateMu.Unlock()
}

func stateWait() <-chan struct{} {
	stateMu.Lock()
	defer stateMu.Unlock()
	return stateCh
}
