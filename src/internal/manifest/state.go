// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package manifest

import (
	"os"
	"path/filepath"
	"strings"
)

func StateDir() string {
	if v := strings.TrimSpace(os.Getenv("NFX_STATE_DIR")); v != "" {
		return v
	}
	return "/container/state"
}

func InitStateDir() string {
	return filepath.Join(StateDir(), "init")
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
