// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package container

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type HardenManifest struct {
	Name           string
	RemovePaths    []string
	KeepPaths      []string
	RemovePackages []string
	KeepPackages   []string
	KeepShells     *bool
	Prune          *bool
	AutoKeep       *bool
}

func parseHardenBool(s string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "yes", "1", "on":
		return true, nil
	case "false", "no", "0", "off":
		return false, nil
	}
	return false, fmt.Errorf("invalid boolean %q", s)
}

func splitHardenList(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	}) {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func normalizeHardenPath(p string) string {
	p = strings.TrimSpace(p)
	p = strings.TrimLeft(p, "/")
	if p == "" {
		return ""
	}
	return filepath.ToSlash(filepath.Clean(p))
}

func appendHardenPaths(dst *[]string, vals []string) {
	for _, v := range vals {
		if n := normalizeHardenPath(v); n != "" && n != "." {
			*dst = append(*dst, n)
		}
	}
}

func ParseHardenManifest(name string, data []byte) (*HardenManifest, error) {
	m := &HardenManifest{Name: name}
	section := ""
	inHarden := false
	for ln, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.TrimSpace(strings.Trim(line, "[]")))
			inHarden = section == "harden"
			continue
		}
		if section == "" {
			return nil, fmt.Errorf("line %d: key outside a section (expected [harden])", ln+1)
		}
		if !inHarden {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("line %d: expected key = value", ln+1)
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		switch k {
		case "version", "manifest_version":
		case "remove_paths":
			appendHardenPaths(&m.RemovePaths, splitHardenList(v))
		case "keep_paths":
			appendHardenPaths(&m.KeepPaths, splitHardenList(v))
		case "remove_packages":
			m.RemovePackages = append(m.RemovePackages, splitHardenList(v)...)
		case "keep_packages":
			m.KeepPackages = append(m.KeepPackages, splitHardenList(v)...)
		case "keep_shells":
			b, err := parseHardenBool(v)
			if err != nil {
				return nil, fmt.Errorf("line %d: keep_shells: %v", ln+1, err)
			}
			m.KeepShells = &b
		case "prune":
			b, err := parseHardenBool(v)
			if err != nil {
				return nil, fmt.Errorf("line %d: prune: %v", ln+1, err)
			}
			m.Prune = &b
		case "auto_keep":
			b, err := parseHardenBool(v)
			if err != nil {
				return nil, fmt.Errorf("line %d: auto_keep: %v", ln+1, err)
			}
			m.AutoKeep = &b
		default:
			return nil, fmt.Errorf("line %d: unknown key %q", ln+1, k)
		}
	}
	return m, nil
}

func buildOrderFromLog(buildRoot string) []string {
	var out []string
	seen := map[string]bool{}
	raw, err := os.ReadFile(filepath.Join(buildRoot, "build.log"))
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(raw), "\n") {
		parts := strings.Split(line, "|")
		if len(parts) < 2 {
			continue
		}
		f := strings.Fields(strings.TrimSpace(parts[1]))
		if len(f) >= 2 && f[0] == "IMAGE:" {
			flat := strings.ReplaceAll(f[1], "/", "_")
			if flat != "" && !seen[flat] {
				seen[flat] = true
				out = append(out, flat)
			}
		}
	}
	return out
}

func LoadHardenManifests(root string, env map[string]string) ([]HardenManifest, error) {
	buildRoot := filepath.Join(root, "container", "build")
	order := buildOrderFromLog(buildRoot)
	seen := map[string]bool{}
	for _, f := range order {
		seen[f] = true
	}
	if img := strings.TrimSpace(env["IMAGE_NAME"]); img != "" {
		flat := strings.ReplaceAll(img, "/", "_")
		if !seen[flat] {
			seen[flat] = true
			order = append(order, flat)
		}
	}
	if entries, err := os.ReadDir(buildRoot); err == nil {
		var rest []string
		for _, e := range entries {
			if !e.IsDir() || seen[e.Name()] {
				continue
			}
			rest = append(rest, e.Name())
		}
		sort.Strings(rest)
		order = append(order, rest...)
	}
	var out []HardenManifest
	for _, flat := range order {
		p := filepath.Join(buildRoot, flat, "build-rules")
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("harden manifest %s: %v", p, err)
		}
		m, err := ParseHardenManifest(flat, data)
		if err != nil {
			return nil, fmt.Errorf("harden manifest %s: %v", p, err)
		}
		out = append(out, *m)
	}
	return out, nil
}
