package main

import (
	"bufio"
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
	} `json:"assets"`
}

// "v1.2.3" → [1 2 3]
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

var httpClient = &http.Client{Timeout: 5 * time.Minute}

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

// 새 버전이 있으면 내려받아 교체 후 재시작. 반환: 상태 메시지
func (a *App) CheckUpdate(manual bool) string {
	a.updMu.Lock()
	defer a.updMu.Unlock()
	set := func(s string) string {
		a.updateStatus.Store(s)
		log.Printf("update: %s", s)
		return s
	}
	if Version == "dev" {
		return set("개발 버전은 자동 업데이트를 하지 않습니다")
	}
	rel, err := latestRelease()
	if err != nil {
		return set("업데이트 확인 실패: " + err.Error())
	}
	if !newerThan(rel.TagName, Version) {
		return set("최신 버전입니다 (" + Version + ")")
	}
	if !manual && a.hub.ActiveCount() > 0 {
		return set(rel.TagName + " 업데이트 대기 중 (원격 제어 종료 후 설치)")
	}
	var exeURL, sumURL string
	for _, as := range rel.Assets {
		switch as.Name {
		case updateAssetName:
			exeURL = as.URL
		case "checksums.txt":
			sumURL = as.URL
		}
	}
	if exeURL == "" || sumURL == "" {
		return set("릴리스에 업데이트 파일이 없습니다")
	}
	set(rel.TagName + " 내려받는 중...")
	sums, err := download(sumURL)
	if err != nil {
		return set("업데이트 실패: " + err.Error())
	}
	want := ""
	sc := bufio.NewScanner(strings.NewReader(string(sums)))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == updateAssetName {
			want = strings.ToLower(f[0])
		}
	}
	bin, err := download(exeURL)
	if err != nil {
		return set("업데이트 실패: " + err.Error())
	}
	h := sha256.Sum256(bin)
	if want == "" || hex.EncodeToString(h[:]) != want {
		return set("업데이트 실패: 파일 검증(체크섬) 불일치")
	}
	exe, err := os.Executable()
	if err != nil {
		return set("업데이트 실패: " + err.Error())
	}
	newPath := exe + ".new"
	if err := os.WriteFile(newPath, bin, 0o755); err != nil {
		return set("업데이트 실패(쓰기): " + err.Error())
	}
	os.Remove(exe + ".old")
	if err := os.Rename(exe, exe+".old"); err != nil {
		os.Remove(newPath)
		return set("업데이트 실패(교체): " + err.Error())
	}
	if err := os.Rename(newPath, exe); err != nil {
		os.Rename(exe+".old", exe)
		return set("업데이트 실패(교체): " + err.Error())
	}
	set(rel.TagName + " 설치 완료, 다시 시작합니다")
	a.Restart(exe)
	return rel.TagName + " 설치 완료"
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
		if getConfig().AutoUpdate {
			a.CheckUpdate(false)
		}
		select {
		case <-time.After(3 * time.Hour):
		case <-a.ctx.Done():
			return
		}
	}
}
