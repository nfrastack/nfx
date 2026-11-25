// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// image hardening: strip packages, paths, shells. runs only when HARDEN=true.

package container

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

var DefaultStripPkgs = []string{
	"apk-tools",
	"nano",
	"openssl",
	"ssl_client",
	"glib",
	"libsecret",
}

var DefaultStripPaths = []string{
	"etc/apk",
	"lib/apk",
	"var/cache/apk",
	"sbin/apk",
	"linuxrc",
	"etc/apk/repositories",
	"usr/share/doc",
	"usr/share/man",
	"usr/share/info",
	"usr/share/nano",
}

var LockShells = []string{
	"bin/bash",
}

type pruneRule struct {
	envVar string
	paths  []string
}

var PruneRules = []pruneRule{
	{"CONTAINER_ENABLE_SCHEDULING", []string{
		"container/base/run/available/04-scheduling",
		"container/base/init/init.d/04-scheduling",
		"container/base/defaults/04-scheduling",
		"container/base/functions/04-scheduling",
	}},
	{"CONTAINER_ENABLE_MONITORING", []string{
		"container/base/run/available/03-monitoring",
		"container/base/init/init.d/03-monitoring",
		"container/base/defaults/03-monitoring",
		"container/base/functions/03-monitoring",
		"container/base/defaults/monitoring/_zabbix",
		"container/base/defaults/monitoring/zabbix*",
		"container/base/functions/monitoring/zabbix*",
		"etc/zabbix",
		"usr/local/bin/zabbix_*",
		"var/lib/zabbix",
		"var/log/zabbix/agent",
	}},
	{"CONTAINER_ENABLE_MESSAGING", []string{
		"container/base/init/init.d/06-messaging",
		"container/base/defaults/06-messaging",
		"container/base/functions/06-messaging",
	}},
	{"CONTAINER_ENABLE_FIREWALL", []string{
		"container/base/run/available/07-firewall",
		"container/base/init/init.d/07-firewall",
		"container/base/defaults/07-firewall",
		"container/base/functions/07-firewall",
	}},
	{"CONTAINER_ENABLE_BLOCKER", []string{
		"container/base/defaults/firewall/blocker",
		"container/base/defaults/firewall/_blocker",
		"container/base/defaults/firewall/filter/sshd.conf",
		"container/base/functions/firewall/blocker",
		"container/base/functions/firewall/fail2ban*",
	}},
	{"CONTAINER_ENABLE_LOGSHIPPING", []string{
		"container/base/defaults/logging/_fluentbit",
		"container/base/defaults/logging/fluentbit*",
		"container/base/functions/logging/fluentbit*",
		"etc/fluent-bit",
		"usr/bin/fluent-bit",
		"usr/include/fluent-bit*",
	}},
	{"CONTAINER_ENABLE_VPN", []string{
		"container/base/init/init.d/08-vpn",
		"container/base/defaults/08-vpn",
		"container/base/functions/08-vpn",
		"container/base/defaults/vpn/_tailscale",
		"container/base/defaults/vpn/tailscale*",
		"container/base/functions/vpn/tailscale*",
		"usr/local/bin/tailscale*",
		"container/base/defaults/vpn/_zerotier",
		"container/base/defaults/vpn/zerotier*",
		"container/base/functions/vpn/zerotier",
		"usr/sbin/zerotier-one",
	}},
	{"CONTAINER_ENABLE_SECRETS", []string{
		"container/base/init/init.d/01-secrets",
		"container/base/defaults/01-secrets",
		"container/base/functions/01-secrets",
	}},
	{"CONTAINER_ENABLE_METRICS", []string{
		"container/base/init/init.d/02-metrics",
		"container/base/defaults/02-metrics",
		"container/base/functions/02-metrics",
	}},
}

type backendPruneRule struct {
	selector string
	selected string
	paths    []string
}

var BackendPruneRules = []backendPruneRule{
	{"CONTAINER_VPN_BACKEND", "tailscale", []string{
		"container/base/defaults/vpn/_zerotier",
		"container/base/defaults/vpn/zerotier*",
		"container/base/functions/vpn/zerotier*",
		"usr/sbin/zerotier-one",
	}},
	{"CONTAINER_VPN_BACKEND", "zerotier", []string{
		"container/base/defaults/vpn/_tailscale",
		"container/base/defaults/vpn/tailscale*",
		"container/base/functions/vpn/tailscale*",
		"usr/local/bin/tailscale*",
	}},
	{"CONTAINER_LOGSHIPPING_BACKEND", "nfx", []string{
		"container/base/defaults/logging/_fluentbit",
		"container/base/defaults/logging/fluentbit*",
		"container/base/functions/logging/fluentbit*",
	}},
	{"CONTAINER_LOGSHIPPING_BACKEND", "fluentbit", []string{
		}},
}

type Options struct {
	Root string
	Env map[string]string
	Enable bool
	KeepPkgs []string
	ExtraRM []string
	KeepShells bool
	NoPrune bool
	DryRun bool
	LookPath func(string) (string, error)
	ApkDel   func(pkgs []string) error
	ApkInfo  func(pkg string) ([]string, error)
	Log func(format string, args ...any)
}

func IsDisabled(env map[string]string, name string) bool {
	v, ok := env[name]
	return ok && !strings.EqualFold(strings.TrimSpace(v), "true")
}

func StripPkgs(keep []string) []string {
	skip := map[string]bool{}
	for _, k := range keep {
		if k = strings.TrimSpace(k); k != "" {
			skip[k] = true
		}
	}
	var out []string
	for _, p := range DefaultStripPkgs {
		if !skip[p] {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func (o *Options) pinnedVirtuals(pkgs []string) []string {
	want := map[string]bool{}
	for _, p := range pkgs {
		want[p] = true
	}
	full, err := o.resolve("etc/apk/world")
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return nil
	}
	info := o.ApkInfo
	if info == nil {
		info = defaultApkInfo
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		name := strings.TrimSpace(strings.SplitN(line, "=", 2)[0])
		if len(name) < 2 || name[0] != '.' {
			continue
		}
		deps, err := info(name)
		if err != nil {
			continue
		}
		for _, d := range deps {
			if want[strings.TrimSpace(d)] {
				out = append(out, name)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

func defaultApkInfo(pkg string) ([]string, error) {
	cmd := exec.Command("apk", "info", "--depends", pkg)
	var stdout strings.Builder
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	lines := strings.Split(stdout.String(), "\n")
	var out []string
	for _, line := range lines[1:] {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out, nil
}

func (o *Options) root() string {
	if o.Root == "" {
		return "/"
	}
	return o.Root
}

func (o *Options) logf(format string, args ...any) {
	if o.Log != nil {
		o.Log(format, args...)
	}
}

func (o *Options) resolve(p string) (string, error) {
	p = filepath.Clean("/" + p)
	full := filepath.Join(o.root(), p)
	rel, err := filepath.Rel(o.root(), full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("refusing to leave root: %q", p)
	}
	return full, nil
}

func (o *Options) expand(pattern string) []string {
	full, err := o.resolve(strings.TrimSuffix(pattern, "*"))
	if err != nil {
		o.logf("skip %q: %v", pattern, err)
		return nil
	}
	if !strings.Contains(pattern, "*") {
		return []string{full}
	}
	matches, err := filepath.Glob(full + "*")
	if err != nil {
		o.logf("skip %q: %v", pattern, err)
		return nil
	}
	return matches
}

func (o *Options) removePath(path string) {
	if path == o.root() {
		o.logf("refusing to remove root")
		return
	}
	info, err := os.Lstat(path)
	if err != nil {
		if !os.IsNotExist(err) {
			o.logf("stat %s: %v", path, err)
		}
		return
	}
	_ = info
	rel := strings.TrimPrefix(path, o.root())
	if rel == "" {
		rel = "/"
	}
	if o.DryRun {
		o.logf("would remove %s", rel)
		return
	}
	if err := os.RemoveAll(path); err != nil {
		o.logf("remove %s: %v", rel, err)
		return
	}
	o.logf("removed %s", rel)
}

func Harden(o Options) error {

	if o.LookPath == nil {
		o.LookPath = exec.LookPath
	}

	if pkgs := StripPkgs(o.KeepPkgs); len(pkgs) > 0 {
		if _, err := o.LookPath("apk"); err != nil {
			o.logf("apk not found, skipping package strip")
		} else if o.DryRun {
			o.logf("would apk del %s", strings.Join(pkgs, " "))
		} else {
			del := o.ApkDel
			if del == nil {
				del = func(p []string) error {
					cmd := exec.Command("apk", append([]string{"del"}, p...)...)
					cmd.Stdout = os.Stderr
					cmd.Stderr = os.Stderr
					return cmd.Run()
				}
			}
			pkgs = append(append([]string{}, pkgs...))
			for i, p := range pkgs {
				if p == "apk-tools" {
					pkgs = append(append(pkgs[:i:i], pkgs[i+1:]...), p)
					break
				}
			}
			for _, v := range o.pinnedVirtuals(pkgs) {
				if err := del([]string{v}); err != nil {
					o.logf("apk del %s: %v (continuing)", v, err)
					continue
				}
				o.logf("apk del %s", v)
			}
			for _, p := range pkgs {
				if err := del([]string{p}); err != nil {
					o.logf("apk del %s: %v (continuing)", p, err)
					continue
				}
				o.logf("apk del %s", p)
			}
		}
	}

	paths := append(append([]string{}, DefaultStripPaths...), o.ExtraRM...)
	seen := map[string]bool{}
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		for _, m := range o.expand(p) {
			o.removePath(m)
		}
	}

	if !o.KeepShells {
		for _, s := range []string{"bin/sh", "bin/ash"} {
			full, err := o.resolve(s)
			if err != nil {
				continue
			}
			if _, err := os.Lstat(full); err != nil {
				continue
			}
			if o.DryRun {
				o.logf("would remove /%s", s)
				continue
			}
			if err := os.Remove(full); err != nil {
				o.logf("remove /%s: %v", s, err)
				continue
			}
			o.logf("removed /%s", s)
		}
		lock := LockShells
		if strings.EqualFold(strings.TrimSpace(o.Env["CONTAINER_HARDEN_LOCK_BUSYBOX"]), "true") {
			lock = append(append([]string{}, LockShells...), "bin/busybox")
		}
		for _, s := range lock {
			full, err := o.resolve(s)
			if err != nil {
				continue
			}
			if _, err := os.Lstat(full); err != nil {
				continue
			}
			if o.DryRun {
				o.logf("would chmod 700 /%s", s)
				continue
			}
			if err := os.Chmod(full, 0o700); err != nil {
				o.logf("chmod 700 /%s: %v", s, err)
				continue
			}
			o.logf("chmod 700 /%s", s)
		}
	}

	if !o.NoPrune {
		for _, r := range PruneRules {
			if !IsDisabled(o.Env, r.envVar) {
				continue
			}
			for _, p := range r.paths {
				for _, m := range o.expand(p) {
					o.removePath(m)
				}
			}
		}
		for _, r := range BackendPruneRules {
			sel, ok := o.Env[r.selector]
			if !ok || sel == "" {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(sel), r.selected) {
				continue
			}
			for _, p := range r.paths {
				for _, m := range o.expand(p) {
					o.removePath(m)
				}
			}
		}
	}

	if !o.DryRun {
		marker := filepath.Join(o.root(), "etc", "nfx-hardened")
		if err := os.WriteFile(marker, []byte("hardened\n"), 0o644); err != nil {
			o.logf("marker %s: %v", marker, err)
		} else {
			o.logf("marked hardened")
		}
	}

	return nil
}
