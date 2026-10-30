package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

// sysProxyState persists the system proxy that GClash installed so a crash
// cannot leave the desktop pointing at a dead port.
type sysProxyState struct {
	mu      sync.Mutex
	path    string
	current bool
}

type sysProxyRecord struct {
	Enabled    bool   `json:"enabled"`
	Host       string `json:"host"`
	Port       int    `json:"port"`
	Bypass     string `json:"bypass"`
	Platform   string `json:"platform"`
	AutoConfig string `json:"autoConfig,omitempty"`
}

func newSysProxyState(storePath string) *sysProxyState {
	return &sysProxyState{path: filepath.Join(filepath.Dir(storePath), "system-proxy.json")}
}

// sync aligns the persisted record with the settings the user keeps, and
// clears a proxy that a crashed session left behind.
func (s *sysProxyState) sync(store *Store) {
	settings := store.Snapshot().Settings
	s.mu.Lock()
	s.current = settings.SystemProxy
	s.mu.Unlock()
	if settings.SystemProxy {
		return
	}
	s.clearStale()
}

// clearStale removes a system proxy installed by a previous session that is no
// longer enabled in the persisted settings.
func (s *sysProxyState) clearStale() {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var record sysProxyRecord
	if json.Unmarshal(data, &record) != nil || !record.Enabled {
		return
	}
	if err := setSystemProxy("", 0, false, ""); err != nil {
		return
	}
	s.record(false, "", 0)
}

// mark records the switch without touching the operating system, which is what
// a core-less session (tests) needs.
func (s *sysProxyState) mark(enabled bool) {
	s.mu.Lock()
	s.current = enabled
	s.mu.Unlock()
}

func (s *sysProxyState) enabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

func (e *Engine) applySystemProxy(enabled bool, port int) error {
	if !enabled {
		if err := e.proxy.record(false, "", 0); err != nil {
			return err
		}
		return setSystemProxy("", 0, false, "")
	}
	host := "127.0.0.1"
	if port <= 0 {
		return errors.New("gclash: mixed port is not configured")
	}
	if err := setSystemProxy(host, port, true, ""); err != nil {
		e.setError(err)
		return err
	}
	return e.proxy.record(true, host, port)
}

func (s *sysProxyState) record(enabled bool, host string, port int) error {
	s.mu.Lock()
	s.current = enabled
	s.mu.Unlock()
	record := sysProxyRecord{Enabled: enabled, Host: host, Port: port, Platform: runtime.GOOS}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, data, 0o600)
}
