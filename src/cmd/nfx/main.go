// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// multicall: argv[0] or first arg selects the applet

package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/nfrastack/nfx/internal/manifest"
)

var (
	Version     = "dev"
	buildCommit = "unknown"
	BuildTime   = "unknown"
)

type applet struct {
	short  string
	tag    string
	run    func(args []string) int
	hidden bool
}

var applets = map[string]applet{}

var aliases = map[string]string{
	"ui":              "console",
	"image_changelog": "changelog",
	"image_version":   "changelog list",
	"image_build":     "info build",
}

func register(name, short, tag string, run func([]string) int) {
	applets[name] = applet{short: short, tag: tag, run: run}
}

func registerHidden(name, short, tag string, run func([]string) int) {
	applets[name] = applet{short: short, tag: tag, run: run, hidden: true}
}

var multicallBinaries = []string{"nfx", "nfx-admin"}

func isNfxEntrypoint(base string) bool {
	base = strings.TrimSuffix(base, ".exe")
	for _, n := range multicallBinaries {
		if base == n {
			return true
		}
	}
	return false
}

func resolve(argv0 string, args []string) (string, []string) {
	base := filepath.Base(argv0)
	if !isNfxEntrypoint(base) {
		name := strings.TrimSuffix(base, ".exe")
		if len(args) > 0 {
			if _, ok := applets[args[0]]; ok {
				return args[0], args[1:]
			}
		}
		if alias, ok := aliases[name]; ok {
			if i := strings.IndexByte(alias, ' '); i >= 0 {
				return alias[:i], append(strings.Fields(alias[i+1:]), args...)
			}
			name = alias
		}
		return name, args
	}
	if len(args) == 0 {
		return "", nil
	}
	name := args[0]
	switch name {
	case "--version", "-V":
		return "version", nil
	case "--help", "-h", "help":
		return "", nil
	}
	if _, ok := applets[name]; ok {
		return name, args[1:]
	}
	return name, args[1:]
}

func usage(showAll bool) {
	fmt.Fprintf(os.Stderr, `nfx - nfrastack container engine

Usage:
  nfx <applet> [args...]
  <applet> [args...]            via symlink <applet> -> nfx

Applets:
`)
	names := map[string]string{}
	for n, a := range applets {
		if strings.HasPrefix(n, "__") {
			continue
		}
		if a.hidden && !showAll {
			continue
		}
		names[n] = a.short
	}
	for n, s := range siblingApplets() {
		if _, ok := names[n]; !ok {
			names[n] = s
		}
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	for _, name := range sorted {
		fmt.Fprintf(os.Stderr, "  %-10s %s\n", name, names[name])
	}
	if omitted := omittedApplets(); len(omitted) > 0 {
		fmt.Fprintf(os.Stderr, "\nNot compiled into this binary (rebuild with -tags):\n")
		for _, name := range omitted {
			fmt.Fprintf(os.Stderr, "  %-10s -tags %s\n", name, unavailable[name])
		}
	}
	fmt.Fprintf(os.Stderr, `
Each applet has its own -h flag:  nfx init run -h
Full list:  nfx help --all

This is a multicall lbinary.
Symlink example:  ln -s $(command -v nfx) /usr/local/bin/nfx-env

Downstream helpers live in the plugin directory ($NFX_PLUGIN_DIR)
or </container/nfx/plugins>. An executable file is a compiled helper
group, a <group>/ directory holds helper executables and .nfx manifest
helpers with arguments.
`)
}

func appletNames(showAll bool) []string {
	names := make([]string, 0, len(applets))
	for n, app := range applets {
		if strings.HasPrefix(n, "__") {
			continue
		}
		if app.hidden && !showAll {
			continue
		}
		names = append(names, n)
	}
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j] < names[j-1]; j-- {
			names[j], names[j-1] = names[j-1], names[j]
		}
	}
	return names
}

func omittedApplets() []string {
	var out []string
	for name := range unavailable {
		if _, ok := applets[name]; !ok {
			out = append(out, name)
		}
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func main() {
	os.Exit(dispatch(os.Args[0], os.Args[1:]))
}

func indexDashDash(argv []string) int {
	for i, a := range argv {
		if a == "--" {
			return i
		}
	}
	return -1
}

func parseOctalMode(s, name string) (os.FileMode, error) {
	n, err := strconv.ParseUint(s, 8, 32)
	if err != nil || n > 0o7777 {
		return 0, fmt.Errorf("bad %s %q (octal up to 7777)", name, s)
	}
	return os.FileMode(n), nil
}

func pluginDir() string {
	if v := strings.TrimSpace(os.Getenv("NFX_PLUGIN_DIR")); v != "" {
		return v
	}
	return "/container/nfx/plugins"
}

func siblingPath() string {
	self, err := os.Executable()
	if err != nil {
		return ""
	}
	for _, cand := range multicallBinaries {
		p := filepath.Join(filepath.Dir(self), cand)
		if p == self || !isExecFile(p) {
			continue
		}
		return p
	}
	return ""
}

func dispatchSibling(name string, rest []string) int {
	p := siblingPath()
	if p == "" {
		return -1
	}
	probe := exec.Command(p, "__probe", name)
	if err := probe.Run(); err != nil {
		return -1
	}
	return execExternal(p, append([]string{name}, rest...))
}

func siblingApplets() map[string]string {
	out := map[string]string{}
	p := siblingPath()
	if p == "" {
		return out
	}
	cmd := exec.Command(p, "__applets")
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return out
	}
	for _, line := range strings.Split(buf.String(), "\n") {
		name, short, ok := strings.Cut(line, "\t")
		if ok && name != "" {
			if _, own := applets[name]; !own {
				out[name] = short
			}
		}
	}
	return out
}

func pluginName(name string) bool {
	return manifest.ValidPluginName(name)
}

func isRegularFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

func dispatchPlugin(dir, name string, rest []string) int {
	if !pluginName(name) {
		return -1
	}
	if p := filepath.Join(dir, name); isExecFile(p) {
		return execExternal(p, rest)
	}
	gdir := filepath.Join(dir, name)
	if st, err := os.Stat(gdir); err != nil || !st.IsDir() {
		if p, ok := findPluginAlias(dir, name); ok {
			return runPluginManifest(p, rest)
		}
		return -1
	}
	if len(rest) == 0 {
		fmt.Fprintf(os.Stderr, "nfx %s <helper> [args...]:\n", name)
		for _, h := range listGroupHelpers(gdir) {
			if h.Desc != "" {
				fmt.Fprintf(os.Stderr, "  %-12s %s\n", h.Name, h.Desc)
			} else {
				fmt.Fprintf(os.Stderr, "  %s\n", h.Name)
			}
		}
		return 2
	}
	helper := rest[0]
	if !pluginName(helper) {
		return -1
	}
	args := rest[1:]
	if p := filepath.Join(gdir, helper); isExecFile(p) {
		return execExternal(p, args)
	}
	if p := filepath.Join(gdir, helper+".nfx"); isRegularFile(p) {
		return runPluginManifest(p, args)
	}
	if p, ok := findGroupAlias(gdir, helper); ok {
		return runPluginManifest(p, args)
	}
	fmt.Fprintf(os.Stderr, "nfx %s: unknown helper %q (see: nfx %s)\n", name, helper, name)
	return 2
}

type helperEntry struct {
	Name string
	Desc string
}

func findGroupAlias(gdir, name string) (string, bool) {
	if !pluginName(name) {
		return "", false
	}
	entries, err := os.ReadDir(gdir)
	if err != nil {
		return "", false
	}
	for _, e := range entries {
		fn := e.Name()
		if e.IsDir() || !strings.HasSuffix(fn, ".nfx") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(gdir, fn))
		if err != nil {
			continue
		}
		mf, err := manifest.ParseInit(data)
		if err != nil {
			continue
		}
		for _, a := range mf.Aliases {
			if a == name {
				return filepath.Join(gdir, fn), true
			}
		}
	}
	return "", false
}

func listGroupHelpers(gdir string) []helperEntry {
	entries, err := os.ReadDir(gdir)
	if err != nil {
		return nil
	}
	var out []helperEntry
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || strings.HasPrefix(n, ".") {
			continue
		}
		if strings.HasSuffix(n, ".nfx") {
			base := strings.TrimSuffix(n, ".nfx")
			out = append(out, helperEntry{Name: base, Desc: manifestDescription(filepath.Join(gdir, n))})
			continue
		}
		if isExecFile(filepath.Join(gdir, n)) {
			out = append(out, helperEntry{Name: n})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func manifestDescription(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	f, err := manifest.ParseInit(data)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(f.Description)
}

func findPluginAlias(dir, name string) (string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	var groups []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			groups = append(groups, e.Name())
		}
	}
	sort.Strings(groups)
	for _, g := range groups {
		gdir := filepath.Join(dir, g)
		files, err := os.ReadDir(gdir)
		if err != nil {
			continue
		}
		for _, f := range files {
			fn := f.Name()
			if f.IsDir() || !strings.HasSuffix(fn, ".nfx") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(gdir, fn))
			if err != nil {
				continue
			}
			mf, err := manifest.ParseInit(data)
			if err != nil {
				continue
			}
			base := strings.TrimSuffix(fn, ".nfx")
			if base == name {
				return filepath.Join(gdir, fn), true
			}
			for _, a := range mf.Aliases {
				if a == name {
					return filepath.Join(gdir, fn), true
				}
			}
		}
	}
	return "", false
}

func runPluginManifest(path string, args []string) int {
	explicit := map[string]bool{}
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok {
			explicit[k] = true
		}
	}
	preloadBuildEnv(explicit)
	loadBootDefaults()
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	env["ARGC"] = strconv.Itoa(len(args))
	for i, a := range args {
		env[fmt.Sprintf("ARG%d", i+1)] = a
	}
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "nfx: %v\n", err)
		return 1
	}
	mf, err := manifest.ParseInit(data)
	if err != nil {
		fmt.Fprintf(os.Stderr, "nfx: %s: %v\n", path, err)
		return 1
	}
	if err := manifest.ValidateInit(mf); err != nil {
		fmt.Fprintf(os.Stderr, "nfx: %s: %v\n", path, err)
		return 99
	}
	if err := manifest.CheckFields(mf); err != nil {
		fmt.Fprintf(os.Stderr, "nfx: %s: %v\n", path, err)
		return 99
	}
	if _, err := manifest.RunInitFile(path, manifest.InitOptions{Env: env, Out: os.Stdout}); err != nil {
		fmt.Fprintf(os.Stderr, "nfx: %v\n", err)
		return 1
	}
	linkPluginCommands(mf)
	return 0
}

func linkPluginCommands(mf *manifest.InitFile) {
	if len(mf.Link) == 0 {
		return
	}
	binDir := strings.TrimSpace(os.Getenv("NFX_BIN_DIR"))
	if binDir == "" {
		binDir = "/usr/local/bin"
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "nfx: warning: cannot locate nfx binary for link: %v\n", err)
		return
	}
	for _, name := range mf.Link {
		dst := filepath.Join(binDir, name)
		if fi, err := os.Lstat(dst); err == nil {
			if fi.Mode()&os.ModeSymlink == 0 {
				fmt.Fprintf(os.Stderr, "nfx: warning: not linking %s: non-symlink file exists\n", dst)
				continue
			}
			if target, err := os.Readlink(dst); err == nil && target == self {
				continue
			}
			os.Remove(dst)
		}
		if err := os.Symlink(self, dst); err != nil {
			fmt.Fprintf(os.Stderr, "nfx: warning: cannot link %s: %v\n", dst, err)
		}
	}
}

func execExternal(path string, args []string) int {
	cmd := exec.Command(path, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "nfx: external helper %q: %v\n", path, err)
		return 127
	}
	return 0
}

func expandArgFiles(args []string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if strings.HasPrefix(a, "@@") {
			out = append(out, a[1:])
			continue
		}
		if !strings.HasPrefix(a, "@") || len(a) < 2 {
			out = append(out, a)
			continue
		}
		data, err := os.ReadFile(a[1:])
		if err != nil {
			fmt.Fprintf(os.Stderr, "nfx: argument file %s: %v\n", a[1:], err)
			continue
		}
		for _, ln := range strings.Split(string(data), "\n") {
			ln = strings.TrimSpace(ln)
			if ln == "" || strings.HasPrefix(ln, "#") {
				continue
			}
			if ln == `""` {
				out = append(out, "")
				continue
			}
			out = append(out, ln)
		}
	}
	return out
}

func dispatch(argv0 string, args []string) int {
	args = expandArgFiles(args)
	name, rest := resolve(argv0, args)
	if name == "" {
		showAll := false
		for _, a := range args {
			if a == "--all" || a == "-a" {
				showAll = true
				break
			}
		}
		usage(showAll)
		return 2
	}
	if app, ok := applets[name]; ok {
		return app.run(rest)
	}
	if code := dispatchSibling(name, rest); code >= 0 {
		return code
	}
	if tag, ok := unavailable[name]; ok {
		fmt.Fprintf(os.Stderr, "nfx: applet %q not compiled in (rebuild with -tags %s)\n\n", name, tag)
		usage(false)
		return 2
	}
	if code := dispatchPlugin(pluginDir(), name, rest); code >= 0 {
		return code
	}
	fmt.Fprintf(os.Stderr, "nfx: unknown applet %q\n\n", name)
	usage(false)
	return 2
}
