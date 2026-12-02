package main

import (
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// 브라우저가 2초마다 보내는 영상 재생 상태 (초당 프레임, 손실률, 대역폭)
func (st *Streamer) VStats(fps, loss, kbps float64) {
	st.sentMu.Lock()
	st.vFps, st.vLoss, st.vStatAt = fps, loss, time.Now()
	st.sentMu.Unlock()
	st.statMu.Lock()
	if fps > 0 {
		st.vStatN++
		st.vFpsSum += fps
		st.vLossSum += loss
		st.vKbpsSum += kbps
	}
	st.statMu.Unlock()
}

// 영상 모드 자동 화질: 손실이 많거나 프레임이 밀리면 비트레이트를 낮추고, 여유 있으면 올림
func (st *Streamer) videoAdapt(target int) {
	st.sentMu.Lock()
	fps, loss, at := st.vFps, st.vLoss, st.vStatAt
	st.sentMu.Unlock()
	if at.IsZero() || !at.After(st.vDecided) {
		return
	}
	st.vDecided = at
	bad := loss > 3 || fps < 0.7*float64(target)
	good := loss < 0.5 && fps > 0.9*float64(target)
	switch {
	case loss > 15 && st.level > 0 && time.Since(st.vLevelAt) > 2*time.Second:
		// 많이 끊기면 한 번에 크게 낮춤 (빨리 회복하는 게 우선)
		st.level = max(0, st.level-3)
		st.vLevelAt, st.vGood = time.Now(), 0
	case bad && st.level > 0 && time.Since(st.vLevelAt) > 3*time.Second:
		st.level--
		st.vLevelAt, st.vGood = time.Now(), 0
	case good:
		st.vGood++
		if st.vGood >= 4 && st.level < len(qLevels)-1 && time.Since(st.vLevelAt) > 8*time.Second {
			st.level++
			st.vLevelAt, st.vGood = time.Now(), 0
		}
	default:
		st.vGood = 0
	}
}

// 영상 한 화면을 WebRTC 로
func (st *Streamer) writeSample(track *webrtc.TrackLocalStaticSample, b []byte) {
	now := time.Now()
	d := now.Sub(st.vLast)
	if st.vLast.IsZero() || d <= 0 || d > time.Second {
		d = 33 * time.Millisecond
	}
	st.vLast = now
	track.WriteSample(media.Sample{Data: b, Duration: d})
	st.statMu.Lock()
	st.statSecs[now.Unix()] = struct{}{}
	st.statMu.Unlock()
}

// 이번 차례를 하드웨어 영상으로 처리했으면 true (아니면 기존 JPEG 방식으로 진행)
func (st *Streamer) videoStep(mons []Monitor, auto bool, lastSig *string, prev *[]byte) bool {
	s := st.s
	s.mu.Lock()
	track, cand := s.vtrack, s.vcand
	s.mu.Unlock()
	st.mu.Lock()
	mode, index := st.mode, st.index
	st.mu.Unlock()

	use := track != nil && s.p2p.Load() && mode == "single" && time.Now().After(st.vPause) &&
		index >= 0 && index < len(mons) && onDefaultDesktop()
	var tgt videoTarget
	if use {
		tgt, use = videoTargetFor(mons[index].Rect)
	}
	if !use {
		if st.vpipe != nil {
			st.vpipe.Stop()
			st.vpipe = nil
			*lastSig = "" // 화면 정보를 다시 보내 브라우저가 기존 방식 화면으로 바꾸게
			st.full.Store(true)
			st.inflight.Store(0)
		}
		return false
	}
	rect := mons[index].Rect
	st.mu.Lock()
	st.rect = rect
	quality := st.quality
	st.mu.Unlock()

	fps := getConfig().MaxFPS
	if fps < 15 {
		fps = 15
	}
	if fps > 60 {
		fps = 60
	}
	if auto {
		target := fps
		if st.level == 0 && target > 20 {
			target = 20 // 가장 느린 단계는 20fps 기준으로 판단
		}
		st.videoAdapt(target)
	}
	if st.level == 0 && fps > 20 {
		fps = 20 // 가장 느린 회선: 프레임도 조금 줄여 화질 유지
	}
	br := videoBitrate(rect.W, rect.H, fps, st.level)

	sig := fmt.Sprint("video", rect, mode, index, cand.Name, mons)
	if sig != *lastSig {
		*lastSig = sig
		*prev = nil
		info := map[string]any{"w": rect.W, "h": rect.H, "mode": mode, "index": index, "quality": quality,
			"monitors": monList(mons, virtualRect()), "video": cand.Label()}
		jb, _ := json.Marshal(info)
		s.sendVideo(append([]byte{msgScreen}, jb...))
	}

	key := fmt.Sprint(tgt, fps)
	need := st.vpipe == nil || st.vpipe.Dead() || st.vkey != key
	if !need && st.vbr != br {
		// 화질(비트레이트) 변경 → 새로 시작. 낮출 때는 바로, 올릴 때는 6초 지나서
		if (br < st.vbr && time.Since(st.vpipe.started) > 1500*time.Millisecond) || time.Since(st.vpipe.started) > 6*time.Second {
			need = true
		}
	}
	if !need {
		time.Sleep(40 * time.Millisecond)
		return true
	}
	if st.vpipe != nil {
		if st.vpipe.Dead() {
			ran := time.Since(st.vpipe.started)
			frames := st.vpipe.frames.Load()
			log.Printf("video: 압축 종료 (%s, %v, %d프레임) %s", cand.Name, ran.Round(time.Millisecond), frames, st.vpipe.ErrText())
			st.vpipe = nil
			if frames == 0 {
				st.vfails++
			} else {
				st.vfails = 0
			}
			*lastSig = ""
			st.full.Store(true)
			st.inflight.Store(0)
			if st.vfails >= 2 {
				// 이 PC 에서는 이 압축 방식이 안 됨 → 이번 접속은 기존 방식
				markBroken(cand)
				s.mu.Lock()
				s.vtrack = nil
				s.mu.Unlock()
				s.sendCtl(map[string]any{"t": "toast", "text": "하드웨어 압축을 쓸 수 없어 기존 방식으로 보냅니다"})
				return false
			}
			// 잠금 화면·화면 설정 변경 등 → 잠깐 기존 방식으로 보내다가 다시 시도
			st.vPause = time.Now().Add(3 * time.Second)
			return false
		}
		st.vpipe.Stop()
	}
	p, err := startVideoPipe(cand, tgt, fps, br, func(b []byte) { st.writeSample(track, b) })
	if err != nil {
		log.Printf("video: 시작 실패 %v", err)
		st.vfails++
		st.vPause = time.Now().Add(3 * time.Second)
		return false
	}
	st.vpipe, st.vkey, st.vbr = p, key, br
	st.videoUsed = true
	st.vLabel, st.vW, st.vH = cand.Label(), rect.W, rect.H
	log.Printf("video: 시작 %s %dx%d %dfps %.1fMbps", cand.Label(), rect.W, rect.H, fps, float64(br)/1e6)
	return true
}
