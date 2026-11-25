// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !nfx_runtime

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type sbomPackage struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Manager string `json:"manager"`
	Arch    string `json:"arch,omitempty"`
}

type sbomBuilt struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Source  string `json:"source,omitempty"`
	Commit  string `json:"commit,omitempty"`
}

type sbomInfo struct {
	Generated string            `json:"generated"`
	Image     string            `json:"image,omitempty"`
	Parent    string            `json:"parent,omitempty"`
	DistroID  string            `json:"distro_id,omitempty"`
	DistroVer string            `json:"distro_version,omitempty"`
	Arch      string            `json:"arch,omitempty"`
	Packages  []sbomPackage     `json:"packages"`
	Python    *sbomPython       `json:"python,omitempty"`
	Node      *sbomNode         `json:"node,omitempty"`
	Perl      *sbomPerl         `json:"perl,omitempty"`
	PECL      []sbomPackage     `json:"pecl,omitempty"`
	Binaries  map[string]string `json:"binaries,omitempty"`
	BuildDeps []sbomPackage     `json:"build_deps,omitempty"`
	Built     []sbomBuilt       `json:"built,omitempty"`
	GoModules []sbomPackage     `json:"gomodules,omitempty"`
}

type sbomPython struct {
	Interpreter string        `json:"interpreter,omitempty"`
	Packages    []sbomPackage `json:"packages,omitempty"`
}

type sbomNode struct {
	Runtime  string        `json:"runtime,omitempty"`
	Packages []sbomPackage `json:"packages,omitempty"`
}

type sbomPerl struct {
	Interpreter string        `json:"interpreter,omitempty"`
	Packages    []sbomPackage `json:"packages,omitempty"`
}

func runSBOM(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "sbom: snapshot|list|diff|find")
		return 2
	}
	switch args[0] {
	case "snapshot":
		return runSBOMSnapshot(args[1:])
	case "list":
		return runSBOMList(args[1:])
	case "diff":
		return runSBOMDiff(args[1:])
	case "find":
		return runSBOMFind(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "sbom: unknown subcommand %q\n", args[0])
		return 2
	}
}

func sbomRun(timeout time.Duration, name string, arg ...string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, arg...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &bytes.Buffer{}
	if err := cmd.Run(); err != nil {
		return "", false
	}
	return strings.TrimSpace(out.String()), true
}

func sbomArch() string {
	if out, ok := sbomRun(5*time.Second, "uname", "-m"); ok && out != "" {
		return out
	}
	return ""
}

func sbomDefaultPath(name string) string {
	if img := strings.TrimSpace(os.Getenv("IMAGE_NAME")); img != "" {
		flat := strings.ReplaceAll(img, "/", "_")
		if p := "/container/build/" + flat + "/" + name; fileExists(p) {
			return p
		}
	}
	return "/usr/src/container/" + name
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func sbomOSRelease() (id, ver string) {
	b, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return "", ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "ID=") {
			id = strings.Trim(strings.TrimPrefix(line, "ID="), "\"'")
		}
		if strings.HasPrefix(line, "VERSION_ID=") {
			ver = strings.Trim(strings.TrimPrefix(line, "VERSION_ID="), "\"'")
		}
	}
	return id, ver
}

func sbomAPK(arch string) []sbomPackage {
	out, ok := sbomRun(30*time.Second, "apk", "info", "-v", "--no-network")
	if !ok {
		return nil
	}
	var pkgs []sbomPackage
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "WARNING") {
			continue
		}
		dash := strings.LastIndex(line, "-r")
		if dash < 0 {
			continue
		}
		rest := line[:dash]
		vDash := strings.LastIndex(rest, "-")
		if vDash < 0 {
			continue
		}
		name := line[:vDash]
		version := line[vDash+1:]
		pkgs = append(pkgs, sbomPackage{Name: name, Version: version, Manager: "apk", Arch: arch})
	}
	sort.Slice(pkgs, func(i, j int) bool { return pkgs[i].Name < pkgs[j].Name })
	return pkgs
}

func sbomAPT() []sbomPackage {
	out, ok := sbomRun(30*time.Second, "dpkg-query", "-W", "-f=${Package}\t${Version}\t${Architecture}\n")
	if !ok {
		return nil
	}
	var pkgs []sbomPackage
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 || f[0] == "" {
			continue
		}
		pkgs = append(pkgs, sbomPackage{Name: f[0], Version: f[1], Manager: "apt", Arch: f[2]})
	}
	sort.Slice(pkgs, func(i, j int) bool { return pkgs[i].Name < pkgs[j].Name })
	return pkgs
}

func sbomPip() *sbomPython {
	interp, _ := sbomRun(10*time.Second, "python3", "--version")
	if interp == "" {
		if interp2, ok := sbomRun(10*time.Second, "python", "--version"); ok {
			interp = interp2
		} else {
			return nil
		}
	}
	py := &sbomPython{Interpreter: strings.TrimPrefix(interp, "Python ")}
	out, ok := sbomRun(30*time.Second, "python3", "-m", "pip", "list", "--format=json")
	if !ok {
		out, ok = sbomRun(30*time.Second, "pip3", "list", "--format=json")
	}
	if ok {
		var items []struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		}
		if json.Unmarshal([]byte(out), &items) == nil {
			for _, it := range items {
				py.Packages = append(py.Packages, sbomPackage{Name: it.Name, Version: it.Version, Manager: "pip"})
			}
			sort.Slice(py.Packages, func(i, j int) bool { return py.Packages[i].Name < py.Packages[j].Name })
		}
	}
	if out, ok := sbomRun(30*time.Second, "uv", "pip", "list", "--format=json"); ok && out != "" {
		var items []struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		}
		if json.Unmarshal([]byte(out), &items) == nil {
			for _, it := range items {
				py.Packages = append(py.Packages, sbomPackage{Name: it.Name, Version: it.Version, Manager: "uv"})
			}
		}
	}
	return py
}

func sbomNPM() *sbomNode {
	nodeV, ok := sbomRun(10*time.Second, "node", "--version")
	if !ok {
		return nil
	}
	n := &sbomNode{Runtime: nodeV}
	out, ok := sbomRun(30*time.Second, "npm", "ls", "-g", "--depth=0", "--json")
	if !ok {
		return n
	}
	var data struct {
		Dependencies map[string]struct {
			Version string `json:"version"`
		} `json:"dependencies"`
	}
	if json.Unmarshal([]byte(out), &data) == nil {
		for name, d := range data.Dependencies {
			n.Packages = append(n.Packages, sbomPackage{Name: name, Version: d.Version, Manager: "npm"})
		}
		sort.Slice(n.Packages, func(i, j int) bool { return n.Packages[i].Name < n.Packages[j].Name })
	}
	return n
}

func sbomCPAN() *sbomPerl {
	ver, ok := sbomRun(10*time.Second, "perl", "-v")
	if !ok {
		return nil
	}
	p := &sbomPerl{}
	for _, line := range strings.Split(ver, "\n") {
		if strings.Contains(line, "v5.") {
			p.Interpreter = strings.TrimSpace(line)
			break
		}
	}
	if p.Interpreter == "" {
		p.Interpreter = "perl present"
	}
	out, ok := sbomRun(20*time.Second, "perl", "-MExtUtils::Installed", "-e",
		`my $i = ExtUtils::Installed->new(); print "$_ ".$i->version($_)."\n" for $i->modules();`)
	if !ok || out == "" {
		return p
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		p.Packages = append(p.Packages, sbomPackage{Name: f[0], Version: f[1], Manager: "cpan"})
	}
	sort.Slice(p.Packages, func(i, j int) bool { return p.Packages[i].Name < p.Packages[j].Name })
	return p
}

func sbomPECL() []sbomPackage {
	out, ok := sbomRun(30*time.Second, "pecl", "list")
	if !ok {
		return nil
	}
	var pkgs []sbomPackage
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] == "Package" || strings.HasPrefix(f[0], "(") {
			continue
		}
		pkgs = append(pkgs, sbomPackage{Name: strings.ToLower(f[0]), Version: f[1], Manager: "pecl"})
	}
	sort.Slice(pkgs, func(i, j int) bool { return pkgs[i].Name < pkgs[j].Name })
	return pkgs
}

func sbomBinaries() map[string]string {
	out := map[string]string{}
	probes := map[string][]string{
		"php":      {"php", "-r", "echo PHP_VERSION;"},
		"php-fpm":  {"php-fpm", "-v"},
		"composer": {"composer", "--version"},
		"nginx":    {"nginx", "-v"},
		"python3":  {"python3", "--version"},
		"node":     {"node", "--version"},
		"perl":     {"perl", "-v"},
		"go":       {"go", "version"},
	}
	for name, argv := range probes {
		if _, err := exec.LookPath(argv[0]); err != nil {
			continue
		}
		if s, ok := sbomRun(10*time.Second, argv[0], argv[1:]...); ok && s != "" {
			first := strings.SplitN(s, "\n", 2)[0]
			if len(first) > 160 {
				first = first[:160]
			}
			out[name] = strings.TrimSpace(first)
		}
	}
	return out
}

func sbomBuiltAll() []sbomBuilt {
	var out []sbomBuilt
	if Version != "" && Version != "dev" {
		out = append(out, sbomBuilt{Name: "nfx", Version: Version, Source: "github.com/nfrastack/nfx", Commit: buildCommit})
	} else if Version != "" {
		out = append(out, sbomBuilt{Name: "nfx", Version: Version, Source: "github.com/nfrastack/nfx"})
	}
	paths, _ := filepath.Glob("/container/build/*/build.log")
	sort.Strings(paths)
	var entries []sbomBuildEntry
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		entries = append(entries, sbomBuiltFromLog(string(data))...)
	}
	return append(out, sbomBuiltMerge(entries)...)
}

type sbomBuildEntry struct {
	Built  sbomBuilt
	Remove bool
}

func sbomBuiltFromLog(data string) []sbomBuildEntry {
	var out []sbomBuildEntry
	for _, line := range strings.Split(data, "\n") {
		parts := strings.Split(line, "|")
		if len(parts) < 2 {
			continue
		}
		op := strings.TrimSpace(parts[1])
		if rest, ok := strings.CutPrefix(op, "ADD:"); ok {
			f := strings.Fields(strings.TrimSpace(rest))
			if len(f) == 0 {
				continue
			}
			b := sbomBuilt{Name: f[0]}
			if len(f) > 1 {
				b.Version = f[1]
			}
			if len(parts) >= 3 {
				b.Source = strings.TrimSpace(strings.Join(parts[2:], "|"))
			}
			out = append(out, sbomBuildEntry{Built: b})
		} else if rest, ok := strings.CutPrefix(op, "REMOVE:"); ok {
			if f := strings.Fields(strings.TrimSpace(rest)); len(f) > 0 {
				out = append(out, sbomBuildEntry{Built: sbomBuilt{Name: f[0]}, Remove: true})
			}
		}
	}
	return out
}

func sbomGoModules() []sbomPackage {
	var out []sbomPackage
	seen := map[string]bool{}
	paths, _ := filepath.Glob("/container/build/go.sum.d/*.sum")
	sort.Strings(paths)
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, b := range sbomGoSumParse(string(data)) {
			if seen[b.Name] {
				continue
			}
			seen[b.Name] = true
			out = append(out, b)
		}
	}
	return out
}

func sbomGoSumParse(data string) []sbomPackage {
	var out []sbomPackage
	seen := map[string]bool{}
	for _, line := range strings.Split(data, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || strings.HasSuffix(f[1], "/go.mod") {
			continue
		}
		if seen[f[0]] {
			continue
		}
		seen[f[0]] = true
		out = append(out, sbomPackage{Name: f[0], Version: f[1], Manager: "gomod"})
	}
	return out
}

func sbomBuiltMerge(entries []sbomBuildEntry) []sbomBuilt {
	vals := map[string]sbomBuilt{}
	seen := map[string]bool{}
	var order []string
	for _, b := range entries {
		if b.Remove {
			delete(vals, b.Built.Name)
			continue
		}
		if !seen[b.Built.Name] {
			seen[b.Built.Name] = true
			order = append(order, b.Built.Name)
		}
		vals[b.Built.Name] = b.Built
	}
	var out []sbomBuilt
	for _, n := range order {
		if v, ok := vals[n]; ok {
			out = append(out, v)
		}
	}
	return out
}

func isBuildDep(name string) bool {
	n := strings.ToLower(name)
	for _, suf := range []string{"-dev", "-static", "-headers"} {
		if strings.HasSuffix(n, suf) {
			return true
		}
	}
	switch n {
	case "build-base", "build-essential", "autoconf", "automake", "bison", "re2c",
		"pkgconf", "pkg-config", "dpkg-dev", "file", "linux-headers", "patch", "perl",
		"gcc", "g++", "libc-dev", "musl-dev", "make", "cmake", "git":
		return true
	}
	if strings.HasPrefix(n, ".") && strings.Contains(n, "build") {
		return true
	}
	return false
}

func runSBOMSnapshot(args []string) int {
	fs := flag.NewFlagSet("sbom snapshot", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	output := fs.String("output", sbomDefaultPath("sbom.json"), "write snapshot here")
	includeBuild := fs.Bool("include-build-deps", false, "also record buildtime packages in build_deps section")
	image := fs.String("image", os.Getenv("IMAGE_NAME"), "image name recorded in snapshot")
	collectors := fs.String("collectors", "apk,apt,pecl,composer,binaries", "comma separated collectors to run (apk,apt,pip,uv,npm,cpan,pecl,composer,binaries)")
	withAll := fs.Bool("with-all", false, "enable all collectors including slow ecosystem scans (pip,uv,npm,cpan)")
	parent := fs.String("parent", "", "parent image name (default: read from existing snapshot being replaced)")
	preservePrev := fs.String("preserve-previous", "", "copy any existing output here first")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	arch := sbomArch()
	id, ver := sbomOSRelease()
	enabled := map[string]bool{}
	if *withAll {
		for _, c := range []string{"apk", "apt", "pip", "uv", "npm", "cpan", "pecl", "composer", "binaries"} {
			enabled[c] = true
		}
	} else {
		for _, c := range strings.Split(*collectors, ",") {
			enabled[strings.TrimSpace(strings.ToLower(c))] = true
		}
	}
	enabled["uv"] = enabled["uv"] || enabled["pip"]
	info := &sbomInfo{Generated: time.Now().UTC().Format(time.RFC3339), Image: *image, DistroID: id, DistroVer: ver, Arch: arch}
	if *parent != "" {
		info.Parent = *parent
	} else if *output != "-" {
		if prev, err := loadSBOM(*output); err == nil && prev.Image != "" && prev.Image != *image {
			info.Parent = prev.Image
		}
	}
	if *preservePrev != "" && *output != "-" && *preservePrev != *output {
		if prev, err := os.ReadFile(*output); err == nil {
			if dir := filepath.Dir(*preservePrev); dir != "" && dir != "." {
				if err := os.MkdirAll(dir, 0755); err != nil {
					fmt.Fprintf(os.Stderr, "sbom: %v\n", err)
					return 1
				}
			}
			if err := os.WriteFile(*preservePrev, prev, 0644); err != nil {
				fmt.Fprintf(os.Stderr, "sbom: %v\n", err)
				return 1
			}
		}
	}
	var pkgs []sbomPackage
	if enabled["apk"] {
		pkgs = append(pkgs, sbomAPK(arch)...)
	}
	if enabled["apt"] {
		pkgs = append(pkgs, sbomAPT()...)
	}
	if *includeBuild {
		var run, build []sbomPackage
		for _, p := range pkgs {
			if isBuildDep(p.Name) {
				build = append(build, p)
			} else {
				run = append(run, p)
			}
		}
		info.Packages = run
		info.BuildDeps = build
	} else {
		info.Packages = pkgs
	}
	if enabled["pip"] || enabled["uv"] {
		info.Python = sbomPip()
	}
	if enabled["npm"] {
		info.Node = sbomNPM()
	}
	if enabled["cpan"] {
		info.Perl = sbomCPAN()
	}
	if enabled["pecl"] {
		info.PECL = sbomPECL()
	}
	if enabled["binaries"] || enabled["composer"] {
		info.Binaries = sbomBinaries()
	}
	info.Built = sbomBuiltAll()
	info.GoModules = sbomGoModules()
	b, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "sbom: %v\n", err)
		return 1
	}
	if *output == "-" {
		fmt.Println(string(b))
		return 0
	}
	if dir := filepath.Dir(*output); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			fmt.Fprintf(os.Stderr, "sbom: %v\n", err)
			return 1
		}
	}
	if err := os.WriteFile(*output, append(b, '\n'), 0644); err != nil {
		fmt.Fprintf(os.Stderr, "sbom: %v\n", err)
		return 1
	}
	fmt.Printf("sbom: %d runtime packages -> %s\n", len(info.Packages), *output)
	return 0
}

func loadSBOM(path string) (*sbomInfo, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var info sbomInfo
	if err := json.Unmarshal(b, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

func runSBOMList(args []string) int {
	fs := flag.NewFlagSet("sbom list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	path := fs.String("sbom", sbomDefaultPath("sbom.json"), "snapshot to read (or an image name)")
	showAll := fs.Bool("all", false, "list every local snapshot instead of one")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *showAll {
		return runSBOMListAll()
	}
	target := *path
	if fs.NArg() > 0 {
		target = fs.Arg(0)
	}
	resolved, err := sbomResolve(target)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sbom: %v\n", err)
		return 1
	}
	info, err := loadSBOM(resolved)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sbom: %v\n", err)
		return 1
	}
	sbomPrint(info)
	return 0
}

func sbomResolve(target string) (string, error) {
	if target == "" {
		return "", fmt.Errorf("no snapshot path or image name given")
	}
	if st, err := os.Stat(target); err == nil && !st.IsDir() {
		return target, nil
	}
	flat := strings.ReplaceAll(strings.Trim(target, "/"), "/", "_")
	if flat == "" || strings.Contains(flat, "..") {
		return "", fmt.Errorf("no such snapshot: %s", target)
	}
	cand := "/container/build/" + flat + "/sbom.json"
	if st, err := os.Stat(cand); err == nil && !st.IsDir() {
		return cand, nil
	}
	return "", fmt.Errorf("no such snapshot: %s (tried %s)", target, cand)
}

func sbomAllSnapshots() []string {
	seen := map[string]bool{}
	var out []string
	for _, pat := range []string{"/container/build/*/sbom.json", "/container/build/*/sbom-build.json"} {
		paths, _ := filepath.Glob(pat)
		sort.Strings(paths)
		for _, p := range paths {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

func runSBOMListAll() int {
	paths := sbomAllSnapshots()
	if len(paths) == 0 {
		fmt.Println("no local snapshots (looked under /container/build/*/sbom{,-build}.json)")
		return 0
	}
	for _, p := range paths {
		info, err := loadSBOM(p)
		if err != nil {
			fmt.Printf("%s: unreadable: %v\n", p, err)
			continue
		}
		n := len(info.Packages) + len(info.BuildDeps) + len(info.Built) + len(info.GoModules)
		fmt.Printf("%s: image %s generated %s (%d entries)\n", p, info.Image, info.Generated, n)
	}
	return 0
}

func sbomPrint(info *sbomInfo) {
	fmt.Printf("image: %s (%s %s %s) generated %s\n", info.Image, info.DistroID, info.DistroVer, info.Arch, info.Generated)
	fmt.Printf("packages: %d runtime", len(info.Packages))
	if len(info.BuildDeps) > 0 {
		fmt.Printf(" + %d build", len(info.BuildDeps))
	}
	if len(info.Built) > 0 {
		fmt.Printf(" + %d built", len(info.Built))
	}
	if len(info.GoModules) > 0 {
		fmt.Printf(" + %d go", len(info.GoModules))
	}
	fmt.Println()
	for _, p := range info.Packages {
		fmt.Printf("  %-28s %s [%s]\n", p.Name, p.Version, p.Manager)
	}
	if len(info.BuildDeps) > 0 {
		fmt.Println("build dependencies:")
		for _, p := range info.BuildDeps {
			fmt.Printf("  %-28s %s [%s]\n", p.Name, p.Version, p.Manager)
		}
	}
	if len(info.Built) > 0 {
		fmt.Println("built:")
		for _, b := range info.Built {
			extra := b.Source
			if b.Commit != "" {
				if extra != "" {
					extra += " "
				}
				extra += "@" + b.Commit
			}
			if extra != "" {
				fmt.Printf("  %-28s %s (%s)\n", b.Name, b.Version, extra)
			} else if b.Version != "" {
				fmt.Printf("  %-28s %s\n", b.Name, b.Version)
			} else {
				fmt.Printf("  %s\n", b.Name)
			}
		}
	}
	if len(info.GoModules) > 0 {
		fmt.Println("go modules:")
		for _, p := range info.GoModules {
			fmt.Printf("  %-28s %s\n", p.Name, p.Version)
		}
	}
	for _, p := range info.PECL {
		fmt.Printf("  %-28s %s [pecl]\n", p.Name, p.Version)
	}
	if info.Python != nil {
		for _, p := range info.Python.Packages {
			fmt.Printf("  %-28s %s [%s]\n", p.Name, p.Version, p.Manager)
		}
	}
	if info.Node != nil {
		for _, p := range info.Node.Packages {
			fmt.Printf("  %-28s %s [%s]\n", p.Name, p.Version, p.Manager)
		}
	}
	if info.Perl != nil {
		for _, p := range info.Perl.Packages {
			fmt.Printf("  %-28s %s [%s]\n", p.Name, p.Version, p.Manager)
		}
	}
	if len(info.Binaries) > 0 {
		fmt.Println("binaries:")
		var names []string
		for n := range info.Binaries {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Printf("  %-28s %s\n", n, info.Binaries[n])
		}
	}
}

func runSBOMFind(args []string) int {
	fs := flag.NewFlagSet("sbom find", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "sbom find NAME [SNAPSHOT...]")
		return 2
	}
	want := strings.ToLower(fs.Arg(0))
	paths := fs.Args()[1:]
	if len(paths) == 0 {
		paths = sbomAllSnapshots()
		if len(paths) == 0 {
			paths = []string{sbomDefaultPath("sbom.json")}
		}
	}
	hits := 0
	for _, raw := range paths {
		p, err := sbomResolve(raw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sbom: %v\n", err)
			continue
		}
		info, err := loadSBOM(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sbom: %v\n", err)
			continue
		}
		match := func(name string) bool {
			return sbomFindMatch(name, want)
		}
		show := func(kind, name, ver, extra string) {
			if extra != "" {
				fmt.Printf("%s: [%s] %s %s (%s)\n", p, kind, name, ver, extra)
			} else if ver != "" {
				fmt.Printf("%s: [%s] %s %s\n", p, kind, name, ver)
			} else {
				fmt.Printf("%s: [%s] %s\n", p, kind, name)
			}
			hits++
		}
		for _, x := range info.Packages {
			if match(x.Name) {
				show("package", x.Name, x.Version, x.Manager)
			}
		}
		for _, x := range info.BuildDeps {
			if match(x.Name) {
				show("builddep", x.Name, x.Version, x.Manager)
			}
		}
		for _, b := range info.Built {
			if match(b.Name) {
				show("built", b.Name, b.Version, b.Source)
			}
		}
		for _, x := range info.GoModules {
			if match(x.Name) {
				show("gomod", x.Name, x.Version, "")
			}
		}
		for n, v := range info.Binaries {
			if match(n) {
				show("binary", n, v, "")
			}
		}
		for _, x := range info.PECL {
			if match(x.Name) {
				show("pecl", x.Name, x.Version, "")
			}
		}
		if info.Python != nil {
			for _, x := range info.Python.Packages {
				if match(x.Name) {
					show("python", x.Name, x.Version, x.Manager)
				}
			}
		}
		if info.Node != nil {
			for _, x := range info.Node.Packages {
				if match(x.Name) {
					show("node", x.Name, x.Version, x.Manager)
				}
			}
		}
		if info.Perl != nil {
			for _, x := range info.Perl.Packages {
				if match(x.Name) {
					show("perl", x.Name, x.Version, x.Manager)
				}
			}
		}
	}
	if hits == 0 {
		fmt.Printf("no matches for %q\n", fs.Arg(0))
		return 1
	}
	return 0
}

func runSBOMDiff(args []string) int {
	fs := flag.NewFlagSet("sbom diff", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	oldPath, newPath := sbomDefaultPath("sbom-parent.json"), sbomDefaultPath("sbom.json")
	switch fs.NArg() {
	case 0:
	case 2:
		oldPath, newPath = fs.Arg(0), fs.Arg(1)
	default:
		fmt.Fprintln(os.Stderr, "sbom diff [<old.json> <new.json>] (default: parent vs current)")
		return 2
	}
	oldInfo, err := loadSBOM(oldPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sbom: %v\n", err)
		return 1
	}
	newInfo, err := loadSBOM(newPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sbom: %v\n", err)
		return 1
	}
	key := func(p sbomPackage) string { return p.Manager + ":" + p.Name }
	collect := func(info *sbomInfo) map[string]sbomPackage {
		m := map[string]sbomPackage{}
		for _, p := range info.Packages {
			m[key(p)] = p
		}
		for _, p := range info.PECL {
			m[key(p)] = p
		}
		if info.Python != nil {
			for _, p := range info.Python.Packages {
				m[key(p)] = p
			}
		}
		if info.Node != nil {
			for _, p := range info.Node.Packages {
				m[key(p)] = p
			}
		}
		if info.Perl != nil {
			for _, p := range info.Perl.Packages {
				m[key(p)] = p
			}
		}
		return m
	}
	oldM, newM := collect(oldInfo), collect(newInfo)
	diffMaps := func(oldM, newM map[string]sbomPackage) (added, removed, updated []string) {
		for k, np := range newM {
			op, ok := oldM[k]
			if !ok {
				added = append(added, fmt.Sprintf("[A] %s %s [%s]", np.Name, np.Version, np.Manager))
			} else if op.Version != np.Version {
				updated = append(updated, fmt.Sprintf("[C] %s %s -> %s [%s]", np.Name, op.Version, np.Version, np.Manager))
			}
		}
		for k, op := range oldM {
			if _, ok := newM[k]; !ok {
				removed = append(removed, fmt.Sprintf("[R] %s %s [%s]", op.Name, op.Version, op.Manager))
			}
		}
		sort.Strings(added)
		sort.Strings(removed)
		sort.Strings(updated)
		return added, removed, updated
	}
	added, removed, updated := diffMaps(oldM, newM)
	for _, s := range added {
		fmt.Println(s)
	}
	for _, s := range removed {
		fmt.Println(s)
	}
	for _, s := range updated {
		fmt.Println(s)
	}
	fmt.Printf("%d added, %d removed, %d updated\n", len(added), len(removed), len(updated))
	tA, tR, tU := len(added), len(removed), len(updated)
	if len(oldInfo.BuildDeps) > 0 || len(newInfo.BuildDeps) > 0 {
		oldB := map[string]sbomPackage{}
		for _, p := range oldInfo.BuildDeps {
			oldB[key(p)] = p
		}
		newB := map[string]sbomPackage{}
		for _, p := range newInfo.BuildDeps {
			newB[key(p)] = p
		}
		ba, br, bu := diffMaps(oldB, newB)
		if len(ba)+len(br)+len(bu) > 0 {
			fmt.Println("build dependencies:")
			for _, s := range ba {
				fmt.Println(s)
			}
			for _, s := range br {
				fmt.Println(s)
			}
			for _, s := range bu {
				fmt.Println(s)
			}
			fmt.Printf("%d added, %d removed, %d updated (build)\n", len(ba), len(br), len(bu))
		}
		tA += len(ba)
		tR += len(br)
		tU += len(bu)
	}
	ba2, br2, bu2 := diffBuilt(oldInfo.Built, newInfo.Built)
	if len(ba2)+len(br2)+len(bu2) > 0 {
		fmt.Println("built artifacts:")
		for _, s := range ba2 {
			fmt.Println(s)
		}
		for _, s := range br2 {
			fmt.Println(s)
		}
		for _, s := range bu2 {
			fmt.Println(s)
		}
		fmt.Printf("%d added, %d removed, %d updated (built)\n", len(ba2), len(br2), len(bu2))
		tA += len(ba2)
		tR += len(br2)
		tU += len(bu2)
	}
	ga, gr, gu := diffGoMods(oldInfo.GoModules, newInfo.GoModules)
	if len(ga)+len(gr)+len(gu) > 0 {
		fmt.Println("go modules:")
		for _, s := range ga {
			fmt.Println(s)
		}
		for _, s := range gr {
			fmt.Println(s)
		}
		for _, s := range gu {
			fmt.Println(s)
		}
		fmt.Printf("%d added, %d removed, %d updated (go)\n", len(ga), len(gr), len(gu))
		tA += len(ga)
		tR += len(gr)
		tU += len(gu)
	}
	if tA+tR+tU > 0 {
		fmt.Printf("total: %d added, %d removed, %d updated\n", tA, tR, tU)
	}
	return 0
}

func sbomFindMatch(haystack, needle string) bool {
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}

func diffBuilt(oldB, newB []sbomBuilt) (added, removed, updated []string) {
	oldM := map[string]sbomBuilt{}
	for _, b := range oldB {
		oldM[b.Name] = b
	}
	newM := map[string]sbomBuilt{}
	for _, b := range newB {
		newM[b.Name] = b
	}
	desc := func(b sbomBuilt) string {
		if b.Source != "" {
			if b.Version != "" {
				return b.Name + " " + b.Version + " (" + b.Source + ")"
			}
			return b.Name + " (" + b.Source + ")"
		}
		if b.Version != "" {
			return b.Name + " " + b.Version
		}
		return b.Name
	}
	var an, rn, un []string
	for n, nb := range newM {
		ob, ok := oldM[n]
		if !ok {
			an = append(an, n)
			continue
		}
		if ob.Version != nb.Version || ob.Source != nb.Source {
			un = append(un, n)
		}
	}
	for n := range oldM {
		if _, ok := newM[n]; !ok {
			rn = append(rn, n)
		}
	}
	sort.Strings(an)
	sort.Strings(rn)
	sort.Strings(un)
	for _, n := range an {
		added = append(added, "[A built] "+desc(newM[n]))
	}
	for _, n := range rn {
		removed = append(removed, "[R built] "+desc(oldM[n]))
	}
	for _, n := range un {
		updated = append(updated, "[C built] "+n+" "+oldM[n].Version+" -> "+newM[n].Version+" ("+newM[n].Source+")")
	}
	return added, removed, updated
}

func diffGoMods(oldG, newG []sbomPackage) (added, removed, updated []string) {
	oldM := map[string]string{}
	for _, p := range oldG {
		oldM[p.Name] = p.Version
	}
	newM := map[string]string{}
	for _, p := range newG {
		newM[p.Name] = p.Version
	}
	var an, rn, un []string
	for n, nv := range newM {
		if ov, ok := oldM[n]; !ok {
			an = append(an, n)
		} else if ov != nv {
			un = append(un, n)
		}
	}
	for n := range oldM {
		if _, ok := newM[n]; !ok {
			rn = append(rn, n)
		}
	}
	sort.Strings(an)
	sort.Strings(rn)
	sort.Strings(un)
	for _, n := range an {
		added = append(added, "[A go] "+n+" "+newM[n])
	}
	for _, n := range rn {
		removed = append(removed, "[R go] "+n+" "+oldM[n])
	}
	for _, n := range un {
		updated = append(updated, "[C go] "+n+" "+oldM[n]+" -> "+newM[n])
	}
	return added, removed, updated
}
