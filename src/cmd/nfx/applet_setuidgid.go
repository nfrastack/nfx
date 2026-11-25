// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"syscall"
)

func init() {
}

type sysrootID struct {
	uid, gid int
	home     string
}

func lookupSysrootUser(root, name string) (sysrootID, error) {
	var zero sysrootID
	raw, err := os.ReadFile(root + "/etc/passwd")
	if err != nil {
		return zero, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Split(line, ":")
		if len(f) < 7 || f[0] != name {
			continue
		}
		uid, err := strconv.Atoi(f[2])
		if err != nil {
			return zero, err
		}
		gid, err := strconv.Atoi(f[3])
		if err != nil {
			return zero, err
		}
		home := f[5]
		if home == "" {
			home = "/nonexistent"
		}
		return sysrootID{uid: uid, gid: gid, home: home}, nil
	}
	return zero, fmt.Errorf("unknown user %q", name)
}

func runSetUIDGID(args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "setuidgid: usage: nfx setuidgid <user> <cmd> [args...]")
		return 2
	}
	name, cmd := args[0], args[1:]
	uName, gName, _ := strings.Cut(name, ":")
	u, err := user.Lookup(uName)
	if err != nil {
		if root := os.Getenv("NFX_SYSROOT"); root != "" {
			if uu, err := lookupSysrootUser(root, name); err == nil {
				return execAs(uu.uid, uu.gid, uu.home, cmd)
			}
		}
		fmt.Fprintf(os.Stderr, "setuidgid: unknown user %q\n", name)
		return 1
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		fmt.Fprintf(os.Stderr, "setuidgid: bad uid for %q: %v\n", name, err)
		return 1
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		fmt.Fprintf(os.Stderr, "setuidgid: bad gid for %q: %v\n", name, err)
		return 1
	}
	if gName != "" {
		g, err := user.LookupGroup(gName)
		if err != nil {
			fmt.Fprintf(os.Stderr, "setuidgid: unknown group %q\n", gName)
			return 1
		}
		if gid, err = strconv.Atoi(g.Gid); err != nil {
			fmt.Fprintf(os.Stderr, "setuidgid: bad gid for %q: %v\n", gName, err)
			return 1
		}
	}
	home := u.HomeDir
	if home == "" {
		home = "/nonexistent"
	}
	return execAs(uid, gid, home, cmd)
}

func execAs(uid, gid int, home string, cmd []string) int {
	if os.Geteuid() == 0 {
		if err := syscall.Setgroups([]int{}); err != nil {
			fmt.Fprintf(os.Stderr, "setuidgid: setgroups: %v\n", err)
			return 1
		}
		if err := syscall.Setgid(gid); err != nil {
			fmt.Fprintf(os.Stderr, "setuidgid: setgid %d: %v\n", gid, err)
			return 1
		}
		if err := syscall.Setuid(uid); err != nil {
			fmt.Fprintf(os.Stderr, "setuidgid: setuid %d: %v\n", uid, err)
			return 1
		}
	}
	os.Setenv("HOME", home)
	path, err := exec.LookPath(cmd[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "setuidgid: %v\n", err)
		return 127
	}
	if err := syscall.Exec(path, cmd, os.Environ()); err != nil {
		fmt.Fprintf(os.Stderr, "setuidgid: exec: %v\n", err)
		return 127
	}
	return 0
}
