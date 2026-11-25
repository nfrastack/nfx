// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package rotate

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type State struct {
	path string
	days map[string]string
}

func LoadState(path string) (*State, error) {
	s := &State{path: path, days: map[string]string{}}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return nil, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var p, d string
		if strings.HasPrefix(line, "\"") {
			end := strings.Index(line[1:], "\"")
			if end < 0 {
				continue
			}
			p = line[1 : end+1]
			d = strings.TrimSpace(line[end+2:])
		} else {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			p, d = fields[0], fields[1]
		}
		if len(d) >= 10 {
			s.days[p] = d[:10]
		}
	}
	return s, nil
}

func (s *State) Entries() map[string]string {
	out := map[string]string{}
	if s == nil {
		return out
	}
	for k, v := range s.days {
		out[k] = v
	}
	return out
}

func (s *State) DoneToday(path string, now time.Time) bool {
	if s == nil {
		return false
	}
	d, ok := s.days[path]
	return ok && d == now.Format("2006-01-02")
}

func (s *State) Mark(path string, now time.Time) error {
	if s == nil {
		return nil
	}
	s.days[path] = now.Format("2006-01-02")
	var b strings.Builder
	for p, d := range s.days {
		fmt.Fprintf(&b, "%q %s\n", p, d)
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
