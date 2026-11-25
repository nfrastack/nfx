// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func init() {
	register("config", "system configuration", "", runConfig)
}

func runConfig(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "config: timezone")
		return 2
	}
	switch args[0] {
	case "timezone":
		return runConfigTimezone(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "config: unknown area %q\n", args[0])
		return 2
	}
}

func runConfigTimezone(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "config timezone: get|set [Zone]")
		return 2
	}
	switch args[0] {
	case "get":
		return runTimezoneGet(args[1:])
	case "set":
		return runTimezone(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "config timezone: unknown command %q\n", args[0])
		return 2
	}
}

func runTimezoneGet(args []string) int {
	if len(args) != 0 {
		fmt.Fprintln(os.Stderr, "config timezone get")
		return 2
	}
	if raw, err := os.ReadFile(sysPath("/etc/timezone")); err == nil {
		if zone := strings.TrimSpace(string(raw)); zone != "" {
			fmt.Println(zone)
			return 0
		}
	}
	if link, err := os.Readlink(sysPath("/etc/localtime")); err == nil {
		const prefix = "/usr/share/zoneinfo/"
		if i := strings.Index(link, prefix); i >= 0 {
			fmt.Println(strings.TrimPrefix(link[i:], prefix))
			return 0
		}
		if !filepath.IsAbs(link) {
			abs, err := filepath.Abs(filepath.Join(sysPath("/etc"), link))
			if err == nil {
				if i := strings.Index(abs, prefix); i >= 0 {
					fmt.Println(strings.TrimPrefix(abs[i:], prefix))
					return 0
				}
			}
		}
	}
	fmt.Fprintln(os.Stderr, "config timezone get: cannot determine current timezone")
	return 1
}
