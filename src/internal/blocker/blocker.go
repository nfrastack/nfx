// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// fail2ban replacement for containers.

package blocker

import (
	"github.com/nfrastack/nfx/internal/manifest"
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const hostPat = `(?:(?:25[0-5]|2[0-4][0-9]|[01]?[0-9][0-9]?)\.){3}(?:25[0-5]|2[0-4][0-9]|[01]?[0-9][0-9]?)|(?:[0-9a-fA-F]{0,4}:){2,7}[0-9a-fA-F]{0,4}`

type Options struct {
	Filter       string
	FilterInline bool
	LogPaths     []string
	MaxRetry     int
	FindTime     time.Duration
	BanTime      time.Duration
	Action       string
	UnbanAction  string
	DryRun       bool
	IgnoreIPs    []string
	Now func() time.Time
	Poll time.Duration
	OnBan   func(ip string)
	OnUnban func(ip string)
	StateDir string
}

const DefaultPoll = 250 * time.Millisecond

var DefaultStateDir = manifest.StateDir() + "/nfx/blocker"

const DefaultAction = "iptables -w -I INPUT 1 -s {ip} -j DROP"

type Filter struct {
	Fail   []*regexp.Regexp
	Ignore []*regexp.Regexp
}

func ParseFilterFile(path string) (*Filter, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var fail, ignore []string
	var cur *[]string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, ";") {
			continue
		}
		if strings.HasPrefix(trim, "[") {
			cur = nil
			continue
		}
		if key, val, ok := cutKey(trim); ok {
			switch strings.ToLower(key) {
			case "failregex":
				fail = append(fail, val)
				cur = &fail
			case "ignoreregex":
				ignore = append(ignore, val)
				cur = &ignore
			default:
				cur = nil
			}
			continue
		}
		if cur != nil && (line[0] == ' ' || line[0] == '\t') {
			*cur = append(*cur, trim)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return compileFilter(fail, ignore)
}

func CompileInline(pat string) (*Filter, error) {
	return compileFilter([]string{pat}, nil)
}

func cutKey(line string) (key, val string, ok bool) {
	for i := 0; i < len(line); i++ {
		if line[i] == '=' || line[i] == ':' {
			if line[i] == ':' && (i+1 >= len(line) || line[i+1] != ' ') {
				continue
			}
			return strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+1:]), true
		}
	}
	return "", "", false
}

func compileFilter(fail, ignore []string) (*Filter, error) {
	compile := func(pats []string) ([]*regexp.Regexp, error) {
		var out []*regexp.Regexp
		for _, p := range pats {
			if p == "" {
				continue
			}
			re, err := regexp.Compile(interpolateHost(p))
			if err != nil {
				return nil, fmt.Errorf("bad pattern %q: %v", p, err)
			}
			out = append(out, re)
		}
		return out, nil
	}
	f, err := compile(fail)
	if err != nil {
		return nil, err
	}
	ig, err := compile(ignore)
	if err != nil {
		return nil, err
	}
	return &Filter{Fail: f, Ignore: ig}, nil
}

func interpolateHost(pat string) string {
	if strings.Contains(pat, "<HOST>") && !strings.Contains(pat, "?P<host>") {
		pat = strings.ReplaceAll(pat, "<HOST>", "(?P<host>"+hostPat+")")
	}
	return pat
}

func (f *Filter) MatchIP(line string) string {
	for _, re := range f.Ignore {
		if re.MatchString(line) {
			return ""
		}
	}
	for _, re := range f.Fail {
		m := re.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		for i, name := range re.SubexpNames() {
			if name == "host" && validIP(m[i]) {
				return m[i]
			}
		}
	}
	return ""
}

func validIP(s string) bool {
	return net.ParseIP(s) != nil
}

type Tracker struct {
	maxRetry int
	find     time.Duration
	ban      time.Duration
	now      func() time.Time
	ignore   []net.IP
	ignoreN  []*net.IPNet
	hits     map[string][]time.Time
	banned   map[string]time.Time
}

func NewTracker(maxRetry int, find, ban time.Duration, ignore []string, now func() time.Time) *Tracker {
	t := &Tracker{
		maxRetry: maxRetry,
		find:     find,
		ban:      ban,
		now:      now,
		hits:     map[string][]time.Time{},
		banned:   map[string]time.Time{},
	}
	if t.now == nil {
		t.now = time.Now
	}
	for _, s := range ignore {
		if ip := net.ParseIP(strings.TrimSpace(s)); ip != nil {
			t.ignore = append(t.ignore, ip)
			continue
		}
		if _, n, err := net.ParseCIDR(strings.TrimSpace(s)); err == nil {
			t.ignoreN = append(t.ignoreN, n)
		}
	}
	return t
}

func (t *Tracker) Ignored(ip string) bool {
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return true
	}
	if parsed.IsLoopback() {
		return true
	}
	for _, ig := range t.ignore {
		if ig.Equal(parsed) {
			return true
		}
	}
	for _, n := range t.ignoreN {
		if n.Contains(parsed) {
			return true
		}
	}
	return false
}

func (t *Tracker) Banned(ip string) bool {
	_, ok := t.banned[ip]
	return ok
}

func (t *Tracker) Observe(ip string) bool {
	if ip == "" || t.Ignored(ip) || t.Banned(ip) {
		return false
	}
	now := t.now()
	cutoff := now.Add(-t.find)
	kept := t.hits[ip][:0]
	for _, h := range t.hits[ip] {
		if h.After(cutoff) {
			kept = append(kept, h)
		}
	}
	kept = append(kept, now)
	t.hits[ip] = kept
	if len(kept) >= t.maxRetry {
		t.banned[ip] = now.Add(t.ban)
		delete(t.hits, ip)
		return true
	}
	return false
}

func (t *Tracker) Sweep() []string {
	now := t.now()
	var out []string
	for ip, until := range t.banned {
		if !now.Before(until) {
			delete(t.banned, ip)
			out = append(out, ip)
		}
	}
	return out
}

func DeriveUnban(action, unban string) string {
	if unban != "" {
		return unban
	}
	if i := strings.Index(action, "-I "); i >= 0 {
		return action[:i] + "-D " + action[i+3:]
	}
	return action
}

func ParseDuration(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		return d, nil
	}
	if n, err := strconv.Atoi(s); err == nil && n >= 0 {
		return time.Duration(n) * time.Second, nil
	}
	return 0, fmt.Errorf("bad duration %q", s)
}

type Follower struct {
	paths []string
	offs  map[string]int64
	poll  time.Duration
}

func NewFollower(paths []string, poll time.Duration) *Follower {
	if poll <= 0 {
		poll = DefaultPoll
	}
	f := &Follower{paths: paths, offs: map[string]int64{}, poll: poll}
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil {
			f.offs[p] = st.Size()
		}
	}
	return f
}

func (f *Follower) Changed() []string {
	var out []string
	for _, p := range f.paths {
		off, seen := f.offs[p]
		if !seen {
			if st, err := os.Stat(p); err == nil {
				f.offs[p] = st.Size()
			}
			continue
		}
		lines, newOff, ok := readNew(p, off)
		if !ok {
			continue
		}
		f.offs[p] = newOff
		out = append(out, lines...)
	}
	return out
}

func readNew(path string, off int64) ([]string, int64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, off, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, off, false
	}
	if st.Size() < off {
		off = 0
	}
	if st.Size() == off {
		return nil, off, true
	}
	if _, err := f.Seek(off, 0); err != nil {
		return nil, off, false
	}
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	pos, err := f.Seek(0, 1)
	if err != nil {
		return nil, off, false
	}
	return lines, pos, true
}

func Run(ctx context.Context, o Options) int {
	var filter *Filter
	var err error
	if o.FilterInline {
		filter, err = CompileInline(o.Filter)
	} else {
		filter, err = ParseFilterFile(o.Filter)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "blocker: %v\n", err)
		return 1
	}
	if len(filter.Fail) == 0 {
		fmt.Fprintln(os.Stderr, "blocker: no failregexes (nothing would ever ban)")
		return 1
	}
	if len(o.LogPaths) == 0 {
		fmt.Fprintln(os.Stderr, "blocker: no --logpath (nothing to watch)")
		return 1
	}
	if o.MaxRetry <= 0 {
		fmt.Fprintln(os.Stderr, "blocker: --maxretry must be >= 1")
		return 1
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	track := NewTracker(o.MaxRetry, o.FindTime, o.BanTime, o.IgnoreIPs, now)
	if o.StateDir != "" {
		if bans, err := LoadBans(o.StateDir); err != nil {
			fmt.Fprintf(os.Stderr, "blocker: state: %v\n", err)
		} else if len(bans) > 0 {
			track.Restore(bans)
			fmt.Fprintf(os.Stderr, "blocker: resumed %d live ban(s)\n", len(track.Snapshot()))
		}
	}
	save := func() {
		if o.StateDir == "" {
			return
		}
		if err := SaveBans(o.StateDir, track.Snapshot()); err != nil {
			fmt.Fprintf(os.Stderr, "blocker: state: %v\n", err)
		}
	}
	unban := DeriveUnban(o.Action, o.UnbanAction)
	follow := NewFollower(o.LogPaths, o.Poll)

	act := func(template, ip, verb string) {
		cmd := strings.ReplaceAll(template, "{ip}", ip)
		if o.DryRun {
			fmt.Printf("blocker: dry-run: would %s %s (%s)\n", verb, ip, cmd)
			return
		}
		fmt.Printf("blocker: %s %s\n", verb, ip)
		c := exec.Command("sh", "-c", cmd)
		c.Stdout = os.Stdout
		c.Stderr = os.Stderr
		if err := c.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "blocker: %s %s: %v\n", verb, ip, err)
		}
	}

	tick := time.NewTicker(follow.poll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return 0
		case <-tick.C:
			changed := false
			for _, line := range follow.Changed() {
				if ip := filter.MatchIP(line); track.Observe(ip) {
					if o.OnBan != nil {
						o.OnBan(ip)
					}
					act(o.Action, ip, "ban")
					changed = true
				}
			}
			for _, ip := range track.Sweep() {
				if o.OnUnban != nil {
					o.OnUnban(ip)
				}
				act(unban, ip, "unban")
				changed = true
			}
			if changed {
				save()
			}
		}
	}
}
