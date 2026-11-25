// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !nfx_runtime

package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/nfrastack/nfx/internal/build"
)

func init() {
	register("build", "container build: check-modules, lint, sbom, repo, package, log", "", runBuild)
}

func runBuild(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "build: check-modules|lint|sbom|repo|package|log|assets|src")
		return 2
	}
	if args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprintln(os.Stderr, "build: check-modules|lint|sbom|repo|package|log|assets|src|image")
		return 2
	}
	switch args[0] {
	case "check-modules":
		return runBuildCheckModules(args[1:])
	case "lint":
		return runBuildLint(args[1:])
	case "sbom":
		return runSBOM(args[1:])
	case "log":
		return runBuildLog(args[1:])
	case "repo":
		return runRepo(args[1:])
	case "package":
		return runPackage(args[1:])
	case "assets", "src":
		return runBuildAssets(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "build: unknown subcommand %q\n", args[0])
		return 2
	}
}

func runBuildCheckModules(args []string) int {
	fs := flag.NewFlagSet("build check-modules", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	modules := fs.String("modules", "", "IMAGE_MODULES comma-separated list (or first positional arg)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	list := *modules
	if list == "" && fs.NArg() > 0 {
		list = fs.Arg(0)
	}
	if list == "" {
		fmt.Fprintln(os.Stderr, "build check-modules [--modules LIST | LIST]")
		return 2
	}
	specs, errs := build.ParseModules(list)
	for _, err := range errs {
		fmt.Fprintf(os.Stderr, "build: %v\n", err)
	}
	if len(errs) > 0 {
		return 1
	}
	for _, s := range specs {
		state := "-"
		if s.Enable {
			state = "+"
		}
		if s.Git {
			fmt.Printf("%s%s url=%s ref=%s subpath=%s\n", state, s.Name, s.GitURL, s.Ref, s.Subpath)
		} else {
			fmt.Printf("%s%s\n", state, s.Name)
		}
	}
	return 0
}

func runBuildLint(args []string) int {
	fs := flag.NewFlagSet("build lint", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	base := fs.String("base", "", "container-base rootfs dir")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	dir := *base
	if dir == "" && fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	if dir == "" {
		fmt.Fprintln(os.Stderr, "build lint [--base DIR | DIR]")
		return 2
	}
	unresolved, err := build.LintBase(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "build: lint: %v\n", err)
		return 1
	}
	for _, u := range unresolved {
		fmt.Fprintf(os.Stderr, "build: unresolved call %s (first seen at %s)\n", u.Name, u.Site)
	}
	if len(unresolved) > 0 {
		return 1
	}
	fmt.Println("build: all call() sites resolve")
	return 0
}
