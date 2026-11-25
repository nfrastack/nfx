// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// redacted support bundles: nfx support bundle

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nfrastack/nfx/internal/license"
	"github.com/nfrastack/nfx/internal/manifest"
	"github.com/nfrastack/nfx/internal/overrides"
	"github.com/nfrastack/nfx/internal/schedule"
	"github.com/nfrastack/nfx/internal/supervise"
	"github.com/nfrastack/nfx/internal/support"
)

func init() {
	register("support", "support bundle: bundle (redacted config/state/logs)", "", runSupport)
}

func supportEnvOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func runSupport(args []string) int {
	if len(args) == 0 || args[0] != "bundle" {
		fmt.Fprintln(os.Stderr, "support: bundle [--out PATH] [--no-logs]")
		return 2
	}
	return runSupportBundle(args[1:])
}

type containerInfo struct {
	Hostname      string
	ContainerName string
	Image         string
	RepoURL       string
	Version       string
	GitSHA        string
	Distro        string
	Variant       string
	Arch          string
	Timezone      string
	ModeRow       string
	Uptime        string
	EnableFlags   [][2]string
	LicenseLine   string
	ConsoleOn     bool
	NFXVersion    string
}

func currentTimezone() string {
	if raw, err := os.ReadFile(sysPath("/etc/timezone")); err == nil {
		if z := strings.TrimSpace(string(raw)); z != "" {
			return z
		}
	}
	if link, err := os.Readlink(sysPath("/etc/localtime")); err == nil {
		const prefix = "/usr/share/zoneinfo/"
		if i := strings.Index(link, prefix); i >= 0 {
			return strings.TrimPrefix(link[i:], prefix)
		}
		if !filepath.IsAbs(link) {
			if abs, err := filepath.Abs(filepath.Join(sysPath("/etc"), link)); err == nil {
				if i := strings.Index(abs, prefix); i >= 0 {
					return strings.TrimPrefix(abs[i:], prefix)
				}
			}
		}
	}
	if tz := strings.TrimSpace(os.Getenv("TZ")); tz != "" {
		return strings.TrimPrefix(tz, ":")
	}
	if loc := time.Local.String(); loc != "" && loc != "Local" {
		return loc
	}
	return "unknown"
}

func enableFlags() [][2]string {
	var out [][2]string
	for _, kv := range os.Environ() {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if strings.HasPrefix(k, "CONTAINER_ENABLE_") || k == "CONTAINER_ENABLE_HARDEN" || strings.HasPrefix(k, "NFX_ENABLE_") {
			out = append(out, [2]string{k, v})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out
}

func uptimeString() string {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return ""
	}
	f := strings.Fields(string(data))
	if len(f) == 0 {
		return ""
	}
	sec, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return ""
	}
	d := time.Duration(sec) * time.Second
	return d.Truncate(time.Second).String()
}

func collectContainerInfo() containerInfo {
	host, _ := os.Hostname()
	image := strings.TrimSpace(os.Getenv("IMAGE_NAME"))
	flags := enableFlags()
	// also surface known enables that defaults may set via build env
	seen := map[string]bool{}
	for _, p := range flags {
		seen[p[0]] = true
	}
	return containerInfo{
		Hostname:      host,
		ContainerName: supportEnvOr("CONTAINER_NAME", host),
		Image:         image,
		RepoURL:       strings.TrimSpace(os.Getenv("IMAGE_REPO_URL")),
		Version:       bootImageVersion(image, os.Getenv("IMAGE_REPO_URL")),
		GitSHA:        bootImageGitSHA(image, os.Getenv("IMAGE_REPO_URL")),
		Distro:        infoDistro(),
		Variant:       infoVariant(),
		Arch:          infoArch(false),
		Timezone:      currentTimezone(),
		ModeRow:       bootstrapModeRow(),
		Uptime:        uptimeString(),
		EnableFlags:   flags,
		LicenseLine:   licenseStatus(),
		ConsoleOn:     consoleEnabled(),
		NFXVersion:    fmt.Sprintf("nfx %s (%s, %s)", Version, buildCommit, BuildTime),
	}
}

func (ci containerInfo) lines() []string {
	var out []string
	add := func(k, v string) {
		if v == "" {
			v = "(unset)"
		}
		out = append(out, fmt.Sprintf("%-22s %s", k+":", v))
	}
	add("Hostname", ci.Hostname)
	add("CONTAINER_NAME", ci.ContainerName)
	add("Timezone", ci.Timezone)
	add("Local time", time.Now().Format("2006-01-02 15:04:05 MST"))
	add("Uptime", ci.Uptime)
	add("Image", ci.Image)
	add("Repository", ci.RepoURL)
	add("Image version", ci.Version)
	add("Image git", ci.GitSHA)
	add("Distro", ci.Distro)
	add("Variant", ci.Variant)
	add("Arch", ci.Arch)
	add("nfx", ci.NFXVersion)
	add("Mode", ci.ModeRow)
	add("License", ci.LicenseLine)
	console := "disabled"
	if ci.ConsoleOn {
		console = "enabled"
	}
	add("Console", console+" (CONTAINER_ENABLE_CONSOLE)")
	out = append(out, "")
	out = append(out, "CONTAINER_ENABLE_* / NFX_ENABLE_*:")
	if len(ci.EnableFlags) == 0 {
		out = append(out, "  (none set)")
	}
	for _, p := range ci.EnableFlags {
		out = append(out, fmt.Sprintf("  %-44s %s", p[0], p[1]))
	}
	return out
}

func resolvedServiceLogs() map[string]string {
	out := map[string]string{}
	svcs, err := supervise.Discover(autoServicesDir())
	if err != nil {
		return out
	}
	base := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			base[k] = v
		}
	}
	for _, svc := range svcs {
		if svc.ManifestPath == "" {
			continue
		}
		data, err := os.ReadFile(svc.ManifestPath)
		if err != nil {
			continue
		}
		f, err := manifest.Parse(data)
		if err != nil {
			continue
		}
		merged := overrides.Apply(base, overrides.LoadGlobal(), overrides.LoadService(svc.ID))
		r, err := manifest.Resolve(f, merged)
		if err != nil {
			continue
		}
		if lt, ok := overrides.LogType(svc.ID); ok && r.Log.Path != "" {
			r.Log.Type = lt
		}
		out[svc.ID] = r.Log.Path
	}
	return out
}

func consoleLogPath() string {
	dir := strings.TrimSpace(os.Getenv("CONTAINER_LOG_FILE_PATH"))
	name := strings.TrimSpace(os.Getenv("CONTAINER_LOG_FILE_NAME"))
	if dir == "" {
		dir = manifest.LogDir() + "/container"
	}
	if name == "" {
		name = "container.log"
	}
	return filepath.Join(dir, name)
}

func buildSupportItems(noLogs bool) []support.Item {
	ci := collectContainerInfo()
	var items []support.Item

	items = append(items, support.Item{Name: "details/info.txt", Content: strings.Join(ci.lines(), "\n") + "\n"})

	// license: status only, no identity material
	ent, _ := license.LoadEntitlements()
	var granted []string
	for _, f := range license.Features() {
		if ent.Allows(f.ID) {
			granted = append(granted, string(f.ID))
		}
	}
	lic := fmt.Sprintf("status: %s\nadvanced: %v\nfeatures granted: %s\n", licenseStatus(), ent.Advanced, strings.Join(granted, ", "))
	items = append(items, support.Item{Name: "details/license.txt", Content: lic})

	// env names+values (redactor scrubs secret values)
	var envLines []string
	for _, kv := range sortedEnv() {
		envLines = append(envLines, kv)
	}
	items = append(items, support.Item{Name: "details/env.txt", Content: strings.Join(envLines, "\n") + "\n"})

	// build metadata
	if p := findChangelog(ci.Image, ci.RepoURL); p != "" {
		dir := filepath.Dir(p)
		flat := strings.ReplaceAll(ci.Image, "/", "_")
		_ = flat
		for _, name := range []string{"build.log", "build-rules"} {
			if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
				items = append(items, support.Item{Name: "details/" + name, Path: filepath.Join(dir, name)})
			}
		}
		if head, err := os.ReadFile(p); err == nil {
			s := string(head)
			if len(s) > 4096 {
				s = s[:4096]
			}
			items = append(items, support.Item{Name: "details/CHANGELOG.md", Content: s})
		}
	}

	// config: service manifests + init listing
	svcs, _ := supervise.Discover(autoServicesDir())
	for _, svc := range svcs {
		if svc.ManifestPath != "" {
			items = append(items, support.Item{Name: "config/services/" + svc.ID + ".nfx", Path: svc.ManifestPath})
		}
	}
	var initLines []string
	for _, dir := range []string{baseInitDirDefault, siteInitDirDefault} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			initLines = append(initLines, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(initLines)
	items = append(items, support.Item{Name: "config/init-stages.txt", Content: strings.Join(initLines, "\n") + "\n"})

	// schedule job files
	schedDir := supportSchedDir()
	if entries, err := os.ReadDir(schedDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			items = append(items, support.Item{Name: "config/schedule/" + e.Name(), Path: filepath.Join(schedDir, e.Name())})
		}
	}

	// active overrides (names + redacted values)
	var ovLines []string
	for k, v := range overrides.LoadGlobal() {
		ovLines = append(ovLines, fmt.Sprintf("global %s=%s", k, v))
	}
	if svcs != nil {
		for _, svc := range svcs {
			for k, v := range overrides.LoadService(svc.ID) {
				ovLines = append(ovLines, fmt.Sprintf("service %s %s=%s", svc.ID, k, v))
			}
			if lt, ok := overrides.LogType(svc.ID); ok {
				ovLines = append(ovLines, fmt.Sprintf("service %s log-type=%s", svc.ID, lt))
			}
		}
	}
	sort.Strings(ovLines)
	if len(ovLines) > 0 {
		items = append(items, support.Item{Name: "config/overrides.txt", Content: strings.Join(ovLines, "\n") + "\n"})
	}

	// state: init stage first lines, outcomes
	var stateLines []string
	if entries, err := os.ReadDir(manifest.InitStateDir()); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			stateLines = append(stateLines, fmt.Sprintf("%s: %s", e.Name(), firstLine(filepath.Join(manifest.InitStateDir(), e.Name()))))
		}
	}
	sort.Strings(stateLines)
	items = append(items, support.Item{Name: "state/init.txt", Content: strings.Join(stateLines, "\n") + "\n"})
	if out, err := schedule.LoadState("/container/state/supervise"); err == nil {
		var b strings.Builder
		for _, id := range sortedKeys(out) {
			o := out[id]
			fmt.Fprintf(&b, "%s|%s|%d|%d|%d\n", id, o.LastRun.Format(time.RFC3339), o.LastExit, o.Runs, o.LastMS)
		}
		items = append(items, support.Item{Name: "state/supervise.txt", Content: b.String()})
	}
	if out, err := schedule.LoadState(schedule.DefaultStateDir); err == nil && len(out) > 0 {
		var b strings.Builder
		for _, id := range sortedKeys(out) {
			o := out[id]
			fmt.Fprintf(&b, "%s|%s|%d|%d|%d\n", id, o.LastRun.Format(time.RFC3339), o.LastExit, o.Runs, o.LastMS)
		}
		items = append(items, support.Item{Name: "state/schedule.txt", Content: b.String()})
	}

	if !noLogs {
		if tail, ok := support.Tail(consoleLogPath(), support.MaxFileBytes); ok {
			items = append(items, support.Item{Name: "logs/container.log", Content: tail})
		}
		for id, p := range resolvedServiceLogs() {
			if p == "" {
				continue
			}
			if tail, ok := support.Tail(p, support.MaxFileBytes); ok {
				items = append(items, support.Item{Name: "logs/" + filepath.Base(p), Content: tail})
				_ = id
			}
		}
	}
	return items
}

func supportSchedDir() string {
	if v := strings.TrimSpace(os.Getenv("CONTAINER_SCHEDULING_LOCATION")); v != "" {
		return v
	}
	return schedule.DefaultDir
}

func sortedKeys(m map[string]*schedule.Outcome) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func runSupportBundle(args []string) int {
	fs := flag.NewFlagSet("support bundle", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	out := fs.String("out", "", "output .tar.zst path (default /tmp/nfx-support-<host>-<ts>.tar.zst)")
	noLogs := fs.Bool("no-logs", false, "omit log tails")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "support bundle: unexpected arguments")
		return 2
	}
	return writeSupportBundle(*out, *noLogs)
}

func writeSupportBundle(outPath string, noLogs bool) int {
	host, _ := os.Hostname()
	ci := collectContainerInfo()
	if outPath == "" {
		outPath = support.DefaultOutPath(host, time.Now())
	}
	meta := support.Meta{
		Created: time.Now(), Hostname: host, NfxVersion: ci.NFXVersion,
		Image: ci.Image, Distro: ci.Distro, Variant: ci.Variant, Arch: ci.Arch,
		Mode: ci.ModeRow,
	}
	items := buildSupportItems(noLogs)
	entries, red, err := support.WriteBundle(outPath, meta, items)
	if err != nil {
		fmt.Fprintf(os.Stderr, "support bundle: %v\n", err)
		return 1
	}
	st, _ := os.Stat(outPath)
	size := int64(0)
	if st != nil {
		size = st.Size()
	}
	fmt.Printf("support bundle: %s (%d bytes, %d files)\n", outPath, size, len(entries))
	redTotal := 0
	for _, v := range red.Counts {
		redTotal += v
	}
	fmt.Printf("redactions: %d (secrets, emails, IPs and tokens scrubbed)\n", redTotal)
	fmt.Println("Attach it to a GitHub issue for this image, or send it privately to the maintainer. Please review bundle.json first.")
	return 0
}
