// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package blocker

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func stateFile(dir string) string { return filepath.Join(dir, "bans") }

func trackerNow(t *Tracker) time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

func LoadBans(dir string) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	data, err := os.ReadFile(stateFile(dir))
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	now := time.Now()
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p := strings.SplitN(line, "|", 2)
		if len(p) != 2 {
			continue
		}
		exp, err := time.Parse(time.RFC3339, strings.TrimSpace(p[1]))
		if err != nil || !exp.After(now) {
			continue
		}
		if ip := strings.TrimSpace(p[0]); net.ParseIP(ip) != nil {
			out[ip] = exp
		}
	}
	return out, nil
}

func SaveBans(dir string, bans map[string]time.Time) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	ips := make([]string, 0, len(bans))
	for ip := range bans {
		ips = append(ips, ip)
	}
	sort.Strings(ips)
	var b strings.Builder
	for _, ip := range ips {
		fmt.Fprintf(&b, "%s|%s\n", ip, bans[ip].Format(time.RFC3339))
	}
	tmpf, err := os.CreateTemp(dir, "bans-*.tmp")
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

func (t *Tracker) Snapshot() map[string]time.Time {
	out := map[string]time.Time{}
	now := trackerNow(t)
	for ip, exp := range t.banned {
		if exp.After(now) {
			out[ip] = exp
		}
	}
	return out
}

func (t *Tracker) Restore(bans map[string]time.Time) {
	now := trackerNow(t)
	for ip, exp := range bans {
		if exp.After(now) {
			t.banned[ip] = exp
		}
	}
}
