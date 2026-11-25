// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nfrastack/nfx/internal/manifest"
	"github.com/nfrastack/nfx/internal/overrides"
)

func envFalseWord(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "false", "no", "0", "off":
		return true
	}
	return false
}

func consoleMarkerPath() string {
	return filepath.Join(manifest.StateDir(), "nfx", "console", "enabled")
}

func consoleEnabledFromEnv() bool {
	return !envFalseWord(os.Getenv("CONTAINER_ENABLE_CONSOLE"))
}

func consoleEnabled() bool {
	data, err := os.ReadFile(consoleMarkerPath())
	if err == nil {
		return strings.TrimSpace(string(data)) == "true"
	}
	return consoleEnabledFromEnv()
}

func writeConsoleMarker(enabled bool) {
	dir := filepath.Dir(consoleMarkerPath())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	v := "false\n"
	if enabled {
		v = "true\n"
	}
	_ = os.WriteFile(consoleMarkerPath(), []byte(v), 0o644)
}

type envSyncer struct {
	mu       sync.Mutex
	baseline map[string]string
	applied  map[string]string
}

func newEnvSyncer() *envSyncer {
	base := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			base[k] = v
		}
	}
	return &envSyncer{baseline: base, applied: map[string]string{}}
}

func (s *envSyncer) syncOnce() {
	s.mu.Lock()
	defer s.mu.Unlock()
	want := overrides.LoadGlobal()
	for k, v := range want {
		if cur, ok := s.applied[k]; ok && cur == v {
			continue
		}
		os.Setenv(k, v)
		s.applied[k] = v
	}
	for k := range s.applied {
		if _, ok := want[k]; ok {
			continue
		}
		if bv, has := s.baseline[k]; has {
			os.Setenv(k, bv)
		} else {
			os.Unsetenv(k)
		}
		delete(s.applied, k)
	}
}

func (s *envSyncer) run(stop <-chan struct{}) {
	s.syncOnce()
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			s.syncOnce()
		}
	}
}
