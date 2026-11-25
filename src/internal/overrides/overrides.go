// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// runtime overrides: env values and per-service log types stored as files under the state directory. ephemeral

package overrides

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nfrastack/nfx/internal/environ"
)

func Dir() string {
	if v := strings.TrimSpace(os.Getenv("NFX_OVERRIDE_DIR")); v != "" {
		return v
	}
	return filepath.Join(environ.StateDir(), "nfx", "override")
}

func globalDir() string { return filepath.Join(Dir(), "env") }
func serviceDir(id string) string {
	return filepath.Join(Dir(), "service", id)
}
func serviceEnvDir(id string) string { return filepath.Join(serviceDir(id), "env") }

var protected = map[string]bool{}

func init() {
	for _, n := range environ.Protected {
		protected[n] = true
	}
}

func validName(name string) error {
	if strings.TrimSpace(name) == "" || strings.ContainsAny(name, "/\n=") || strings.Contains(name, "..") {
		return fmt.Errorf("bad override name %q", name)
	}
	if protected[name] {
		return fmt.Errorf("override name %q is protected", name)
	}
	return nil
}

func validService(id string) error {
	if strings.TrimSpace(id) == "" || strings.ContainsAny(id, "/\n") || strings.Contains(id, "..") || strings.HasPrefix(id, ".") {
		return fmt.Errorf("bad service id %q", id)
	}
	return nil
}

func readMap(dir string) map[string]string {
	out := map[string]string{}
	files, _, err := environ.LoadDir(dir)
	if err != nil {
		return out
	}
	for _, f := range files {
		if f.Unset || protected[f.Name] {
			continue
		}
		out[f.Name] = f.Value
	}
	return out
}

func LoadGlobal() map[string]string { return readMap(globalDir()) }

func LoadService(id string) map[string]string {
	if validService(id) != nil {
		return map[string]string{}
	}
	return readMap(serviceEnvDir(id))
}

func writeFile(dir, name, value string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), []byte(value+"\n"), 0o644)
}

func SetGlobal(name, value string) error {
	if err := validName(name); err != nil {
		return err
	}
	return writeFile(globalDir(), name, value)
}

func RemoveGlobal(name string) error {
	if err := validName(name); err != nil {
		return err
	}
	return os.Remove(filepath.Join(globalDir(), name))
}

func SetService(id, name, value string) error {
	if err := validService(id); err != nil {
		return err
	}
	if err := validName(name); err != nil {
		return err
	}
	return writeFile(serviceEnvDir(id), name, value)
}

func RemoveService(id, name string) error {
	if err := validService(id); err != nil {
		return err
	}
	if err := validName(name); err != nil {
		return err
	}
	return os.Remove(filepath.Join(serviceEnvDir(id), name))
}

var LogTypes = []string{"console", "file", "both", "none"}

func ValidateLogType(t string) bool {
	for _, v := range LogTypes {
		if v == t {
			return true
		}
	}
	return false
}

func LogType(id string) (string, bool) {
	if validService(id) != nil {
		return "", false
	}
	data, err := os.ReadFile(filepath.Join(serviceDir(id), "log-type"))
	if err != nil {
		return "", false
	}
	v := strings.ToLower(strings.TrimSpace(string(data)))
	if !ValidateLogType(v) {
		return "", false
	}
	return v, true
}

func SetLogType(id, t string) error {
	if err := validService(id); err != nil {
		return err
	}
	t = strings.ToLower(strings.TrimSpace(t))
	if !ValidateLogType(t) {
		return fmt.Errorf("bad log type %q (want console|file|both|none)", t)
	}
	return writeFile(serviceDir(id), "log-type", t)
}

func RemoveLogType(id string) error {
	if err := validService(id); err != nil {
		return err
	}
	return os.Remove(filepath.Join(serviceDir(id), "log-type"))
}

func ResetAll() error {
	return os.RemoveAll(Dir())
}

// Apply merges override maps into base: global first, then service.
func Apply(base, global, service map[string]string) map[string]string {
	out := make(map[string]string, len(base))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range global {
		if !protected[k] {
			out[k] = v
		}
	}
	for k, v := range service {
		if !protected[k] {
			out[k] = v
		}
	}
	return out
}

func EnvList(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}
