// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// image hardening: strip packages, paths, shells. runs only when HARDEN=true.

package container

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	{"CONTAINER_LOGSHIPPING_BACKEND", "fluentbit", []string{}},
}

type Options struct {
	Root        string
	Env         map[string]string
	Enable      bool
	KeepPkgs    []string
	ExtraRM     []string
	KeepShells  bool
	NoPrune     bool
	DryRun      bool
	LookPath    func(string) (string, error)
	ApkDel      func(pkgs []string) error
	ApkInfo     func(pkg string) ([]string, error)
	ApkFileList func(pkg string) ([]string, error)
	Log         func(format string, args ...any)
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

// runtimeScanRoots are the image directories holding runtime logic that may
// invoke packaged executables. The walker skips build metadata and state.
var runtimeScanRoots = []string{
	"container",
	"usr/local/bin",
	"usr/local/sbin",
}

var runtimeScanSkipDirs = map[string]bool{
	"build": true,
	"state": true,
}

// packageBinaries returns the executable basenames owned by an apk package.
func (o *Options) packageBinaries(pkg string) []string {
	fileList := o.ApkFileList
	if fileList == nil {
		fileList = defaultApkFileList
	}
	files, err := fileList(pkg)
	if err != nil {
		o.logf("apk info -L %s: %v", pkg, err)
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, f := range files {
		rel := normalizeHardenPath(f)
		if rel == "" {
			continue
		}
		executable := false
		for _, seg := range strings.Split(rel, "/") {
			if seg == "bin" || seg == "sbin" {
				executable = true
				break
			}
		}
		if !executable {
			if full, err := o.resolve(rel); err == nil {
				if fi, err := os.Stat(full); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
					executable = true
				}
			}
		}
		if !executable {
			continue
		}
		base := filepath.Base(rel)
		if base == "" || base == "." || seen[base] {
			continue
		}
		seen[base] = true
		out = append(out, base)
	}
	sort.Strings(out)
	return out
}

// scanRuntimeReferences reports which names appear as command tokens in the
// image's runtime scripts. Matching is deliberately loose: a false positive
// only keeps an extra package, while a false negative can break container init.
func (o *Options) scanRuntimeReferences(names []string) map[string]bool {
	if len(names) == 0 {
		return nil
	}
	sorted := append([]string{}, names...)
	sort.Slice(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })
	quoted := make([]string, len(sorted))
	for i, n := range sorted {
		quoted[i] = regexp.QuoteMeta(n)
	}
	re, err := regexp.Compile(`\b(?:` + strings.Join(quoted, "|") + `)\b`)
	if err != nil {
		o.logf("auto-keep scan: %v", err)
		return nil
	}
	found := map[string]bool{}
	for _, root := range runtimeScanRoots {
		full, err := o.resolve(root)
		if err != nil {
			continue
		}
		_ = filepath.WalkDir(full, func(path string, d os.DirEntry, err error) error {
			if err != nil || d == nil {
				return nil
			}
			if d.IsDir() {
				if path != full && runtimeScanSkipDirs[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if len(found) == len(names) {
				return filepath.SkipAll
			}
			info, err := d.Info()
			if err != nil || info.Size() > 2<<20 {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil || bytes.IndexByte(data, 0) >= 0 {
				return nil
			}
			for _, m := range re.FindAll(data, -1) {
				found[string(m)] = true
			}
			return nil
		})
	}
	return found
}

// autoKeepRuntimePackages rescues default-strip packages whose binaries are
// referenced by runtime scripts. Packages removed by an explicit manifest
// remove_packages decision are left untouched.
func (o *Options) autoKeepRuntimePackages(pkgs []string, dec map[string]hardenDecision) []string {
	owners := map[string]map[string]bool{}
	var candidates []string
	for _, pkg := range pkgs {
		d := dec[pkg]
		if d.keep || d.layer != hardenLayerDefaults {
			continue
		}
		for _, bin := range o.packageBinaries(pkg) {
			if owners[bin] == nil {
				owners[bin] = map[string]bool{}
				candidates = append(candidates, bin)
			}
			owners[bin][pkg] = true
		}
	}
	if len(candidates) == 0 {
		return pkgs
	}
	referenced := o.scanRuntimeReferences(candidates)
	if len(referenced) == 0 {
		return pkgs
	}
	rescue := map[string]string{}
	for bin := range referenced {
		for pkg := range owners[bin] {
			if _, ok := rescue[pkg]; !ok {
				rescue[pkg] = bin
			}
		}
	}
	var out []string
	for _, pkg := range pkgs {
		if bin, ok := rescue[pkg]; ok {
			o.logf("auto-keep %s: runtime scripts reference %q", pkg, bin)
			continue
		}
		out = append(out, pkg)
	}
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

func defaultApkFileList(pkg string) ([]string, error) {
	cmd := exec.Command("apk", "info", "-L", pkg)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	var out []string
	for _, line := range strings.Split(stdout.String(), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(line, " contains:") {
			continue
		}
		out = append(out, line)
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

const (
	hardenLayerDefaults = 0
	hardenLayerCLI      = 1
	hardenLayerManifest = 2
)

type hardenDecision struct {
	layer  int
	keep   bool
	source string
}

func (o *Options) expandRel(pattern string) []string {
	pattern = normalizeHardenPath(pattern)
	if pattern == "" || pattern == "." {
		return nil
	}
	var out []string
	for _, full := range o.expand(pattern) {
		rel := filepath.ToSlash(strings.TrimPrefix(full, o.root()))
		rel = strings.TrimLeft(rel, "/")
		rel = filepath.ToSlash(filepath.Clean(rel))
		if rel == "" || rel == "." {
			continue
		}
		out = append(out, rel)
	}
	return out
}

func applyPathDecision(dec map[string]hardenDecision, layer int, keep bool, source string, rels []string) {
	for _, rel := range rels {
		if cur, ok := dec[rel]; ok {
			if cur.layer == layer {
				if keep && !cur.keep {
					dec[rel] = hardenDecision{layer: layer, keep: true, source: source}
				}
				continue
			}
			if cur.layer > layer {
				continue
			}
		}
		dec[rel] = hardenDecision{layer: layer, keep: keep, source: source}
	}
}

func applyPkgDecision(dec map[string]hardenDecision, layer int, keep bool, source string, pkgs []string) {
	for _, p := range pkgs {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if cur, ok := dec[p]; ok {
			if cur.layer == layer {
				if keep && !cur.keep {
					dec[p] = hardenDecision{layer: layer, keep: true, source: source}
				}
				continue
			}
			if cur.layer > layer {
				continue
			}
		}
		dec[p] = hardenDecision{layer: layer, keep: keep, source: source}
	}
}

func (o *Options) hasProtectedUnder(rel string, protected map[string]bool) bool {
	prefix := rel + "/"
	for p := range protected {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

func (o *Options) removeRel(rel string, protected map[string]bool) {
	rel = normalizeHardenPath(rel)
	if rel == "" || rel == "." || protected[rel] {
		return
	}
	full, err := o.resolve(rel)
	if err != nil {
		o.logf("skip %q: %v", rel, err)
		return
	}
	info, err := os.Lstat(full)
	if err != nil {
		if !os.IsNotExist(err) {
			o.logf("stat %s: %v", rel, err)
		}
		return
	}
	if !info.IsDir() || !o.hasProtectedUnder(rel, protected) {
		o.removePath(full)
		return
	}
	entries, err := os.ReadDir(full)
	if err != nil {
		o.logf("read %s: %v", rel, err)
		return
	}
	for _, e := range entries {
		o.removeRel(filepath.Join(rel, e.Name()), protected)
	}
	if left, err := os.ReadDir(full); err == nil && len(left) == 0 {
		o.removePath(full)
	}
}

func Harden(o Options) error {

	if o.LookPath == nil {
		o.LookPath = exec.LookPath
	}

	manifests, err := LoadHardenManifests(o.root(), o.Env)
	if err != nil {
		return err
	}
	keepShells := o.KeepShells
	prune := !o.NoPrune
	autoKeep := !IsDisabled(o.Env, "CONTAINER_HARDEN_AUTOKEEP")
	for _, m := range manifests {
		if m.KeepShells != nil {
			keepShells = *m.KeepShells
		}
		if m.Prune != nil {
			prune = *m.Prune
		}
		if m.AutoKeep != nil {
			autoKeep = *m.AutoKeep
		}
		o.logf("manifest %s: remove_paths=%d keep_paths=%d remove_packages=%d keep_packages=%d", m.Name, len(m.RemovePaths), len(m.KeepPaths), len(m.RemovePackages), len(m.KeepPackages))
	}

	pkgDec := map[string]hardenDecision{}
	applyPkgDecision(pkgDec, hardenLayerDefaults, false, "default", DefaultStripPkgs)
	applyPkgDecision(pkgDec, hardenLayerCLI, true, "cli", o.KeepPkgs)
	for i, m := range manifests {
		layer := hardenLayerManifest + i
		applyPkgDecision(pkgDec, layer, false, m.Name, m.RemovePackages)
		applyPkgDecision(pkgDec, layer, true, m.Name, m.KeepPackages)
	}
	var pkgs []string
	for name, d := range pkgDec {
		if !d.keep {
			pkgs = append(pkgs, name)
		}
	}
	sort.Strings(pkgs)

	if autoKeep && len(pkgs) > 0 {
		if _, err := o.LookPath("apk"); err == nil || o.ApkFileList != nil {
			pkgs = o.autoKeepRuntimePackages(pkgs, pkgDec)
		}
	}

	if len(pkgs) > 0 {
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
			pkgs = append([]string{}, pkgs...)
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

	pathDec := map[string]hardenDecision{}
	applyPath := func(layer int, keep bool, source string, patterns []string) {
		for _, p := range patterns {
			applyPathDecision(pathDec, layer, keep, source, o.expandRel(p))
		}
	}
	applyPath(hardenLayerDefaults, false, "default", DefaultStripPaths)
	applyPath(hardenLayerDefaults, false, "default", []string{"bin/sh", "bin/ash"})
	applyPath(hardenLayerCLI, false, "cli", o.ExtraRM)
	if prune {
		for _, r := range PruneRules {
			if !IsDisabled(o.Env, r.envVar) {
				continue
			}
			applyPath(hardenLayerDefaults, false, "prune:"+r.envVar, r.paths)
		}
		for _, r := range BackendPruneRules {
			sel, ok := o.Env[r.selector]
			if !ok || sel == "" || !strings.EqualFold(strings.TrimSpace(sel), r.selected) {
				continue
			}
			applyPath(hardenLayerDefaults, false, "prune:"+r.selector, r.paths)
		}
	}
	for i, m := range manifests {
		layer := hardenLayerManifest + i
		applyPath(layer, false, m.Name, m.RemovePaths)
		applyPath(layer, true, m.Name, m.KeepPaths)
	}
	if keepShells {
		for _, s := range []string{"bin/sh", "bin/ash", "bin/bash", "bin/dash", "usr/bin/sh", "usr/bin/ash", "usr/bin/bash", "usr/bin/dash"} {
			pathDec[s] = hardenDecision{layer: hardenLayerManifest + len(manifests), keep: true, source: "keep_shells"}
		}
	}
	protected := map[string]bool{}
	var removals []string
	for rel, d := range pathDec {
		if d.keep {
			protected[rel] = true
		} else {
			removals = append(removals, rel)
		}
	}
	sort.Strings(removals)
	for _, rel := range removals {
		o.removeRel(rel, protected)
	}

	if !keepShells {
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
