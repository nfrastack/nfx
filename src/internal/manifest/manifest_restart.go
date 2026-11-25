// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package manifest

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

func resolveRestart(m map[string]string, env map[string]string) (RestartPolicy, error) {
	var p RestartPolicy
	if len(m) == 0 {
		return p, nil
	}
	p.Present = true
	p.Restarts = -1
	p.Burst = DefaultRestartBurst
	p.Window = DefaultRestartWindow
	p.MinUptime = DefaultRestartMinUptime
	p.Backoff = DefaultRestartBackoff
	p.BackoffMax = DefaultRestartBackoffMax
	if v, err := runawayLimit(env); err != nil {
		return p, err
	} else if v > 0 {
		p.Burst = v
	}
	if v, err := runawayDelay(env); err != nil {
		return p, err
	} else if v > 0 {
		p.Backoff = v
	}
	if v, err := runawayDuration(env, "CONTAINER_PROCESS_RUNAWAY_BACKOFF_MAX"); err != nil {
		return p, err
	} else if v > 0 {
		p.BackoffMax = v
	}
	if v, err := runawayDuration(env, "CONTAINER_PROCESS_RUNAWAY_MIN_UPTIME"); err != nil {
		return p, err
	} else if v > 0 {
		p.MinUptime = v
	}
	if v, err := runawayDuration(env, "CONTAINER_PROCESS_RUNAWAY_WINDOW"); err != nil {
		return p, err
	} else if v > 0 {
		p.Window = v
	}
	if runawayOff(env) {
		p.Window = 0
	}
	if v, ok := m["restarts"]; ok {
		n, err := strconv.Atoi(strings.TrimSpace(expand(v, env)))
		if err != nil || n < 0 {
			return p, fmt.Errorf("bad [restart] restarts %q (want N >= 0)", v)
		}
		p.Restarts = n
	}
	if v, ok := m["forever"]; ok {
		p.ForeverSet = true
		p.Forever = isTrueWord(strings.TrimSpace(expand(v, env)))
	}
	if v, ok := m["oneshot"]; ok {
		p.Oneshot = isTrueWord(strings.TrimSpace(expand(v, env)))
	}
	if v, ok := m["quiet_start"]; ok {
		p.QuietStart = isTrueWord(strings.TrimSpace(expand(v, env)))
	}
	if v, ok := m["fatal-exits"]; ok {
		for _, f := range strings.FieldsFunc(strings.TrimSpace(expand(v, env)), func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
		}) {
			n, err := strconv.Atoi(f)
			if err != nil {
				return p, fmt.Errorf("bad [restart] fatal-exits %q (want comma list of codes)", v)
			}
			p.FatalExits = append(p.FatalExits, n)
		}
	}
	if v, ok := m["on-fatal-message"]; ok {
		p.FatalMessage = v
	}
	dur := func(key string, dst *time.Duration) error {
		v, ok := m[key]
		if !ok {
			return nil
		}
		d, err := time.ParseDuration(strings.TrimSpace(expand(v, env)))
		if err != nil || d < 0 {
			return fmt.Errorf("bad [restart] %s %q (want Go duration)", key, v)
		}
		*dst = d
		return nil
	}
	if err := dur("window", &p.Window); err != nil {
		return p, err
	}
	if err := dur("min-uptime", &p.MinUptime); err != nil {
		return p, err
	}
	if err := dur("backoff", &p.Backoff); err != nil {
		return p, err
	}
	if err := dur("backoff_max", &p.BackoffMax); err != nil {
		return p, err
	}
	if v, ok := m["burst"]; ok {
		n, err := strconv.Atoi(strings.TrimSpace(expand(v, env)))
		if err != nil || n <= 0 {
			return p, fmt.Errorf("bad [restart] burst %q (want N >= 1)", v)
		}
		p.Burst = n
	}
	return p, nil
}

func runawayEnv(env map[string]string, key string) string {
	if v, ok := env[key]; ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return strings.TrimSpace(os.Getenv(key))
}

func runawayLimit(env map[string]string) (int, error) {
	v := runawayEnv(env, "CONTAINER_PROCESS_RUNAWAY_LIMIT")
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("bad CONTAINER_PROCESS_RUNAWAY_LIMIT %q (want N >= 1)", v)
	}
	return n, nil
}

func runawayDelay(env map[string]string) (time.Duration, error) {
	return runawayDuration(env, "CONTAINER_PROCESS_RUNAWAY_DELAY")
}

func runawayDuration(env map[string]string, key string) (time.Duration, error) {
	v := runawayEnv(env, key)
	if v == "" {
		return 0, nil
	}
	if n, err := strconv.Atoi(v); err == nil {
		if n < 0 {
			return 0, fmt.Errorf("bad %s %q (want seconds >= 0)", key, v)
		}
		return time.Duration(n) * time.Second, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("bad %s %q (want seconds or Go duration)", key, v)
	}
	return d, nil
}

func runawayOff(env map[string]string) bool {
	return isFalseWord(runawayEnv(env, "CONTAINER_PROCESS_RUNAWAY_PROTECTOR"))
}

func parseBlockerDuration(s, key string) (time.Duration, error) {
	if d, err := time.ParseDuration(strings.TrimSpace(s)); err == nil {
		return d, nil
	}
	if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n >= 0 {
		return time.Duration(n) * time.Second, nil
	}
	return 0, fmt.Errorf("bad [blocker] %s %q (want Go duration or bare seconds)", key, s)
}

func resolveBlocker(m map[string]string, env map[string]string) (BlockerPolicy, error) {
	var p BlockerPolicy
	if len(m) == 0 {
		return p, nil
	}
	p.Present = true
	p.FindTime = DefaultBlockerFindTime
	p.BanTime = DefaultBlockerBanTime
	p.MaxRetry = DefaultBlockerMaxRetry
	filter, fok := m["filter"]
	inline, iok := m["filter-inline"]
	if fok && iok {
		return p, fmt.Errorf("[blocker] filter and filter-inline are exclusive")
	}
	if !fok && !iok {
		return p, fmt.Errorf("[blocker] needs filter or filter-inline (nothing would ever ban)")
	}
	if fok {
		p.Filter = strings.TrimSpace(expand(filter, env))
	} else {
		p.Filter = strings.TrimSpace(expand(inline, env))
		p.Inline = true
	}
	if v, ok := m["findtime"]; ok {
		d, err := parseBlockerDuration(expand(v, env), "findtime")
		if err != nil {
			return p, err
		}
		p.FindTime = d
	}
	if v, ok := m["bantime"]; ok {
		d, err := parseBlockerDuration(expand(v, env), "bantime")
		if err != nil {
			return p, err
		}
		p.BanTime = d
	}
	if v, ok := m["maxretry"]; ok {
		n, err := strconv.Atoi(strings.TrimSpace(expand(v, env)))
		if err != nil || n <= 0 {
			return p, fmt.Errorf("bad [blocker] maxretry %q (want N >= 1)", v)
		}
		p.MaxRetry = n
	}
	if v, ok := m["action"]; ok {
		p.Action = strings.TrimSpace(expand(v, env))
	}
	if v, ok := m["unban-action"]; ok {
		p.Unban = strings.TrimSpace(expand(v, env))
	}
	if v, ok := m["ignore-ip"]; ok {
		p.IgnoreIP = strings.TrimSpace(expand(v, env))
	}
	return p, nil
}

func PruneBursts(now time.Time, window time.Duration, times []time.Time) []time.Time {
	kept := times[:0]
	for _, t := range times {
		if now.Sub(t) <= window {
			kept = append(kept, t)
		}
	}
	return kept
}

func BackoffFor(base, max time.Duration, consec int) time.Duration {
	d := base
	for i := 0; i < consec && d < max; i++ {
		d *= 2
		if d <= 0 {
			return max
		}
	}
	if max > 0 && d > max {
		return max
	}
	return d
}
