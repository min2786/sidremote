package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// 빌드 시 -ldflags 로 덮어씀
var (
	Version       = "dev"
	DefaultServer = "https://sidremote.min-d85.workers.dev"
	UpdateRepo    = "min2786/sidremote"
)

type Config struct {
	ServerURL    string `json:"serverUrl"`
	AgentID      string `json:"agentId"`
	AgentSecret  string `json:"agentSecret"`
	Name         string `json:"name"`
	PasswordHash string `json:"passwordHash"`
	Quality      string `json:"quality"` // speed | balanced | quality
	MaxFPS       int    `json:"maxFps"`
	AutoUpdate   bool   `json:"autoUpdate"`
	SettingsKey  string `json:"settingsKey,omitempty"`
}

var (
	cfgMu sync.RWMutex
	cfg   Config
)

// 실행 방식
//
//	user    : 사용자 권한으로 실행 (v1.0.x 방식, 관리자 권한 창·잠금 화면 제어 불가)
//	service : 윈도우 서비스가 띄운 작업 프로세스 (SYSTEM 권한, 모든 화면 제어 가능)
var machineMode bool

func runMode() string {
	if machineMode {
		return "service"
	}
	return "user"
}

// 사용자 모드: %APPDATA%\SIDRemote / 서비스 모드: %ProgramData%\SIDRemote
func userConfigDir() string {
	d, err := os.UserConfigDir()
	if err != nil {
		d = "."
	}
	return filepath.Join(d, "SIDRemote")
}

func machineConfigDir() string {
	pd := os.Getenv("ProgramData")
	if pd == "" {
		pd = `C:\ProgramData`
	}
	return filepath.Join(pd, "SIDRemote")
}

func configDir() string {
	p := userConfigDir()
	if machineMode {
		p = machineConfigDir()
	}
	os.MkdirAll(p, 0o755)
	return p
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func loadConfig() {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	b, err := os.ReadFile(filepath.Join(configDir(), "config.json"))
	if err != nil && machineMode {
		// v1.0.x(사용자 모드)에서 쓰던 설정을 가져옴 → 컴퓨터 ID·비밀번호 유지
		if old := findLegacyConfig(); old != nil {
			b, err = old, nil
		}
	}
	if err == nil {
		json.Unmarshal(b, &cfg)
	} else {
		cfg.AutoUpdate = true
	}
	changed := err != nil
	if cfg.ServerURL == "" {
		cfg.ServerURL = DefaultServer
		changed = true
	}
	if cfg.AgentID == "" {
		cfg.AgentID = strings.ToUpper(randHex(6))
		cfg.AgentSecret = randHex(24)
		changed = true
	}
	if cfg.Name == "" {
		h, _ := os.Hostname()
		cfg.Name = h
		changed = true
	}
	if cfg.Quality == "" {
		cfg.Quality = "balanced"
	}
	if cfg.MaxFPS <= 0 {
		cfg.MaxFPS = 30
	}
	if changed {
		saveConfigLocked()
	}
}

func saveConfigLocked() error {
	b, _ := json.MarshalIndent(cfg, "", "  ")
	p := filepath.Join(configDir(), "config.json")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		return err
	}
	if machineMode {
		protectFile(p) // 일반 사용자는 읽을 수 없게 (SYSTEM·관리자만)
	}
	return nil
}

func getConfig() Config {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	return cfg
}

func updateConfig(fn func(c *Config)) error {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	fn(&cfg)
	return saveConfigLocked()
}
