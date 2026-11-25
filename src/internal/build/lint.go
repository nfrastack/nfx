// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package build

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	callRe = regexp.MustCompile(`(?m)^\s*call\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	defRe  = regexp.MustCompile(`(?m)^\s*([A-Za-z_][A-Za-z0-9_]*)\s*\(\s*\)`)
)

type Unresolved struct {
	Name string
	Site string
}

func LintBase(root string) ([]Unresolved, error) {
	defs := map[string]bool{}
	type callSite struct {
		name, site string
	}
	var calls []callSite
	stubs := stubNames(root)

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		text := string(data)
		if Sourced(rel, stubs) {
			for _, m := range defRe.FindAllStringSubmatch(text, -1) {
				defs[m[1]] = true
			}
		}
		lines := strings.Split(text, "\n")
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "#") {
				continue
			}
			for _, idx := range callRe.FindAllStringSubmatchIndex(line, -1) {
				name := line[idx[2]:idx[3]]
				if idx[3] < len(line) {
					switch line[idx[3]] {
					case ' ', '\t', ';', '&', '|', ')':
					default:
						continue
					}
				}
				calls = append(calls, callSite{name, fmt.Sprintf("%s:%d", rel, i+1)})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	seen := map[string]bool{}
	var out []Unresolved
	for _, c := range calls {
		if defs[c.name] || seen[c.name] {
			continue
		}
		seen[c.name] = true
		out = append(out, Unresolved{Name: c.name, Site: c.site})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func stubNames(root string) map[string]bool {
	stubs := map[string]bool{}
	for _, phase := range []string{"init.d", "run.d", "build.d"} {
		dir := filepath.Join(root, "container/base/functions/container", phase)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				stubs[e.Name()] = true
			}
		}
	}
	return stubs
}

func Sourced(rel string, stubs map[string]bool) bool {
	rel = filepath.ToSlash(rel)
	switch {
	case strings.Contains("/"+rel, "/functions/container/init.d/"),
		strings.Contains("/"+rel, "/functions/container/run.d/"),
		strings.Contains("/"+rel, "/functions/container/build.d/"),
		strings.Contains("/"+rel, "/container/base/init/"),
		strings.Contains("/"+rel, "/container/base/functions/"),
		strings.Contains("/"+rel, "/container/base/defaults/"),
		strings.Contains("/"+rel, "/container/init/"),
		strings.Contains("/"+rel, "/container/functions/"),
		strings.Contains("/"+rel, "/container/defaults/"),
		strings.Contains("/"+rel, "/container/run/"):
		if strings.Contains("/"+rel, "/functions/container/available/") {
			rest := rel[strings.Index(rel, "functions/container/available/")+len("functions/container/available/"):]
			if !strings.Contains(rest, "/") {
				return false
			}
			if strings.HasPrefix(rest, "_") {
				name := strings.TrimPrefix(strings.SplitN(rest, "/", 2)[0], "_")
				return stubs[name]
			}
			return false
		}
		return true
	}
	return false
}
