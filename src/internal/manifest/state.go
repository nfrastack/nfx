// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package manifest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func StateDir() string {
	if v := strings.TrimSpace(os.Getenv("NFX_STATE_DIR")); v != "" {
		return v
	}
	if os.Geteuid() != 0 {
		return userRuntimeDir("state")
	}
	return "/container/state"
}

func RunDir() string {
	if v := strings.TrimSpace(os.Getenv("NFX_RUN_DIR")); v != "" {
		return v
	}
	if os.Geteuid() != 0 {
		return userRuntimeDir("run")
	}
	return "/run"
}

func LogDir() string {
	if v := strings.TrimSpace(os.Getenv("NFX_LOG_DIR")); v != "" {
		return v
	}
	if os.Geteuid() != 0 {
		return userRuntimeDir("log")
	}
	return "/var/log"
}

func userRuntimeDir(name string) string {
	if v := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); v != "" {
		if st, err := os.Stat(v); err == nil && st.IsDir() {
			return filepath.Join(v, "nfx", name)
		}
	}
	return filepath.Join("/tmp", fmt.Sprintf("nfx-%d", os.Geteuid()), name)
}

func InitStateDir() string {
	return filepath.Join(StateDir(), "nfx", "init")
}

func ValidPluginName(name string) bool {
	if name == "" || strings.HasPrefix(name, "-") || strings.HasPrefix(name, ".") {
		return false
	}
	for _, r := range name {
		if r == '/' || r == '\\' {
			return false
		}
		if !(r == '-' || r == '_' || r == '.' ||
			(r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
			return false
		}
	}
	return !strings.Contains(name, "..")
}
