// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// Creates venvs, runs venv python/pip/binaries with correct PATH natively

//go:build !nfx_runtime

package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func init() {
	register("python", "python venvs without shell: venv create, run, pip, exec", "", runPython)
}

func runPython(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: nfx python <venv|run|pip|exec> ...")
		return 2
	}
	switch args[0] {
	case "venv":
		return runPythonVenv(args[1:])
	case "run":
		return runPythonRun(args[1:])
	case "pip":
		return runPythonPip(args[1:])
	case "exec":
		return runPythonExec(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "nfx python: unknown subcommand %q\n", args[0])
		return 2
	}
}

func pythonVenvBin(venv, name string) string {
	return filepath.Join(venv, "bin", name)
}

func venvEnv(venv string) []string {
	bin := filepath.Join(venv, "bin")
	env := os.Environ()
	out := make([]string, 0, len(env)+2)
	pathSet := false
	for _, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			out = append(out, "PATH="+bin+":"+strings.TrimPrefix(kv, "PATH="))
			pathSet = true
		} else if !strings.HasPrefix(kv, "VIRTUAL_ENV=") {
			out = append(out, kv)
		}
	}
	if !pathSet {
		out = append(out, "PATH="+bin+":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	}
	out = append(out, "VIRTUAL_ENV="+venv)
	return out
}

func runPythonVenv(args []string) int {
	fs := flag.NewFlagSet("python venv", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	op := "create"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		op = args[0]
		args = args[1:]
	}
	path := fs.String("path", "", "venv directory (required)")
	python := fs.String("python", "python3", "python binary for -m venv")
	systemSite := fs.Bool("system-site-packages", false, "include system site-packages")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if op != "create" {
		fmt.Fprintf(os.Stderr, "nfx python venv: unknown op %q (want create)\n", op)
		return 2
	}
	if *path == "" {
		fmt.Fprintln(os.Stderr, "nfx python venv create: --path is required")
		return 2
	}
	argv := []string{"-m", "venv"}
	if *systemSite {
		argv = append(argv, "--system-site-packages")
	}
	argv = append(argv, *path)
	cmd := exec.Command(*python, argv...)
	cmd.Stdin = nil
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "nfx python venv create: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "nfx python venv: created %s\n", *path)
	return 0
}

func runPythonRun(args []string) int {
	fs := flag.NewFlagSet("python run", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	venv := fs.String("venv", "", "venv directory (required)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	if *venv == "" || len(rest) == 0 {
		fmt.Fprintln(os.Stderr, "usage: nfx python run --venv DIR -- script.py [args...]")
		return 2
	}
	py := pythonVenvBin(*venv, "python")
	if _, err := os.Stat(py); err != nil {
		fmt.Fprintf(os.Stderr, "nfx python run: no python in %s: %v\n", *venv, err)
		return 1
	}
	cmd := exec.Command(py, rest...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = venvEnv(*venv)
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "nfx python run: %v\n", err)
		return 1
	}
	return 0
}

func runPythonPip(args []string) int {
	fs := flag.NewFlagSet("python pip", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	venv := fs.String("venv", "", "venv directory (required)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	if *venv == "" || len(rest) == 0 {
		fmt.Fprintln(os.Stderr, "usage: nfx python pip --venv DIR -- install ...")
		return 2
	}
	pip := pythonVenvBin(*venv, "pip")
	if _, err := os.Stat(pip); err != nil {
		fmt.Fprintf(os.Stderr, "nfx python pip: no pip in %s: %v\n", *venv, err)
		return 1
	}
	cmd := exec.Command(pip, rest...)
	cmd.Stdin = nil
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = venvEnv(*venv)
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "nfx python pip: %v\n", err)
		return 1
	}
	return 0
}

func runPythonExec(args []string) int {
	fs := flag.NewFlagSet("python exec", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	venv := fs.String("venv", "", "venv directory (required)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	if *venv == "" || len(rest) == 0 {
		fmt.Fprintln(os.Stderr, "usage: nfx python exec --venv DIR -- binary [args...]")
		return 2
	}
	bin := pythonVenvBin(*venv, rest[0])
	if _, err := os.Stat(bin); err != nil {
		fmt.Fprintf(os.Stderr, "nfx python exec: no %s in %s: %v\n", rest[0], *venv, err)
		return 1
	}
	cmd := exec.Command(bin, rest[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = venvEnv(*venv)
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "nfx python exec: %v\n", err)
		return 1
	}
	return 0
}
