package main

import (
	"encoding/json"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"
	"golang.org/x/crypto/bcrypt"
)

// 비밀번호 실패 잠금 (컴퓨터 단위)
var (
	authMu      sync.Mutex
	authFails   int
	authLockTil time.Time
)

type ctlMsg struct {
	T        string                     `json:"t"`
	Sid      string                     `json:"sid,omitempty"`
	Password string                     `json:"password,omitempty"`
	SDP      *webrtc.SessionDescription `json:"sdp,omitempty"`
	Cand     *webrtc.ICECandidateInit   `json:"cand,omitempty"`
	F        uint32                     `json:"f,omitempty"`
	X        float64                    `json:"x,omitempty"`
	Y        float64                    `json:"y,omitempty"`
	B        int                        `json:"b,omitempty"`
	Down     bool                       `json:"down,omitempty"`
	Code     string                     `json:"code,omitempty"`
	DX       float64                    `json:"dx,omitempty"`
	DY       float64                    `json:"dy,omitempty"`
	Mode     string                     `json:"mode,omitempty"`
	Index    int                        `json:"index,omitempty"`
	Quality  string                     `json:"quality,omitempty"`
	Text     string                     `json:"text,omitempty"`
	N        float64                    `json:"n,omitempty"`
	Force    bool                       `json:"force,omitempty"`
	Ice      []webrtc.ICEServer         `json:"ice,omitempty"`     // 브라우저가 받아 온 STUN/TURN 서버
	VCodecs  []string                   `json:"vcodecs,omitempty"` // 브라우저가 재생할 수 있는 영상 규격
	Loss     float64                    `json:"loss,omitempty"`
	VFps     float64                    `json:"vfps,omitempty"`
	Kbps     float64                    `json:"kbps,omitempty"`
}

type Session struct {
	hub     *Hub
	sid     string
	user    string
	started time.Time

	mu       sync.Mutex
	pc       *webrtc.PeerConnection
	video    *webrtc.DataChannel
	ctl      *webrtc.DataChannel
	fileDC   *webrtc.DataChannel
	xfer     *fileXfer
	vtrack   *webrtc.TrackLocalStaticSample // 하드웨어 압축 영상 (없으면 기존 방식)
	vcand    encCandidate
	pendC    []webrtc.ICECandidateInit
	authed   atomic.Bool
	p2p      atomic.Bool
	relay    atomic.Bool
	upgraded atomic.Bool // 중계로 시작했다가 P2P 로 바뀜

	streamOnce sync.Once
	streamer   *Streamer
	input      *InputState

	closeOnce sync.Once
	closed    chan struct{}
}

func newSession(h *Hub, sid, user string) *Session {
	s := &Session{hub: h, sid: sid, user: user, started: time.Now(), closed: make(chan struct{}), input: newInputState()}
	s.xfer = newFileXfer(s)
	return s
}

// 이 버전이 지원하는 기능 (브라우저가 버튼 표시 여부를 정함)
func agentCaps() []string {
	c := []string{"file", "reboot", "batch"}
	if canSendSAS() {
		c = append(c, "cad", "secure")
	}
	return c
}

// 접속 기록(감사 로그)에 남길 일 → 서버가 접속한 관리자 이름과 함께 저장
func (s *Session) audit(action, detail string) {
	s.sendHub(map[string]any{"t": "audit", "action": action, "detail": detail})
}

func (s *Session) Transport() string {
	switch {
	case s.p2p.Load():
		return "P2P"
	case s.relay.Load():
		return "중계"
	}
	return "연결 중"
}

func (s *Session) sendHub(v map[string]any) {
	v["sid"] = s.sid
	s.hub.SendJSON(v)
}

// 제어 메시지 (P2P 가능하면 P2P)
func (s *Session) sendCtl(v map[string]any) {
	s.mu.Lock()
	ctl := s.ctl
	s.mu.Unlock()
	if s.p2p.Load() && ctl != nil && ctl.ReadyState() == webrtc.DataChannelStateOpen {
		b, _ := json.Marshal(v)
		if ctl.SendText(string(b)) == nil {
			return
		}
	}
	s.sendHub(v)
}

// 화면 데이터
func (s *Session) sendVideo(b []byte) error {
	s.mu.Lock()
	v := s.video
	s.mu.Unlock()
	if s.p2p.Load() && v != nil && v.ReadyState() == webrtc.DataChannelStateOpen {
		return v.Send(b)
	}
	return s.hub.SendBinary(s.sid, b)
}

func (s *Session) videoBuffered() uint64 {
	s.mu.Lock()
	v := s.video
	s.mu.Unlock()
	if s.p2p.Load() && v != nil {
		return v.BufferedAmount()
	}
	return 0
}

func (s *Session) Close() {
	s.closeOnce.Do(func() {
		close(s.closed)
		s.input.ReleaseAll()
		s.xfer.Close()
		if s.streamer != nil {
			if sum := s.streamer.Summary(); sum != "" {
				tr := s.route()
				if s.upgraded.Load() {
					tr += " (중계로 시작 → 자동 전환)"
				}
				s.audit("session-stats", sum+" · "+tr)
			}
		}
		s.mu.Lock()
		if s.pc != nil {
			s.pc.Close()
		}
		s.mu.Unlock()
		s.hub.remove(s.sid)
		s.sendHub(map[string]any{"t": "bye"})
		log.Printf("session %s closed (%s)", s.sid, s.user)
		notifySessionsChanged()
	})
}

func (s *Session) startStream() {
	s.streamOnce.Do(func() {
		s.streamer = newStreamer(s)
		go s.streamer.Run()
		go s.reportLive()
		notifySessionsChanged()
	})
}

// 관리 페이지 카드에 보여 줄 지금 상태 (연결 방식·영상 방식·fps), 5초마다
func (s *Session) reportLive() {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.closed:
			return
		case <-t.C:
			codec, fps := s.streamer.Live()
			s.sendHub(map[string]any{"t": "live", "transport": s.route(), "codec": codec, "fps": fps})
		}
	}
}

// P2P 라도 Cloudflare TURN 을 거치는지 구분
func (s *Session) route() string {
	tr := s.Transport()
	if tr != "P2P" {
		return tr
	}
	s.mu.Lock()
	pc := s.pc
	s.mu.Unlock()
	if pc == nil || pc.SCTP() == nil || pc.SCTP().Transport() == nil {
		return tr
	}
	pair, err := pc.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
	if err == nil && pair != nil && (pair.Local.Typ == webrtc.ICECandidateTypeRelay || pair.Remote.Typ == webrtc.ICECandidateTypeRelay) {
		return "TURN"
	}
	return tr
}

func (s *Session) HandleMessage(data []byte) {
	var m ctlMsg
	if err := json.Unmarshal(data, &m); err != nil {
		return
	}
	select {
	case <-s.closed:
		return
	default:
	}
	if m.T == "auth" {
		s.handleAuth(m.Password)
		return
	}
	if !s.authed.Load() {
		return
	}
	switch m.T {
	case "offer":
		s.handleOffer(m.SDP, m.Ice, m.VCodecs)
	case "vstats":
		if s.streamer != nil {
			s.streamer.VStats(m.VFps, m.Loss, m.Kbps)
		}
	case "ice":
		s.handleICE(m.Cand)
	case "relay":
		s.relay.Store(true)
		s.p2p.Store(false) // 브라우저가 P2P 를 놓았으면 이쪽도 중계로 (나중에 P2P 가 다시 열리면 자동 전환)
		log.Printf("session %s: relay mode", s.sid)
		s.startStream()
		if s.streamer != nil {
			s.streamer.RequestFull()
		}
	case "close":
		s.Close()
	case "ack":
		if s.streamer != nil {
			s.streamer.Ack(m.F)
		}
	case "ping":
		s.sendCtl(map[string]any{"t": "pong", "n": m.N})
	case "mm":
		if r, ok := s.rect(); ok {
			s.input.MouseMove(r, m.X, m.Y)
		}
	case "mb":
		if r, ok := s.rect(); ok {
			s.input.MouseMove(r, m.X, m.Y)
		}
		s.input.MouseButton(m.B, m.Down)
	case "wh":
		s.input.Wheel(m.DX, m.DY)
	case "key":
		s.input.Key(m.Code, m.Down)
	case "release":
		s.input.ReleaseAll()
	case "view":
		if s.streamer != nil {
			s.streamer.SetView(m.Mode, m.Index)
		}
	case "quality":
		if s.streamer != nil {
			s.streamer.SetQuality(m.Quality)
		}
	case "refresh":
		if s.streamer != nil {
			s.streamer.RequestFull()
		}
	case "reboot":
		s.audit("reboot", map[bool]string{true: "강제 다시 시작", false: "다시 시작"}[m.Force])
		if err := rebootSystem(m.Force); err != nil {
			s.sendCtl(map[string]any{"t": "toast", "text": "다시 시작 실패: " + err.Error()})
		} else {
			s.sendCtl(map[string]any{"t": "rebooting"})
		}
	case "cad":
		if err := sendCtrlAltDel(); err != nil {
			s.sendCtl(map[string]any{"t": "toast", "text": "Ctrl+Alt+Del 을 보낼 수 없습니다: " + err.Error()})
		} else {
			s.audit("cad", "Ctrl+Alt+Del")
		}
	case "clip-set":
		if err := setClipboard(m.Text); err != nil {
			s.sendCtl(map[string]any{"t": "toast", "text": "클립보드 설정 실패: " + err.Error()})
		} else {
			s.sendCtl(map[string]any{"t": "toast", "text": "원격 컴퓨터 클립보드에 붙여넣었습니다"})
		}
	case "clip-get":
		txt, err := getClipboard()
		if err != nil {
			s.sendCtl(map[string]any{"t": "toast", "text": "클립보드 읽기 실패: " + err.Error()})
		} else {
			s.sendCtl(map[string]any{"t": "clip", "text": txt})
		}
	}
}

func (s *Session) rect() (Rect, bool) {
	if s.streamer == nil {
		return Rect{}, false
	}
	return s.streamer.CurrentRect(), true
}

func (s *Session) handleAuth(pw string) {
	authMu.Lock()
	if time.Now().Before(authLockTil) {
		left := int(time.Until(authLockTil).Seconds()) + 1
		authMu.Unlock()
		s.sendHub(map[string]any{"t": "auth", "ok": false, "error": "비밀번호를 여러 번 틀려 잠시 잠겼습니다. " + itoa(left) + "초 후 다시 시도하세요."})
		return
	}
	authMu.Unlock()

	c := getConfig()
	if c.PasswordHash == "" {
		s.sendHub(map[string]any{"t": "auth", "ok": false, "error": "원격 컴퓨터에 접속 비밀번호가 설정되어 있지 않습니다. 해당 컴퓨터의 SID Remote 설정에서 비밀번호를 먼저 지정하세요."})
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(c.PasswordHash), []byte(pw)) != nil {
		authMu.Lock()
		authFails++
		if authFails >= 5 {
			authFails = 0
			authLockTil = time.Now().Add(60 * time.Second)
		}
		authMu.Unlock()
		log.Printf("session %s: wrong password (%s)", s.sid, s.user)
		s.sendHub(map[string]any{"t": "auth", "ok": false, "error": "비밀번호가 올바르지 않습니다."})
		s.audit("auth-fail", "원격 컴퓨터 접속 비밀번호 틀림")
		return
	}
	authMu.Lock()
	authFails = 0
	authMu.Unlock()
	s.authed.Store(true)
	log.Printf("session %s: authenticated (%s)", s.sid, s.user)
	s.sendHub(map[string]any{"t": "auth", "ok": true, "name": c.Name, "version": Version, "caps": agentCaps()})
	notifySessionsChanged()
}

// 영상 규격(H.264/H.265/AV1) 등록 + 손실 재전송(NACK)·전송 보고(RTCP) 기능
// mDNS 후보 수집은 끔 (불필요한 지연·로그 방지)
var rtcAPI = func() *webrtc.API {
	se := webrtc.SettingEngine{}
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	m := &webrtc.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		log.Printf("codecs: %v", err)
	}
	reg := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(m, reg); err != nil {
		log.Printf("interceptors: %v", err)
	}
	return webrtc.NewAPI(webrtc.WithSettingEngine(se), webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(reg))
}()

var iceServers = []webrtc.ICEServer{
	{URLs: []string{"stun:stun.cloudflare.com:3478", "stun:stun.l.google.com:19302"}},
}

func (s *Session) handleOffer(sdp *webrtc.SessionDescription, ice []webrtc.ICEServer, vcodecs []string) {
	if sdp == nil {
		return
	}
	servers := iceServers
	if len(ice) > 0 {
		servers = ice // 서버가 발급한 TURN 중계 포함 → 방화벽 뒤에서도 UDP 로 연결
	}
	pc, err := rtcAPI.NewPeerConnection(webrtc.Configuration{ICEServers: servers})
	if err != nil {
		log.Printf("pc: %v", err)
		return
	}
	s.mu.Lock()
	if s.pc != nil {
		s.pc.Close()
	}
	s.pc = pc
	s.mu.Unlock()

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		init := c.ToJSON()
		s.sendHub(map[string]any{"t": "ice", "cand": init})
	})
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		log.Printf("session %s: pc %s", s.sid, st)
		s.mu.Lock()
		current := s.pc == pc
		s.mu.Unlock()
		if !current { // P2P 를 다시 시도하면서 닫은 이전 연결
			return
		}
		switch st {
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			wasP2P := s.p2p.Swap(false)
			if wasP2P && !s.hub.connected.Load() {
				go s.Close()
			} else if wasP2P && s.streamer != nil {
				// 중계로 넘어감
				s.relay.Store(true)
				s.streamer.RequestFull()
			}
			notifySessionsChanged()
		}
	})
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		switch dc.Label() {
		case "video":
			s.mu.Lock()
			s.video = dc
			s.mu.Unlock()
			dc.SetBufferedAmountLowThreshold(512 * 1024)
			dc.OnOpen(func() {
				if s.relay.Load() {
					s.upgraded.Store(true)
					log.Printf("session %s: 중계 → P2P 전환", s.sid)
				}
				s.p2p.Store(true)
				log.Printf("session %s: P2P open", s.sid)
				s.startStream()
				if s.streamer != nil {
					s.streamer.RequestFull()
				}
				notifySessionsChanged()
			})
		case "ctl":
			s.mu.Lock()
			s.ctl = dc
			s.mu.Unlock()
			dc.OnMessage(func(m webrtc.DataChannelMessage) {
				s.HandleMessage(m.Data)
			})
		case "file":
			s.mu.Lock()
			s.fileDC = dc
			s.mu.Unlock()
			dc.OnMessage(func(m webrtc.DataChannelMessage) {
				s.xfer.Handle(m.Data)
			})
		}
	})

	if err := pc.SetRemoteDescription(*sdp); err != nil {
		log.Printf("setRemote: %v", err)
		return
	}
	// 하드웨어 영상: 브라우저가 영상 받기를 요청했고, 이 PC 에서 되는 규격이 있으면 영상 트랙 추가
	go probeEncoders() // 아직 확인 전이면 다음 접속을 위해 확인 시작
	if len(vcodecs) > 0 {
		if c, ok := pickEncoder(vcodecs); ok {
			mime := map[string]string{"AV1": webrtc.MimeTypeAV1, "H265": webrtc.MimeTypeH265, "H264": webrtc.MimeTypeH264}[c.Codec]
			capab := webrtc.RTPCodecCapability{MimeType: mime, ClockRate: 90000}
			if c.Codec == "H264" {
				capab.SDPFmtpLine = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"
			}
			track, err := webrtc.NewTrackLocalStaticSample(capab, "screen", "sid")
			if err == nil {
				if sender, err := pc.AddTrack(track); err == nil {
					go func() { // 받는 쪽 보고(RTCP)를 읽어 줘야 재전송 등이 동작
						buf := make([]byte, 1500)
						for {
							if _, _, err := sender.Read(buf); err != nil {
								return
							}
						}
					}()
					s.mu.Lock()
					s.vtrack, s.vcand = track, c
					s.mu.Unlock()
					log.Printf("session %s: 영상 %s", s.sid, c.Label())
				} else {
					log.Printf("addTrack: %v", err)
				}
			}
		}
	}
	ans, err := pc.CreateAnswer(nil)
	if err != nil {
		log.Printf("answer: %v", err)
		return
	}
	if err := pc.SetLocalDescription(ans); err != nil {
		log.Printf("setLocal: %v", err)
		return
	}
	s.sendHub(map[string]any{"t": "answer", "sdp": pc.LocalDescription()})
	s.mu.Lock()
	pend := s.pendC
	s.pendC = nil
	s.mu.Unlock()
	for _, c := range pend {
		pc.AddICECandidate(c)
	}
}

func (s *Session) handleICE(c *webrtc.ICECandidateInit) {
	if c == nil {
		return
	}
	s.mu.Lock()
	pc := s.pc
	if pc == nil || pc.RemoteDescription() == nil {
		s.pendC = append(s.pendC, *c)
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	pc.AddICECandidate(*c)
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
