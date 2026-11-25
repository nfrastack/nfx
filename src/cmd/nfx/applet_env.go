// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// envdir injection then exec

package main

import (
	"flag"
	"fmt"
	"github.com/nfrastack/nfx/internal/manifest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/nfrastack/nfx/internal/environ"
)

func init() {
	aliases["nfx-env"] = "exec env"
}

type dirList []string

func (d *dirList) String() string { return strings.Join(*d, ",") }
func (d *dirList) Set(s string) error {
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			*d = append(*d, p)
		}
	}
	return nil
}

func runEnv(args []string) int {
	fs := flag.NewFlagSet("env", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var dirs dirList
	fs.Var(&dirs, "envdir", "env dir to load (repeatable, csv)")
	clearEnv := fs.Bool("clear", false, "empty env: wipe all but protected vars first")
	prepare := fs.String("prepare-dirs", manifest.StateDir()+"/init,"+manifest.StateDir()+"/run", "comma separated dirs to ensure (empty disables)")
	dry := fs.Bool("dry-run", false, "print resulting environment instead of taking action")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	if len(rest) > 0 && rest[0] == "--" {
		rest = rest[1:]
	}
	if len(dirs) == 0 {
		if len(rest) > 0 && rest[0] == "check" {
			dirs = dirList{}
		} else {
			dirs = dirList{"/run/s6/container_environment", "/run/secrets"}
		}
	}
	if *dry {
		for _, kv := range sortedEnv() {
			fmt.Println(kv)
		}
		return 0
	}
	if *clearEnv {
		environ.Clear(environ.Protected)
	}
	for _, dir := range dirs {
		files, notices, err := environ.LoadDir(dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "env: %v\n", err)
			return 1
		}
		for _, n := range notices {
			if strings.HasSuffix(n, ": missing, skipped") {
				logDebugf("env: notice: %s\n", n)
			} else {
				fmt.Fprintf(os.Stderr, "env: notice: %s\n", n)
			}
		}
		environ.Apply(files)
	}
	if len(rest) > 0 && rest[0] == "check" {
		return runEnvCheck(rest[1:])
	}
	if *prepare != "" {
		if err := environ.Ensure(strings.Split(*prepare, ",")...); err != nil {
			if os.Geteuid() != 0 {
				logDebugf("env: cannot prepare %s, continuing degraded: %v\n", *prepare, err)
			} else {
				logErrorf("env: %v\n", err)
				return 1
			}
		}
	}
	if *dry {
		for _, kv := range sortedEnv() {
			fmt.Println(kv)
		}
		return 0
	}
	if len(rest) == 0 {
		fmt.Fprintln(os.Stderr, "env: missing command (usage: nfx env [--envdir D] [--clear] -- cmd [args...])")
		return 2
	}
	path, err := resolveExec(rest[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "env: %v\n", err)
		return 127
	}
	argv := append([]string{filepath.Base(path)}, rest[1:]...)
	if err := syscall.Exec(path, argv, os.Environ()); err != nil {
		fmt.Fprintf(os.Stderr, "env: exec: %v\n", err)
		return 127
	}
	return 0
}

func sortedEnv() []string {
	env := os.Environ()
	sort.Strings(env)
	return env
}

func resolveExec(name string) (string, error) {
	if strings.ContainsRune(name, '/') {
		return name, nil
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return path, nil
}
