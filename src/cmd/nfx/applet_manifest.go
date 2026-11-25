// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !nfx_runtime

// validate manifest syntax before an image build
// syntax: nfx manifest validate [--defaults DIR] [--base DIR] [--strict] [--quiet] PATH...

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nfrastack/nfx/internal/manifest"
)

func init() {
	register("manifest", "manifest tools: validate", "", runManifest)
}

func runManifest(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "manifest: validate")
		return 2
	}
	switch args[0] {
	case "validate":
		return runManifestValidate(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "manifest: unknown command %q\n", args[0])
		return 2
	}
}

type manifestFile struct {
	path     string
	kind     string // init, functions, service
	initFile *manifest.InitFile
}

func runManifestValidate(args []string) int {
	fs := flag.NewFlagSet("manifest validate", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	defs := fs.String("defaults", "", "defaults dir(s) to load before resolving service manifests (comma separated)")
	base := fs.String("base", "", "extra dir(s) to scan for func names when cross-checking call targets")
	strict := fs.Bool("strict", false, "treat warnings as failures")
	quiet := fs.Bool("quiet", false, "only print failures")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "manifest validate PATH...  (files or directories; .nfx and .nfx.* are scanned)")
		return 2
	}

	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	if strings.TrimSpace(*defs) != "" {
		var dirs []string
		for _, d := range strings.Split(*defs, ",") {
			if d = strings.TrimSpace(d); d != "" {
				dirs = append(dirs, d)
			}
		}
		warns, notes, _ := manifest.LoadDefaultsDirs(dirs, env)
		for _, w := range warns {
			fmt.Fprintf(os.Stderr, "manifest validate: defaults warning: %s\n", w)
		}
		for _, n := range notes {
			if !*quiet {
				fmt.Fprintf(os.Stderr, "manifest validate: defaults note: %s\n", n)
			}
		}
	}

	paths, err := collectManifestFiles(fs.Args())
	if err != nil {
		fmt.Fprintf(os.Stderr, "manifest validate: %v\n", err)
		return 2
	}
	if len(paths) == 0 {
		fmt.Fprintln(os.Stderr, "manifest validate: no manifests found")
		return 2
	}

	failures, warnings := 0, 0
	files := make([]manifestFile, 0, len(paths))
	for _, p := range paths {
		mf, errs, warns := validateManifestFile(p, env)
		if mf != nil {
			files = append(files, *mf)
		}
		for _, w := range warns {
			warnings++
			if !*quiet || *strict {
				fmt.Printf("WARN %s: %s\n", p, w)
			}
		}
		for _, e := range errs {
			failures++
			fmt.Printf("FAIL %s: %s\n", p, e)
		}
		if len(errs) == 0 && (!*quiet || len(warns) == 0) {
			fmt.Printf("OK   %s (%s)\n", p, mf.kind)
		}
	}

	defined := map[string]bool{}
	for _, mf := range files {
		if mf.initFile != nil {
			for _, fn := range mf.initFile.Funcs {
				defined[strings.ToLower(fn.Name)] = true
			}
		}
	}
	if strings.TrimSpace(*base) != "" {
		var basePaths []string
		for _, d := range strings.Split(*base, ",") {
			if d = strings.TrimSpace(d); d != "" {
				basePaths = append(basePaths, d)
			}
		}
		extra, err := collectManifestFiles(basePaths)
		if err != nil {
			fmt.Fprintf(os.Stderr, "manifest validate: --base: %v\n", err)
			return 2
		}
		for _, p := range extra {
			mf, _, _ := validateManifestFile(p, env)
			if mf != nil && mf.initFile != nil {
				for _, fn := range mf.initFile.Funcs {
					defined[strings.ToLower(fn.Name)] = true
				}
			}
		}
	}
	for _, mf := range files {
		if mf.initFile == nil {
			continue
		}
		for _, missing := range missingCallTargets(mf.initFile) {
			if defined[strings.ToLower(missing)] {
				continue
			}
			warnings++
			if !*quiet || *strict {
				fmt.Printf("WARN %s: call target %q is not defined in the scanned manifests (typo? silent no-op at runtime; use --base to include base funcs)\n", mf.path, missing)
			}
		}
	}

	if *strict && warnings > 0 {
		failures += warnings
	}
	if failures > 0 {
		fmt.Fprintf(os.Stderr, "manifest validate: %d failure(s)\n", failures)
		return 1
	}
	return 0
}

func collectManifestFiles(paths []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, root := range paths {
		st, err := os.Stat(root)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			add(root)
			continue
		}
		err = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if p != root && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if isManifestName(d.Name()) {
				add(p)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(out)
	return out, nil
}

func isManifestName(name string) bool {
	return strings.HasSuffix(name, ".nfx") || strings.Contains(name, ".nfx.")
}

func validateManifestFile(path string, env map[string]string) (*manifestFile, []string, []string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, []string{err.Error()}, nil
	}
	if isServiceManifest(data) {
		f, err := manifest.Parse(data)
		if err != nil {
			return &manifestFile{path: path, kind: "service"}, []string{err.Error()}, nil
		}
		r, err := manifest.Resolve(f, env)
		if err != nil {
			return &manifestFile{path: path, kind: "service"}, []string{err.Error()}, nil
		}
		return &manifestFile{path: path, kind: "service"}, nil, r.Warnings
	}
	f, err := manifest.ParseInit(data)
	if err != nil {
		return &manifestFile{path: path, kind: "init"}, []string{err.Error()}, nil
	}
	kind := "init"
	if f.Version == "" && len(f.Steps) == 0 && len(f.Funcs) > 0 {
		kind = "functions"
		f.Version = "1" // functions files have no [init] section
	}
	if err := manifest.ValidateInit(f); err != nil {
		return &manifestFile{path: path, kind: kind, initFile: f}, []string{err.Error()}, nil
	}
	return &manifestFile{path: path, kind: kind, initFile: f}, nil, manifest.FieldWarnings(f)
}

func isServiceManifest(data []byte) bool {
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.EqualFold(line, "[service]") {
			return true
		}
	}
	return false
}

func missingCallTargets(f *manifest.InitFile) []string {
	seen := map[string]bool{}
	var out []string
	var walk func(st *manifest.InitStep)
	walk = func(st *manifest.InitStep) {
		if strings.EqualFold(st.Op, "call") {
			name := strings.TrimSpace(st.Fields["func"])
			if name != "" && !seen[strings.ToLower(name)] {
				seen[strings.ToLower(name)] = true
				out = append(out, name)
			}
		}
		for _, b := range st.Body {
			walk(b)
		}
	}
	for _, st := range f.Steps {
		walk(st)
	}
	for _, fn := range f.Funcs {
		for _, b := range fn.Body {
			walk(b)
		}
	}
	sort.Strings(out)
	return out
}
