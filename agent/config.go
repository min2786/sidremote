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

func configDir() string {
	d, err := os.UserConfigDir()
	if err != nil {
		d = "."
	}
	p := filepath.Join(d, "SIDRemote")
	os.MkdirAll(p, 0o700)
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
	return os.Rename(tmp, p)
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
