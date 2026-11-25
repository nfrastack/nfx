// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package schedule

import (
	"bufio"
	"fmt"
	"github.com/nfrastack/nfx/internal/manifest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	DefaultDir = "/container/cron"
)

var DefaultStateDir = manifest.StateDir() + "/nfx/schedule"

type Job struct {
	ID           string
	File         string
	Spec         string
	Command      string
	Reboot       bool
	Minutes      *Minute
	Timeout      time.Duration
	TimeoutGrace time.Duration
	Delay        time.Duration
	Jitter       time.Duration
	Backoff      time.Duration
	Retry        int
	Until        string
	OnExit       []string
	Once         bool
	Singleton    bool
	Prefix       string
}

func trustedFragment(path string) (bool, string) {
	fi, err := os.Stat(path)
	if err != nil {
		return false, err.Error()
	}
	if fi.Mode().Perm()&0o002 != 0 {
		return false, "world-writable"
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return false, "unstatable"
	}
	if st.Uid != 0 && int(st.Uid) != os.Geteuid() {
		return false, fmt.Sprintf("owned by uid %d", st.Uid)
	}
	return true, ""
}

func LoadDir(dir string) ([]Job, []string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	var jobs []Job
	var notices []string
	names := []string{}
	for _, e := range entries {
		if e.IsDir() || e.Name() == ".nfrastack" {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	lineNo := map[string]int{}
	for _, name := range names {
		if ok, why := trustedFragment(filepath.Join(dir, name)); !ok {
			notices = append(notices, fmt.Sprintf("%s: untrusted, skipped (%s)", name, why))
			continue
		}
		lines, err := stanzaLines(filepath.Join(dir, name))
		if err != nil {
			notices = append(notices, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		var pending Directive
		for _, line := range lines {
			lineNo[name]++
			if line.comment {
				if d, ok := parseDirective(line.text); ok {
					if d.err != nil {
						notices = append(notices, fmt.Sprintf("%s:%d: %v", name, lineNo[name], d.err))
						continue
					}
					if d.timeout > 0 {
						pending.timeout = d.timeout
					}
					if d.grace > 0 {
						pending.grace = d.grace
					}
					if d.delay > 0 {
						pending.delay = d.delay
					}
					if d.prefix != "" {
						pending.prefix = d.prefix
					}
				}
				continue
			}
			spec, cmd, reboot, ok := splitSpec(line.text)
			if !ok {
				notices = append(notices, fmt.Sprintf("%s:%d: not a schedule line, skipped: %q", name, lineNo[name], line.text))
				pending = Directive{}
				continue
			}
			inline, cmd, err := parseInlineDirectives(cmd)
			if err != nil {
				notices = append(notices, fmt.Sprintf("%s:%d: %v", name, lineNo[name], err))
				pending = Directive{}
				continue
			}
			d := pending
			if inline.timeout > 0 {
				d.timeout = inline.timeout
			}
			if inline.grace > 0 {
				d.grace = inline.grace
			}
			if inline.delay > 0 {
				d.delay = inline.delay
			}
			if inline.jitter > 0 {
				d.jitter = inline.jitter
			}
			if inline.backoff > 0 {
				d.backoff = inline.backoff
			}
			if inline.retry > 0 {
				d.retry = inline.retry
			}
			if inline.until != "" {
				d.until = inline.until
			}
			if inline.prefix != "" {
				d.prefix = inline.prefix
			}
			d.onExit = append(d.onExit, inline.onExit...)
			d.once = d.once || inline.once
			d.singleton = d.singleton || inline.singleton
			jobs = append(jobs, Job{File: name, Spec: spec, Command: cmd, Reboot: reboot, Timeout: d.timeout, TimeoutGrace: d.grace, Delay: d.delay, Jitter: d.jitter, Backoff: d.backoff, Retry: d.retry, Until: d.until, OnExit: d.onExit, Once: d.once, Singleton: d.singleton, Prefix: d.prefix})
			pending = Directive{}
		}
	}
	counts := map[string]int{}
	for _, j := range jobs {
		counts[j.File]++
	}
	n := map[string]int{}
	for i := range jobs {
		if counts[jobs[i].File] > 1 {
			n[jobs[i].File]++
			jobs[i].ID = fmt.Sprintf("%s#%d", jobs[i].File, n[jobs[i].File])
		} else {
			jobs[i].ID = jobs[i].File
		}
		if !jobs[i].Reboot {
			m, err := ParseSpec(jobs[i].Spec)
			if err != nil {
				notices = append(notices, fmt.Sprintf("%s: bad spec %q: %v", jobs[i].ID, jobs[i].Spec, err))
				continue
			}
			jobs[i].Minutes = &m
		}
	}
	return jobs, notices, nil
}

type rawLine struct {
	text    string
	comment bool
}

func stanzaLines(path string) ([]rawLine, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []rawLine
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		out = append(out, rawLine{text: line, comment: strings.HasPrefix(line, "#")})
	}
	return out, sc.Err()
}

type Directive struct {
	timeout   time.Duration
	grace     time.Duration
	delay     time.Duration
	jitter    time.Duration
	backoff   time.Duration
	retry     int
	until     string
	onExit    []string
	once      bool
	singleton bool
	prefix    string
	err       error
}

func parseDirective(line string) (Directive, bool) {
	if !strings.HasPrefix(line, "#") {
		return Directive{}, false
	}
	body := strings.TrimSpace(strings.TrimPrefix(line, "#"))
	lower := strings.ToLower(body)
	var key, val string
	switch {
	case strings.HasPrefix(lower, "timeout-grace:"):
		key = "timeout-grace"
		val = strings.TrimSpace(body[len("timeout-grace:"):])
	case strings.HasPrefix(lower, "timeout:"):
		key = "timeout"
		val = strings.TrimSpace(body[len("timeout:"):])
	case strings.HasPrefix(lower, "name:") || strings.HasPrefix(lower, "prefix:"):
		val = strings.TrimSpace(body[strings.Index(body, ":")+1:])
		if val == "" {
			return Directive{err: fmt.Errorf("empty name")}, true
		}
		return Directive{prefix: val}, true
	default:
		return Directive{}, false
	}
	d, err := parseSecs(val)
	if err != nil {
		return Directive{err: fmt.Errorf("bad duration %q", val)}, true
	}
	if key == "timeout-grace" {
		return Directive{grace: d}, true
	}
	return Directive{timeout: d}, true
}

func parseInlineDirectives(cmd string) (Directive, string, error) {
	var d Directive
	fields := strings.Fields(cmd)
	i := 0
	for ; i < len(fields); i++ {
		key, val, hasVal := strings.Cut(fields[i], "=")
		if !strings.HasPrefix(key, "@") {
			break
		}
		switch key {
		case "@once", "@singleton":
			if key == "@once" {
				d.once = true
			} else {
				d.singleton = true
			}
			continue
		case "@delay", "@jitter", "@backoff", "@timeout", "@timeout-grace", "@retry", "@until", "@on-exit", "@name", "@prefix":
		default:
			return d, cmd, nil
		}
		if !hasVal {
			return d, cmd, fmt.Errorf("%s needs a value", key)
		}
		switch key {
		case "@delay", "@jitter", "@backoff", "@timeout", "@timeout-grace":
			dur, err := parseSecs(val)
			if err != nil {
				return d, cmd, fmt.Errorf("bad %s %q", key, val)
			}
			switch key {
			case "@delay":
				d.delay = dur
			case "@jitter":
				d.jitter = dur
			case "@backoff":
				d.backoff = dur
			case "@timeout":
				d.timeout = dur
			case "@timeout-grace":
				d.grace = dur
			}
		case "@retry":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return d, cmd, fmt.Errorf("bad @retry %q", val)
			}
			d.retry = n
		case "@name", "@prefix":
			d.prefix = val
		case "@until":
			d.until = val
		case "@on-exit":
			d.onExit = append(d.onExit, val)
		}
	}
	if i == 0 {
		return d, cmd, nil
	}
	return d, strings.Join(fields[i:], " "), nil
}

func parseSecs(s string) (time.Duration, error) {
	if d, err := time.ParseDuration(s); err == nil {
		return d, nil
	}
	if n, err := strconv.Atoi(s); err == nil && n >= 0 {
		return time.Duration(n) * time.Second, nil
	}
	return 0, fmt.Errorf("bad duration %q", s)
}

func splitSpec(line string) (spec, cmd string, reboot bool, ok bool) {
	if strings.HasPrefix(line, "@") {
		fields := strings.SplitN(line, " ", 2)
		if len(fields) != 2 || strings.TrimSpace(fields[1]) == "" {
			return "", "", false, false
		}
		nick := strings.ToLower(fields[0])
		if nick == "@reboot" {
			return nick, strings.TrimSpace(fields[1]), true, true
		}
		if _, known := nicknames[nick]; !known {
			return "", "", false, false
		}
		return nick, strings.TrimSpace(fields[1]), false, true
	}
	fields := strings.Fields(line)
	if len(fields) < 6 {
		return "", "", false, false
	}
	return strings.Join(fields[:5], " "), strings.Join(fields[5:], " "), false, true
}

var nicknames = map[string]string{
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
	"@monthly":  "0 0 1 * *",
	"@weekly":   "0 0 * * 0",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@hourly":   "0 * * * *",
}

type Minute struct {
	Min, Hour, Dom, Mon, Dow field
	raw                      string
}

type field struct {
	star   bool
	values map[int]bool
}

func ParseSpec(spec string) (Minute, error) {
	if exp, ok := nicknames[strings.ToLower(spec)]; ok {
		spec = exp
	}
	parts := strings.Fields(spec)
	if len(parts) != 5 {
		return Minute{}, fmt.Errorf("want 5 fields, got %d", len(parts))
	}
	bounds := [][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	names := []map[string]int{nil, nil, nil, monthNames(), dowNames()}
	var m Minute
	fields := []*field{&m.Min, &m.Hour, &m.Dom, &m.Mon, &m.Dow}
	for i, p := range parts {
		f, err := parseField(p, bounds[i][0], bounds[i][1], names[i])
		if err != nil {
			return Minute{}, fmt.Errorf("field %d: %w", i+1, err)
		}
		*fields[i] = f
	}
	m.raw = spec
	return m, nil
}

func monthNames() map[string]int {
	return map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}
}

func dowNames() map[string]int {
	return map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}
}

func parseField(s string, lo, hi int, names map[string]int) (field, error) {
	f := field{values: map[int]bool{}}
	if s == "*" {
		f.star = true
		return f, nil
	}
	lower := strings.ToLower(s)
	if names != nil {
		for name, num := range names {
			lower = strings.ReplaceAll(lower, name, strconv.Itoa(num))
		}
	}
	for _, part := range strings.Split(lower, ",") {
		step := 1
		base := part
		if i := strings.Index(part, "/"); i >= 0 {
			var err error
			step, err = strconv.Atoi(part[i+1:])
			if err != nil || step < 1 {
				return f, fmt.Errorf("bad step in %q", s)
			}
			base = part[:i]
		}
		var from, to int
		switch {
		case base == "*" || base == "":
			from, to = lo, hi
		case strings.Contains(base, "-"):
			ab := strings.SplitN(base, "-", 2)
			var err error
			from, err = strconv.Atoi(ab[0])
			if err != nil {
				return f, fmt.Errorf("bad range in %q", s)
			}
			to, err = strconv.Atoi(ab[1])
			if err != nil {
				return f, fmt.Errorf("bad range in %q", s)
			}
		default:
			var err error
			from, err = strconv.Atoi(base)
			if err != nil {
				return f, fmt.Errorf("bad value in %q", s)
			}
			to = from
		}
		if from < lo || to > hi || from > to {
			return f, fmt.Errorf("value out of range %d-%d in %q", lo, hi, s)
		}
		for v := from; v <= to; v += step {
			f.values[v] = true
			if hi == 7 && v == 7 {
				f.values[0] = true
			}
		}
	}
	return f, nil
}

func (m Minute) Due(t time.Time) bool {
	if !(m.Min.star || m.Min.values[t.Minute()]) ||
		!(m.Hour.star || m.Hour.values[t.Hour()]) ||
		!(m.Mon.star || m.Mon.values[int(t.Month())]) {
		return false
	}
	domStar, dowStar := m.Dom.star, m.Dow.star
	domHit, dowHit := m.Dom.values[t.Day()], m.Dow.values[int(t.Weekday())]
	switch {
	case domStar && dowStar:
		return true
	case !domStar && dowStar:
		return domHit
	case domStar && !dowStar:
		return dowHit
	default:
		return domHit || dowHit
	}
}
