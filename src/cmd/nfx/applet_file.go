// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !nfx_runtime

package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func init() {
	register("file", "file tools: write, create-folder, install, perms", "", runFile)
}

func runFile(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "file: write|create-folder|install|perms")
		return 2
	}
	switch args[0] {
	case "write":
		return runFileWrite(args[1:])
	case "mkdir", "create-folder":
		return runFileMkdir(args[1:])
	case "install":
		return runFileInstall(args[1:])
	case "perms":
		return runPerms(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "file: unknown subcommand %q\n", args[0])
		return 2
	}
}

func fileWriteAtomic(dest string, r io.Reader, perm os.FileMode) error {
	if dir := filepath.Dir(dest); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".file-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		return err
	}
	return os.Rename(tmpName, dest)
}

func runFileWrite(args []string) int {
	fs := flag.NewFlagSet("file write", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	appendMode := fs.Bool("a", false, "append instead of overwrite")
	mode := fs.String("mode", "0644", "file mode for new files")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	pos := fs.Args()
	if len(pos) != 1 {
		fmt.Fprintln(os.Stderr, "file write [-a] [--mode 0644] <dest>  # stdin to file")
		return 2
	}
	dest := pos[0]
	if *appendMode {
		f, err := os.OpenFile(dest, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
		if err != nil {
			fmt.Fprintf(os.Stderr, "file: %v\n", err)
			return 1
		}
		defer f.Close()
		if _, err := io.Copy(f, os.Stdin); err != nil {
			fmt.Fprintf(os.Stderr, "file: %v\n", err)
			return 1
		}
		return 0
	}
	perm := os.FileMode(0644)
	if m, err := parseFileMode(*mode); err == nil {
		perm = m
	}
	if st, err := os.Stat(dest); err == nil {
		perm = st.Mode().Perm()
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "file: %v\n", err)
		return 1
	}
	if err := fileWriteAtomic(dest, bytes.NewReader(data), perm); err != nil {
		fmt.Fprintf(os.Stderr, "file: %v\n", err)
		return 1
	}
	return 0
}

func runFileMkdir(args []string) int {
	fs := flag.NewFlagSet("file create-folder", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	mode := fs.String("mode", "0755", "directory mode")
	owner := fs.String("owner", "", "owner user[:group] for created dirs")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "file create-folder [--mode 0755] [--owner user:group] <dir...>")
		return 2
	}
	perm := os.FileMode(0755)
	if m, err := parseFileMode(*mode); err == nil {
		perm = m
	}
	uid, gid := -1, -1
	if *owner != "" {
		var err error
		if uid, gid, err = parseOwnerSpec(*owner); err != nil {
			fmt.Fprintf(os.Stderr, "file: %v\n", err)
			return 1
		}
	}
	for _, d := range fs.Args() {
		if err := os.MkdirAll(d, perm); err != nil {
			fmt.Fprintf(os.Stderr, "file: %s: %v\n", d, err)
			return 1
		}
		if *owner != "" {
			if err := os.Chown(d, uid, gid); err != nil {
				fmt.Fprintf(os.Stderr, "file: %s: %v\n", d, err)
				return 1
			}
		}
		os.Chown(d, -1, 0)
		if fi, err := os.Stat(d); err == nil {
			os.Chmod(d, fi.Mode().Perm()|0o20)
		}
	}
	return 0
}

func parseOwnerSpec(spec string) (int, int, error) {
	user, group := spec, ""
	if i := strings.Index(spec, ":"); i >= 0 {
		user, group = spec[:i], spec[i+1:]
	}
	uid, gid := -1, -1
	if user != "" {
		if n, err := strconv.Atoi(user); err == nil {
			uid = n
		} else if id, err := secretsLookupUser(user); err == nil {
			uid = id
		} else {
			return -1, -1, fmt.Errorf("unknown user %q", user)
		}
	}
	if group != "" {
		if n, err := strconv.Atoi(group); err == nil {
			gid = n
		} else if id, err := secretsLookupGroup(group); err == nil {
			gid = id
		} else {
			return -1, -1, fmt.Errorf("unknown group %q", group)
		}
	}
	return uid, gid, nil
}

func runFileInstall(args []string) int {
	fs := flag.NewFlagSet("file install", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	mode := fs.String("mode", "0644", "destination file mode")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	pos := fs.Args()
	if len(pos) != 2 {
		fmt.Fprintln(os.Stderr, "file install [--mode 0644] <src> <dst>")
		return 2
	}
	raw, err := os.ReadFile(pos[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "file: %v\n", err)
		return 1
	}
	perm := os.FileMode(0644)
	if m, err := parseFileMode(*mode); err == nil {
		perm = m
	}
	if err := fileWriteAtomic(pos[1], bytes.NewReader(raw), perm); err != nil {
		fmt.Fprintf(os.Stderr, "file: %v\n", err)
		return 1
	}
	return 0
}
