// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// build-log records for container builds: IMAGE/ADD/REMOVE lines

//go:build !nfx_runtime

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func runBuildLog(args []string) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(os.Stderr, "build log: usage: nfx build log <image|add|remove> [...]")
		return 2
	}
	root := os.Getenv("NFX_BUILD_LOG_DIR")
	if root == "" {
		root = "/container/build"
	}
	img := strings.TrimSpace(os.Getenv("IMAGE_NAME"))
	if img == "" {
		fmt.Fprintln(os.Stderr, "build log: IMAGE_NAME is not set")
		return 2
	}
	flat := strings.ReplaceAll(img, "/", "_")
	dir := filepath.Join(root, flat)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "build log: %v\n", err)
		return 1
	}
	ts := time.Now().UTC().Format("2006-01-02 15:04:05") + " GMT"
	cmd, rest := args[0], args[1:]
	var line, agg string
	switch cmd {
	case "image":
		distro := buildLogDistro()
		baseVer := strings.TrimSpace(os.Getenv("IMAGE_BASE_VERSION"))
		repo := strings.TrimSpace(os.Getenv("IMAGE_REPO_URL"))
		line = fmt.Sprintf("%s | IMAGE: %s %s | %s | %s\n", ts, img, distro, baseVer, repo)
		agg = line
		if be := strings.TrimSpace(os.Getenv("BUILD_ENV")); be != "" {
			if err := writeBuildEnv(root, img, be); err != nil {
				fmt.Fprintf(os.Stderr, "build log: %v\n", err)
				return 1
			}
		}
		copyBuildMeta(dir)
	case "add":
		if len(rest) < 2 {
			fmt.Fprintln(os.Stderr, "build log add: need NAME VERSION [SOURCE]")
			return 2
		}
		src := ""
		if len(rest) > 2 {
			src = strings.TrimSpace(strings.Join(rest[2:], " "))
		}
		line = fmt.Sprintf("%s | ADD: %s %s | %s\n", ts, rest[0], rest[1], src)
	case "remove":
		if len(rest) < 1 {
			fmt.Fprintln(os.Stderr, "build log remove: need NAME")
			return 2
		}
		line = fmt.Sprintf("%s | REMOVE: %s\n", ts, rest[0])
	default:
		fmt.Fprintf(os.Stderr, "build log: unknown command %q\n", cmd)
		return 2
	}
	f, err := os.OpenFile(filepath.Join(dir, "build.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "build log: %v\n", err)
		return 1
	}
	if _, err := f.WriteString(line); err != nil {
		f.Close()
		fmt.Fprintf(os.Stderr, "build log: %v\n", err)
		return 1
	}
	f.Close()
	if agg != "" {
		a, err := os.OpenFile(filepath.Join(root, "build.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			fmt.Fprintf(os.Stderr, "build log: %v\n", err)
			return 1
		}
		if _, err := a.WriteString(agg); err != nil {
			a.Close()
			fmt.Fprintf(os.Stderr, "build log: %v\n", err)
			return 1
		}
		a.Close()
	}
	return 0
}

func copyBuildMeta(dir string) {
	find := func(names []string) string {
		for _, d := range []string{"/usr/src/container", "/usr/src/build_image", "/usr/src"} {
			for _, n := range names {
				if p := filepath.Join(d, n); true {
					if _, err := os.Stat(p); err == nil {
						return p
					}
				}
			}
		}
		return ""
	}
	if src := find([]string{"CHANGELOG.md", "CHANGELOG", "ChangeLog.md"}); src != "" {
		if data, err := os.ReadFile(src); err == nil {
			_ = os.WriteFile(filepath.Join(dir, "CHANGELOG.md"), data, 0o644)
		}
	}
	if src := find([]string{"LICENSE", "LICENSE.md", "LICENCE", "COPYING"}); src != "" {
		if data, err := os.ReadFile(src); err == nil {
			_ = os.WriteFile(filepath.Join(dir, "LICENSE"), data, 0o644)
		}
	}
	for _, n := range []string{"README.md", "README"} {
		if src := find([]string{n}); src != "" {
			if data, err := os.ReadFile(src); err == nil {
				_ = os.WriteFile(filepath.Join(dir, n), data, 0o644)
			}
			break
		}
	}
	for _, d := range []string{"/usr/src/container", "/usr/src/build_image"} {
		p := filepath.Join(d, "build-rules")
		if data, err := os.ReadFile(p); err == nil {
			_ = os.WriteFile(filepath.Join(dir, "build-rules"), data, 0o644)
		}
	}
	if sha := strings.TrimSpace(os.Getenv("GIT_SHA")); sha != "" {
		if fh, err := os.OpenFile(filepath.Join(dir, "build.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintf(fh, "%s | GIT: %s\n", time.Now().UTC().Format("2006-01-02 15:04:05 GMT"), sha)
			fh.Close()
		}
	}
}

func writeBuildEnv(root, img, raw string) error {
	flat := strings.ReplaceAll(img, "/", "_")
	for _, entry := range strings.Fields(raw) {
		folder, kv := "", entry
		if i := strings.Index(entry, "/"); i >= 0 {
			if j := strings.Index(entry[i+1:], "="); j >= 0 {
				folder, kv = entry[:i], entry[i+1:]
			}
		}
		if !strings.Contains(kv, "=") {
			continue
		}
		name := kv[:strings.Index(kv, "=")]
		val := kv[strings.Index(kv, "=")+1:]
		if strings.Contains(name, "/") {
			continue
		}
		dir := filepath.Join(root, flat, "env")
		if folder != "" {
			dir = filepath.Join(dir, folder)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		esc := strings.ReplaceAll(val, "'", "'\\''")
		f, err := os.OpenFile(filepath.Join(dir, flat), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(f, "%s='%s'\n", name, esc); err != nil {
			f.Close()
			return err
		}
		f.Close()
	}
	return nil
}

func buildLogDistro() string {
	raw, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return "unknown"
	}
	id, ver := "", ""
	for _, l := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(l, "ID="); ok {
			id = strings.Trim(strings.TrimSpace(v), "\"")
		} else if v, ok := strings.CutPrefix(l, "VERSION_ID="); ok {
			ver = strings.Trim(strings.TrimSpace(v), "\"")
		}
	}
	if id == "" {
		return "unknown"
	}
	if ver == "" {
		return id
	}
	return id + "_" + ver
}
