// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func runTimezone(args []string) int {
	fs := flag.NewFlagSet("timezone", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	zone := ""
	if len(rest) > 1 {
		fmt.Fprintln(os.Stderr, "timezone: usage: nfx timezone [Zone] (default $TIMEZONE)")
		return 2
	}
	if len(rest) == 1 {
		zone = rest[0]
	} else {
		zone = os.Getenv("TIMEZONE")
	}
	if zone == "" {
		fmt.Fprintln(os.Stderr, "timezone: no zone given and $TIMEZONE is empty")
		return 2
	}
	src := filepath.Join(sysPath("/usr/share/zoneinfo"), filepath.Clean(zone))
	raw, err := os.ReadFile(src)
	if err != nil {
		logWarnf("[container] [timezone]: %s does not exist - keeping current setting\n", zone)
		return 1
	}
	cur, _ := os.ReadFile(sysPath("/etc/timezone"))
	if string(cur) == zone+"\n" || string(cur) == zone {
		logDebugf("[container] [timezone]: already %s\n", zone)
		return 0
	}
	logDebugf("timezone: setting to '%s'\n", zone)
	if err := os.WriteFile(sysPath("/etc/localtime"), raw, 0644); err != nil {
		fmt.Fprintf(os.Stderr, "timezone: %v\n", err)
		return 1
	}
	if err := os.WriteFile(sysPath("/etc/timezone"), []byte(zone+"\n"), 0644); err != nil {
		fmt.Fprintf(os.Stderr, "timezone: %v\n", err)
		return 1
	}
	return 0
}
