package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const updateAssetName = "SIDRemote.exe"

type ghRelease struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
		Size int64  `json:"size"`
	} `json:"assets"`
}

// 업데이트 진행 상태 (설정 화면·관리 웹페이지에 실시간 표시)
type UpdateState struct {
	Phase    string `json:"phase"` // idle checking downloading verifying installing restarting latest waiting error
	Version  string `json:"version,omitempty"`
	Received int64  `json:"received,omitempty"`
	Total    int64  `json:"total,omitempty"`
	Message  string `json:"message,omitempty"`
}

// 업데이트 요청 출처
const (
	updAuto   = "auto"   // 정기 확인
	updLocal  = "local"  // 이 컴퓨터에서 직접 누름
	updRemote = "remote" // 관리 웹페이지에서 요청
)

func parseVer(v string) [3]int {
	var out [3]int
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	for i, p := range strings.SplitN(v, ".", 3) {
		n, _ := strconv.Atoi(strings.SplitN(p, "-", 2)[0])
		out[i] = n
	}
	return out
}

func newerThan(a, b string) bool {
	x, y := parseVer(a), parseVer(b)
	for i := 0; i < 3; i++ {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

var httpClient = &http.Client{Timeout: 10 * time.Minute}

func latestRelease() (*ghRelease, error) {
	req, _ := http.NewRequest("GET", "https://api.github.com/repos/"+UpdateRepo+"/releases/latest", nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "SIDRemote/"+Version)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		return nil, errors.New("배포된 버전이 없거나 저장소가 비공개입니다")
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub 응답 %d", resp.StatusCode)
	}
	var r ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return nil, err
	}
	return &r, nil
}

func (a *App) UpdateAvailable() string {
	v, _ := a.latestVer.Load().(string)
	if v != "" && newerThan(v, Version) {
		return v
	}
	return ""
}

func (a *App) UpdateState() UpdateState {
	s, _ := a.updState.Load().(UpdateState)
	return s
}

func (a *App) setUpd(s UpdateState) {
	a.updState.Store(s)
	stateChanged()
	if s.Phase != "downloading" {
		log.Printf("update: %s %s %s", s.Phase, s.Version, s.Message)
	}
	m := map[string]any{"t": "update", "phase": s.Phase, "version": s.Version, "received": s.Received, "total": s.Total, "message": s.Message}
	a.hub.SendJSON(m)
}

func (a *App) download(url, ver string, size int64, progress bool) ([]byte, error) {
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
	total := resp.ContentLength
	if total <= 0 {
		total = size
	}
	var buf bytes.Buffer
	chunk := make([]byte, 64<<10)
	last := time.Time{}
	for {
		n, err := resp.Body.Read(chunk)
		buf.Write(chunk[:n])
		if buf.Len() > 200<<20 {
			return nil, errors.New("파일이 너무 큽니다")
		}
		if progress && time.Since(last) > 250*time.Millisecond {
			last = time.Now()
			a.setUpd(UpdateState{Phase: "downloading", Version: ver, Received: int64(buf.Len()), Total: total, Message: ver + " 내려받는 중"})
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

// 새 버전이 있으면 내려받아 교체 후 재시작
func (a *App) CheckUpdate(source string) string {
	if !a.updMu.TryLock() {
		return "이미 업데이트를 확인하는 중입니다"
	}
	defer a.updMu.Unlock()
	fail := func(ver, msg string) string {
		a.setUpd(UpdateState{Phase: "error", Version: ver, Message: msg})
		return msg
	}
	if Version == "dev" {
		a.setUpd(UpdateState{Phase: "latest", Message: "개발 버전은 자동 업데이트를 하지 않습니다"})
		return "개발 버전은 자동 업데이트를 하지 않습니다"
	}
	a.setUpd(UpdateState{Phase: "checking", Message: "새 버전 확인 중"})
	rel, err := latestRelease()
	if err != nil {
		return fail("", "업데이트 확인 실패: "+err.Error())
	}
	ver := rel.TagName
	if newerThan(ver, Version) {
		a.latestVer.Store(ver)
	} else {
		a.latestVer.Store("")
	}
	notifySessionsChanged() // 트레이 아이콘 갱신
	if !newerThan(ver, Version) {
		a.setUpd(UpdateState{Phase: "latest", Version: Version, Message: "최신 버전입니다 (" + Version + ")"})
		return "최신 버전입니다"
	}
	if source == updAuto {
		// 자동으로 설치하지 않음 → 알리기만 (설치는 사용자·관리자가 선택)
		a.setUpd(UpdateState{Phase: "available", Version: ver, Message: "새 버전 " + ver + " 이 있습니다"})
		a.notifyNewVersion(ver)
		return "새 버전이 있습니다"
	}
	if source != updLocal && a.hub.ActiveCount() > 0 {
		a.setUpd(UpdateState{Phase: "waiting", Version: ver, Message: ver + " 업데이트 대기 중 (원격 제어가 끝나면 설치)"})
		return "원격 제어 중이라 나중에 설치합니다"
	}
	var exeURL, sumURL string
	var exeSize int64
	for _, as := range rel.Assets {
		switch as.Name {
		case updateAssetName:
			exeURL, exeSize = as.URL, as.Size
		case "checksums.txt":
			sumURL = as.URL
		}
	}
	if exeURL == "" || sumURL == "" {
		return fail(ver, "릴리스에 업데이트 파일이 없습니다")
	}
	a.setUpd(UpdateState{Phase: "downloading", Version: ver, Total: exeSize, Message: ver + " 내려받는 중"})
	sums, err := a.download(sumURL, ver, 0, false)
	if err != nil {
		return fail(ver, "업데이트 실패: "+err.Error())
	}
	bin, err := a.download(exeURL, ver, exeSize, true)
	if err != nil {
		return fail(ver, "업데이트 실패: "+err.Error())
	}
	a.setUpd(UpdateState{Phase: "verifying", Version: ver, Received: int64(len(bin)), Total: int64(len(bin)), Message: "파일 검증 중"})
	want := ""
	sc := bufio.NewScanner(strings.NewReader(string(sums)))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == updateAssetName {
			want = strings.ToLower(f[0])
		}
	}
	h := sha256.Sum256(bin)
	if want == "" || hex.EncodeToString(h[:]) != want {
		return fail(ver, "업데이트 실패: 파일 검증(체크섬) 불일치")
	}
	a.setUpd(UpdateState{Phase: "installing", Version: ver, Message: "설치 중"})
	if err := syncFFmpeg(rel); err != nil {
		log.Printf("update: 압축 도구 갱신 실패 %v (프로그램 업데이트는 계속)", err)
	}
	exe, err := os.Executable()
	if err != nil {
		return fail(ver, "업데이트 실패: "+err.Error())
	}
	newPath := exe + ".new"
	if err := os.WriteFile(newPath, bin, 0o755); err != nil {
		return fail(ver, "업데이트 실패(쓰기): "+err.Error())
	}
	os.Remove(exe + ".old")
	if err := os.Rename(exe, exe+".old"); err != nil {
		os.Remove(newPath)
		return fail(ver, "업데이트 실패(교체): "+err.Error())
	}
	if err := os.Rename(newPath, exe); err != nil {
		os.Rename(exe+".old", exe)
		return fail(ver, "업데이트 실패(교체): "+err.Error())
	}
	a.setUpd(UpdateState{Phase: "restarting", Version: ver, Message: ver + " 설치 완료, 다시 시작합니다"})
	time.Sleep(600 * time.Millisecond) // 상태가 화면에 전달될 시간
	a.Restart(exe)
	return ver + " 설치 완료"
}

// 새 버전을 화면에 한 번 알림 (버전마다 한 번)
func (a *App) notifyNewVersion(ver string) {
	if getConfig().NotifiedVersion == ver {
		return
	}
	updateConfig(func(c *Config) { c.NotifiedVersion = ver })
	overlayNotify("SID Remote 새 버전 "+ver+" 이 있습니다 · 트레이 아이콘에서 설치", 12)
}

func cleanupOldExe() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	for i := 0; i < 10; i++ {
		if err := os.Remove(exe + ".old"); err == nil || errors.Is(err, os.ErrNotExist) {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (a *App) updateLoop() {
	time.Sleep(20 * time.Second)
	for {
		a.CheckUpdate(updAuto) // 새 버전 확인만 (트레이 빨간 점 + 한 번 알림)
		wait := 3 * time.Hour
		select {
		case <-time.After(wait):
		case <-a.ctx.Done():
			return
		}
	}
}
