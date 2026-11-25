// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var collideSkip = map[string]bool{
	"env": true,
}

func init() {
	registerHidden("install-symlinks", "create applet symlinks", "", runInstallSymlinks)
}

func runInstallSymlinks(args []string) int {
	fs := flag.NewFlagSet("install-symlinks", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dir := fs.String("dir", "/usr/local/bin", "directory for symlinks")
	force := fs.Bool("force", false, "replace existing files")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "install-symlinks: %v\n", err)
		return 1
	}
	n := 0
	link := func(name string) {
		if name == "install-symlinks" || strings.HasPrefix(name, "__") || collideSkip[name] {
			return
		}
		dst := filepath.Join(*dir, name)
		if _, err := os.Lstat(dst); err == nil && !*force {
			return
		}
		os.Remove(dst)
		if err := os.Symlink(self, dst); err != nil {
			fmt.Fprintf(os.Stderr, "install-symlinks: %s: %v\n", dst, err)
			return
		}
		n++
	}
	for name := range applets {
		link(name)
	}
	for name := range aliases {
		link(name)
	}
	fmt.Fprintf(os.Stderr, "install-symlinks: %d links in %s\n", n, *dir)
	return 0
}
