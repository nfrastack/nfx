// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/nfrastack/nfx/internal/manifest"
	"github.com/nfrastack/nfx/internal/supervise"
)


func supervisorPidFile(stateDir string) string {
	return filepath.Join(stateDir, "supervisor.pid")
}

func writeSupervisorPid(stateDir string) error {
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(supervisorPidFile(stateDir), []byte(strconv.Itoa(os.Getpid())), 0o644)
}

func removeSupervisorPid(stateDir string) { os.Remove(supervisorPidFile(stateDir)) }

func signalSupervisor(stateDir string, sig syscall.Signal) error {
	raw, err := os.ReadFile(supervisorPidFile(stateDir))
	if err != nil {
		return fmt.Errorf("no supervisor pidfile (is a supervisor running with --state-dir %s?)", stateDir)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return fmt.Errorf("bad supervisor pidfile: %v", err)
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("supervisor pid %d: %v", pid, err)
	}
	if err := proc.Signal(sig); err != nil {
		os.Remove(supervisorPidFile(stateDir))
		return fmt.Errorf("supervisor pid %d unreachable (stale pidfile removed): %v", pid, err)
	}
	return nil
}

func childPidFile(stateDir, id string) string {
	return filepath.Join(stateDir, id+".pid")
}

func writeChildPid(stateDir, id string, pid int) {
	os.WriteFile(childPidFile(stateDir, id), []byte(strconv.Itoa(pid)), 0o644)
}

func removeChildPid(stateDir, id string) { os.Remove(childPidFile(stateDir, id)) }

func clearStalePidfiles(stateDir string) {
	matches, _ := filepath.Glob(filepath.Join(stateDir, "*.pid"))
	for _, m := range matches {
		if filepath.Base(m) == "supervisor.pid" {
			continue
		}
		os.Remove(m)
	}
}

func shipRegistryDir() string {
	if d := strings.TrimSpace(os.Getenv("NFX_SHIP_SOURCE_DIR")); d != "" {
		return d
	}
	return "/container/logging/ship"
}

func writeShipRegistry(services []supervise.Service) {
	base := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			base[k] = v
		}
	}
	seen := map[string]bool{}
	var paths []string
	for _, svc := range services {
		if svc.ManifestPath == "" || svc.Down() {
			continue
		}
		data, err := os.ReadFile(svc.ManifestPath)
		if err != nil {
			continue
		}
		f, err := manifest.Parse(data)
		if err != nil {
			continue
		}
		r, err := manifest.Resolve(f, base)
		if err != nil {
			continue
		}
		if (r.Log.Type == "file" || r.Log.Type == "both") && r.Log.Path != "" && !seen[r.Log.Path] {
			seen[r.Log.Path] = true
			paths = append(paths, r.Log.Path)
		}
	}
	if len(paths) == 0 {
		return
	}
	sort.Strings(paths)
	dir := shipRegistryDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "supervise: ship registry: %v\n", err)
		return
	}
	var b strings.Builder
	b.WriteString("# Declared service log sinks (nfx init, do not edit).\n")
	b.WriteString("# Operator entries live in ./sources and $NFX_SHIP_SOURCES.\n")
	for _, p := range paths {
		b.WriteString(p + "\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "sources.manifests"), []byte(b.String()), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "supervise: ship registry: %v\n", err)
	}
}

func processCounterOn() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CONTAINER_ENABLE_PROCESS_COUNTER"))) {
	case "false", "no", "0":
		return false
	}
	return true
}

func livePid(path string) (int, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return 0, false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return 0, false
	}
	if err := proc.Signal(syscall.Signal(0)); err != nil {
		return 0, false
	}
	return pid, true
}
