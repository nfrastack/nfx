// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

func init() {
}

var defaultPermRoots = []string{"/etc", "/usr", "/bin", "/sbin", "/lib", "/container"}

func runPerms(args []string) int {
	fs2 := flag.NewFlagSet("file perms", flag.ContinueOnError)
	fs2.SetOutput(os.Stderr)
	if err := fs2.Parse(args); err != nil {
		return 2
	}
	rest := fs2.Args()
	if len(rest) == 0 || rest[0] != "repair" {
		fmt.Fprintln(os.Stderr, "file perms: usage: nfx file perms repair [DIR...]")
		return 2
	}
	roots := rest[1:]
	if len(roots) == 0 {
		roots = defaultPermRoots
	}
	fixed, err := repairPerms(roots)
	if err != nil {
		fmt.Fprintf(os.Stderr, "file perms: %v\n", err)
		return 1
	}
	if fixed > 0 {
		fmt.Printf("file perms: fixed %d director%s\n", fixed, plural(fixed))
	}
	return 0
}

func plural(n int) string {
	if n == 1 {
		return "y"
	}
	return "ies"
}

func repairPerms(roots []string) (int, error) {
	fixed := 0
	for _, root := range roots {
		st, err := os.Lstat(root)
		if err != nil || !st.IsDir() {
			continue
		}
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if !d.IsDir() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			if info.Mode().Perm()&0o05 != 0o05 {
				if err := os.Chmod(path, info.Mode().Perm()|0o05); err == nil {
					fixed++
				}
			}
			return nil
		})
		if err != nil {
			return fixed, err
		}
	}
	return fixed, nil
}
