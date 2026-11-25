// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// uid/gid lookup via /etc/passwd and /etc/group

//go:build !nfx_runtime

package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

func secretsLookupUser(name string) (int, error) {
	raw, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return -1, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.SplitN(line, ":", 4)
		if len(f) < 4 || f[0] != name {
			continue
		}
		uid, err := strconv.Atoi(f[2])
		if err != nil {
			return -1, fmt.Errorf("bad uid for %q", name)
		}
		return uid, nil
	}
	return -1, fmt.Errorf("unknown user %q", name)
}

func secretsLookupGroup(name string) (int, error) {
	raw, err := os.ReadFile("/etc/group")
	if err != nil {
		return -1, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.SplitN(line, ":", 4)
		if len(f) < 3 || f[0] != name {
			continue
		}
		gid, err := strconv.Atoi(f[2])
		if err != nil {
			return -1, fmt.Errorf("bad gid for %q", name)
		}
		return gid, nil
	}
	return -1, fmt.Errorf("unknown group %q", name)
}
