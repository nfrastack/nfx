// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// image lifecycle: harden, manifest, init.
// syntax: nfx container <harden|manifest|init>

//go:build !nfx_runtime

package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/nfrastack/nfx/internal/container"
	"github.com/nfrastack/nfx/internal/manifest"
	"github.com/nfrastack/nfx/internal/supervise"
)

func init() {
	register("container", "container image lifecycle tools (init, harden, manifest)", "", runContainer)
}

func runContainer(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "container: harden|manifest|init")
		return 2
	}
	switch args[0] {
	case "harden":
		return runContainerHarden(args[1:])
	case "manifest":
		return runContainerManifest(args[1:])
	case "init":
		return runContainerInit(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "container: unknown subcommand %q\n", args[0])
		return 2
	}
}

func runContainerHarden(args []string) int {
	fs := flag.NewFlagSet("container harden", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	keep := fs.String("keep", "", "packages to spare (csv)")
	rm := fs.String("rm", "", "extra root relative paths to delete (csv)")
	keepShells := fs.Bool("keep-shells", false, "skip the 700 shell lock")
	noPrune := fs.Bool("no-prune-modules", false, "skip CONTAINER_ENABLE_* tree pruning")
	dryRun := fs.Bool("dry-run", false, "print actions without changing anything")
	root := fs.String("root", "/", "filesystem root to harden")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "container harden: unexpected args %q\n", fs.Args())
		return 2
	}
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	err := container.Harden(container.Options{
		Enable:     true,
		Root:       *root,
		Env:        env,
		KeepPkgs:   splitCSV(*keep),
		ExtraRM:    splitCSV(*rm),
		KeepShells: *keepShells,
		NoPrune:    *noPrune,
		DryRun:     *dryRun,
		Log: func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "harden: "+format+"\n", args...)
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "container harden: %v\n", err)
		return 1
	}
	return 0
}

func runContainerManifest(args []string) int {
	fs := flag.NewFlagSet("container manifest", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	defs := fs.String("defaults", "", "defaults dir(s) to load before resolving (comma separated lexical)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "container manifest DIR [--defaults DIR,...]  (validates DIR/service.nfx)")
		return 2
	}
	dir := fs.Arg(0)
	id := dir
	if i := len(id); i > 0 {
		id = strings.TrimSuffix(id, "/")
		if j := strings.LastIndex(id, "/"); j >= 0 {
			id = id[j+1:]
		}
	}
	mp := dir + "/service.nfx"
	data, err := os.ReadFile(mp)
	if err != nil {
		fmt.Fprintf(os.Stderr, "container manifest: %v\n", err)
		return 1
	}
	f, err := manifest.Parse(data)
	if err != nil {
		fmt.Fprintf(os.Stderr, "container manifest: %s: %v\n", mp, err)
		return 1
	}
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	var defDirs []string
	for _, d := range strings.Split(*defs, ",") {
		if strings.TrimSpace(d) != "" {
			defDirs = append(defDirs, strings.TrimSpace(d))
		}
	}
	warns, notes, _ := manifest.LoadDefaultsDirs(defDirs, env)
	for _, w := range warns {
		fmt.Fprintf(os.Stderr, "container manifest: defaults warning: %s\n", w)
	}
	for _, n := range notes {
		fmt.Fprintf(os.Stderr, "container manifest: defaults note: %s\n", n)
	}
	r, err := manifest.Resolve(f, env)
	if err != nil {
		fmt.Fprintf(os.Stderr, "container manifest: %s: %v\n", mp, err)
		return 1
	}
	name := r.Name
	if name == "" {
		name = supervise.ShortID(id)
	}
	fmt.Printf("service: %s\n", id)
	fmt.Printf("banner: [STARTING] %s\n", manifest.BannerExtra(name, r.Version, r.VersionExtra))
	if r.Dir != "" {
		fmt.Printf("dir: %s\n", r.Dir)
	}
	for _, w := range r.Warnings {
		fmt.Printf("warning: %s\n", w)
	}
	if len(r.AppliedIf) > 0 {
		fmt.Printf("conditionals: %s\n", strings.Join(r.AppliedIf, ", "))
	}
	fmt.Printf("exec: nfx %s\n", strings.Join(manifest.ExecArgv(supervise.ShortID(id), r), " "))
	if r.Restart.Present {
		p := r.Restart
		forever := "file"
		if p.ForeverSet {
			forever = fmt.Sprintf("%v", p.Forever)
		}
		fmt.Printf("restart: restarts=%d forever=%s burst=%d/%s min-uptime=%s backoff=%s/%s fatal-exits=%v\n",
			p.Restarts, forever, p.Burst, p.Window, p.MinUptime, p.Backoff, p.BackoffMax, p.FatalExits)
		if p.FatalMessage != "" {
			fmt.Printf("on-fatal-message: %s\n", p.FatalMessage)
		}
	}
	if len(r.Env) > 0 {
		fmt.Println("env:")
		for _, p := range r.Env {
			fmt.Printf("  %s=%s\n", p.Key, p.Value)
		}
	}
	return 0
}

func runContainerInit(args []string) int {
	fs := flag.NewFlagSet("container init", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	defs := fs.String("defaults", "", "defaults dir(s) to load before planning (comma separated top level files)")
	showTiers := fs.Bool("show-tiers", false, "list loop steps with their resolved variant")
	run := fs.Bool("run", false, "execute instead of dry-run")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "container init DIR|FILE [--defaults DIR,...] [--show-tiers] [--run]")
		return 2
	}
	dir := fs.Arg(0)
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	var defDirs []string
	for _, d := range strings.Split(*defs, ",") {
		if strings.TrimSpace(d) != "" {
			defDirs = append(defDirs, strings.TrimSpace(d))
		}
	}
	warns, notes, _ := manifest.LoadDefaultsDirs(defDirs, env)
	for _, w := range warns {
		fmt.Fprintf(os.Stderr, "container init: defaults warning: %s\n", w)
	}
	for _, n := range notes {
		fmt.Fprintf(os.Stderr, "container init: defaults note: %s\n", n)
	}
	var files []string
	if st, err := os.Stat(dir); err != nil {
		fmt.Fprintf(os.Stderr, "container init: %v\n", err)
		return 99
	} else if !st.IsDir() {
		if !strings.HasSuffix(dir, ".nfx") {
			fmt.Fprintf(os.Stderr, "container init: not a .nfx file: %s\n", dir)
			return 99
		}
		files = []string{dir}
	} else {
		entries, err := os.ReadDir(dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "container init: %v\n", err)
			return 99
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".nfx") {
				files = append(files, dir+"/"+e.Name())
			}
		}
		if len(files) == 0 {
			fmt.Fprintf(os.Stderr, "container init: no .nfx in %s\n", dir)
			return 99
		}
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "container init: %v\n", err)
			return 99
		}
		f, err := manifest.ParseInit(data)
		if err != nil {
			fmt.Fprintf(os.Stderr, "container init: %s: %v\n", path, err)
			return 99
		}
		if err := manifest.ValidateInit(f); err != nil {
			fmt.Fprintf(os.Stderr, "container init: %s: %v\n", path, err)
			return 99
		}
		if err := manifest.CheckFields(f); err != nil {
			fmt.Fprintf(os.Stderr, "container init: %s: %v\n", path, err)
			return 99
		}
		if *showTiers {
			var walk func(st *manifest.InitStep)
			walk = func(st *manifest.InitStep) {
				if st.Loop != nil {
					tier := "community"
					if st.Loop.Alt {
						tier = "supporter"
					}
					fmt.Printf("%s %s: %s (%s)\n", path, st.ID, tier, st.Loop.From)
				}
				for _, b := range st.Body {
					walk(b)
				}
			}
			for _, st := range f.Steps {
				walk(st)
			}
		}
		if *run {
			if _, err := manifest.RunInitFile(path, manifest.InitOptions{Env: env, Out: os.Stdout}); err != nil {
				fmt.Fprintf(os.Stderr, "container init: %s: %v\n", path, err)
				return 1
			}
		} else {
			if _, err := manifest.RunInitFile(path, manifest.InitOptions{Env: env, Out: os.Stdout, DryRun: true}); err != nil {
				fmt.Fprintf(os.Stderr, "container init: %s: %v\n", path, err)
				return 99
			}
		}
	}
	return 0
}
