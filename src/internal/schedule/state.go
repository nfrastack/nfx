// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package schedule

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Outcome struct {
	ID       string
	LastRun  time.Time
	LastExit int
	Runs     int
	LastMS   int64
}

func stateFile(dir string) string { return filepath.Join(dir, "state") }

func LoadState(dir string) (map[string]*Outcome, error) {
	out := map[string]*Outcome{}
	data, err := os.ReadFile(stateFile(dir))
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p := strings.SplitN(line, "|", 5)
		if len(p) != 5 {
			continue
		}
		runs, _ := strconv.Atoi(p[3])
		ms, _ := strconv.ParseInt(p[4], 10, 64)
		code, _ := strconv.Atoi(p[2])
		ts, err := time.Parse(time.RFC3339, p[1])
		if err != nil {
			continue
		}
		out[p[0]] = &Outcome{ID: p[0], LastRun: ts, LastExit: code, Runs: runs, LastMS: ms}
	}
	return out, nil
}

func SaveState(dir string, out map[string]*Outcome) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	ids := make([]string, 0, len(out))
	for id := range out {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var b strings.Builder
	for _, id := range ids {
		o := out[id]
		fmt.Fprintf(&b, "%s|%s|%d|%d|%d\n", id, o.LastRun.Format(time.RFC3339), o.LastExit, o.Runs, o.LastMS)
	}
	tmpf, err := os.CreateTemp(dir, "state-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmpf.Name()
	success := false
	defer func() {
		if !success {
			os.Remove(tmpName)
		}
	}()
	if _, err := tmpf.WriteString(b.String()); err != nil {
		tmpf.Close()
		return err
	}
	if err := tmpf.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	success = true
	return os.Rename(tmpName, stateFile(dir))
}

func Record(out map[string]*Outcome, id string, started time.Time, code int) *Outcome {
	o, ok := out[id]
	if !ok {
		o = &Outcome{ID: id}
		out[id] = o
	}
	o.LastRun = started
	o.LastExit = code
	o.Runs++
	o.LastMS = time.Since(started).Milliseconds()
	return o
}

func Register(dir, name, spec, command string) (string, error) {
	if strings.ContainsAny(name, "/ \t") || name == "" || name == ".nfrastack" {
		return "", fmt.Errorf("bad job name %q", name)
	}
	if _, err := ParseSpec(spec); err != nil && !strings.HasPrefix(spec, "@reboot") {
		return "", fmt.Errorf("bad spec %q: %w", spec, err)
	}
	if strings.TrimSpace(command) == "" {
		return "", fmt.Errorf("empty command")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, strings.ToLower(name))
	if _, err := os.Stat(path); err == nil {
		return "", fmt.Errorf("%s already registered (remove it first)", path)
	}
	body := fmt.Sprintf("# Registered by nfx schedule on %s\n# Entered Value: %s %s\n\n%s %s\n",
		time.Now().Format("2006-01-02 15:04:05 MST"), spec, command, spec, command)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		return "", err
	}
	return path, nil
}
