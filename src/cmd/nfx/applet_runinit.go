// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

func runInit(args []string) int {
	fs := flag.NewFlagSet("run-init", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	stage := fs.String("stage", "", "stage name for timing output (default: basename of command)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	if len(rest) > 0 && rest[0] == "--" {
		rest = rest[1:]
	}
	if len(rest) == 0 {
		fmt.Fprintln(os.Stderr, "run-init: missing command (usage: run-init --stage NAME -- cmd [args...])")
		fs.Usage()
		return 2
	}
	name := *stage
	if name == "" {
		name = filepath.Base(rest[0])
	}
	start := time.Now()
	code := execPassthrough(rest[0], rest[1:])
	logTracef("nfx run-init: stage=%s exit=%d elapsed=%s\n",
		name, code, time.Since(start).Truncate(time.Millisecond))
	return code
}

func execPassthrough(name string, args []string) int {
	cmd := exec.Command(name, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		logErrorf("run-init: %v\n", err)
		return 127
	}
	return 0
}
