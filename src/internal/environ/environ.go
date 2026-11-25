// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package environ

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// StateDir mirrors manifest.StateDir without importing manifest
// (keeps the exec -> overrides edge acyclic).
func StateDir() string {
	if v := strings.TrimSpace(os.Getenv("NFX_STATE_DIR")); v != "" {
		return v
	}
	if os.Geteuid() != 0 {
		if v := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); v != "" {
			if st, err := os.Stat(v); err == nil && st.IsDir() {
				return filepath.Join(v, "nfx", "state")
			}
		}
		return filepath.Join("/tmp", fmt.Sprintf("nfx-%d", os.Geteuid()), "state")
	}
	return "/container/state"
}

var validName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var Protected = []string{"PATH", "HOME", "USER", "LOGNAME", "HOSTNAME", "TERM", "TZ", "LANG", "PWD", "SHELL"}

type File struct {
	Name  string
	Value string
	Unset bool
}

func LoadDir(dir string) ([]File, []string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, []string{fmt.Sprintf("%s: missing, skipped", dir)}, nil
		}
		return nil, nil, err
	}
	names := []string{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	var out []File
	var notices []string
	for _, n := range names {
		if !validName.MatchString(n) {
			notices = append(notices, fmt.Sprintf("%s/%s: invalid variable name, skipped", dir, n))
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			notices = append(notices, fmt.Sprintf("%s/%s: unreadable, skipped: %v", dir, n, err))
			continue
		}
		v := strings.TrimRight(string(data), "\n")
		if v == "" {
			out = append(out, File{Name: n, Unset: true})
		} else {
			out = append(out, File{Name: n, Value: v})
		}
	}
	return out, notices, nil
}

func Clear(keep []string) {
	keepSet := map[string]bool{}
	for _, k := range keep {
		keepSet[k] = true
	}
	for _, kv := range os.Environ() {
		name := kv[:strings.Index(kv, "=")]
		if !keepSet[name] {
			os.Unsetenv(name)
		}
	}
}

func Apply(files []File) {
	for _, f := range files {
		if f.Unset {
			os.Unsetenv(f.Name)
		} else {
			os.Setenv(f.Name, f.Value)
		}
	}
}

func Ensure(dirs ...string) error {
	for _, d := range dirs {
		if d == "" {
			continue
		}
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("prepare %s: %w", d, err)
		}
	}
	return nil
}
