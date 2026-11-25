// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// container info: distro, variant, arch, build log.

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func init() {
	register("info", "container info: distro, variant, arch", "", runInfo)
}

func runInfo(args []string) int {
	if len(args) == 0 {
		fmt.Printf("distro=%s\nvariant=%s\narch=%s\narch_alt=%s\n", infoDistro(), infoVariant(), infoArch(false), infoArch(true))
		return 0
	}
	switch args[0] {
	case "distro":
		fmt.Println(infoDistro())
	case "variant":
		fmt.Println(infoVariant())
	case "arch":
		alt := len(args) > 1 && args[1] == "alt"
		fmt.Println(infoArch(alt))
	case "build":
		return runInfoBuild()
	default:
		fmt.Fprintf(os.Stderr, "info: unknown field %q\n", args[0])
		return 2
	}
	return 0
}

func infoDistro() string {
	if data, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if k, v, ok := strings.Cut(line, "="); ok && strings.TrimSpace(k) == "ID" {
				return strings.Trim(strings.TrimSpace(v), "\"'")
			}
		}
	}
	if _, err := os.Stat("/etc/alpine-release"); err == nil {
		return "alpine"
	}
	if _, err := os.Stat("/etc/debian_version"); err == nil {
		return "debian"
	}
	return "unknown"
}

func infoVariant() string {
	distro := infoDistro()
	data, _ := os.ReadFile("/etc/os-release")
	vals := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			vals[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), "\"'")
		}
	}
	switch distro {
	case "alpine":
		if v, ok := vals["VERSION_ID"]; ok {
			parts := strings.Split(v, ".")
			if len(parts) >= 2 {
				return parts[0] + "." + parts[1]
			}
			return v
		}
	case "debian", "ubuntu":
		if v, ok := vals["VERSION_CODENAME"]; ok && v != "" {
			return v
		}
	}
	return ""
}

func infoArch(alt bool) string {
	m := runtime.GOARCH
	if !alt {
		if out, err := exec.Command("uname", "-m").Output(); err == nil {
			if s := strings.TrimSpace(string(out)); s != "" {
				return s
			}
		}
		return m
	}
	switch m {
	case "x86_64":
		return "amd64"
	case "aarch64":
		return "arm64"
	}
	return m
}

func runInfoBuild() int {
	image := strings.TrimSpace(os.Getenv("IMAGE_NAME"))
	repo := strings.TrimSpace(os.Getenv("IMAGE_REPO_URL"))
	dir := ""
	if p := findChangelog(image, repo); p != "" {
		dir = filepath.Dir(p)
	}
	if dir == "" {
		if flat := strings.ReplaceAll(image, "/", "_"); flat != "" {
			dir = "/container/build/" + flat
		}
	}
	if dir == "" {
		fmt.Fprintln(os.Stderr, "info: unknown image (set IMAGE_NAME)")
		return 1
	}
	data, err := os.ReadFile(filepath.Join(dir, "build.log"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "info: no build log for %s: %v\n", image, err)
		return 1
	}
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.Contains(line, "| IMAGE: ") || strings.Contains(line, "| ADD: ") {
			fmt.Println(trimmed)
		}
	}
	return 0
}
