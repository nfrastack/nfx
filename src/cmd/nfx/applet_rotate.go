// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nfrastack/nfx/internal/rotate"
)

func init() {
}

func runRotate(args []string) int {
	fs := flag.NewFlagSet("log rotate", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dir := fs.String("dir", rotate.DefaultDir, "fragment directory")
	compat := fs.String("compat-dir", rotate.CompatDir, "fallback fragment dir when --dir is missing/empty")
	conf := fs.String("conf", "/etc/logrotate.conf", "global policy file (empty string disables)")
	keep := fs.Int("keep", -1, "rotated copies to keep")
	compress := fs.Bool("compress", false, "compress rotated copies (gzip, or zstd via --compress-cmd)")
	compressCmd := fs.String("compress-cmd", "", "compression command (e.g. zstd for native zstd, empty = gzip)")
	compressExt := fs.String("compress-ext", "", "compressed file extension (default .gz, or .zst with zstd)")
	noCompress := fs.Bool("no-compress", false, "never compress")
	force := fs.Bool("force", false, "rotate even if state says done today")
	dry := fs.Bool("dry-run", false, "print what would rotate without touching anything")
	statePath := fs.String("state", rotate.DefaultState, "status file")
	reg := fs.Bool("register", false, "write a fragment file (needs --name + --path)")
	regName := fs.String("name", "", "fragment name for --register")
	regPath := fs.String("path", "", "log glob for --register")
	regParser := fs.String("parser", "", "logship parser for --register")
	regUser := fs.String("user", "", "su user for --register (needs --group)")
	regGroup := fs.String("group", "", "su group for --register (needs --user)")
	regForce := fs.Bool("force-overwrite", false, "overwrite existing fragment")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *reg {
		if *regName == "" || *regPath == "" {
			fmt.Fprintln(os.Stderr, "log rotate: --register needs --name and --path")
			return 2
		}
		frag, err := rotate.RegisterFragment(*dir, *regName, *regPath, *regParser, *regUser, *regGroup, -1, nil, *regForce)
		if err != nil {
			fmt.Fprintf(os.Stderr, "log rotate: %v\n", err)
			return 1
		}
		fmt.Printf("registered %s\n", frag)
		return 0
	}

	g := rotate.DefaultGlobal()
	if *conf != "" {
		if _, err := os.Stat(*conf); err == nil {
			var err error
			g, _, err = rotate.ParseGlobal(*conf)
			if err != nil {
				fmt.Fprintf(os.Stderr, "log rotate: %v\n", err)
				return 1
			}
		}
	}
	if *keep >= 0 {
		g.Keep = *keep
	}
	if *compress {
		g.Compress = true
	}
	if *compressCmd != "" {
		g.Compress = true
		g.CompressCmd = *compressCmd
	}
	if *compressExt != "" {
		g.Compress = true
		g.CompressExt = *compressExt
	}
	if *noCompress {
		g.Compress = false
	}

	files := fs.Args()
	if len(files) == 0 {
		files = fragmentFiles(*dir, *compat)
	}
	if len(files) == 0 {
		fmt.Fprintln(os.Stderr, "log rotate: no fragments (usage: nfx log rotate [--dir D] [FILE...])")
		return 1
	}

	var state *rotate.State
	if *statePath != "" && !*dry {
		var err error
		state, err = rotate.LoadState(*statePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "log rotate: state: %v\n", err)
			return 1
		}
	}

	now := time.Now()
	rc := 0
	for _, f := range files {
		stanzas, notices, err := rotate.ParseFragment(f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "log rotate: %s: %v\n", f, err)
			rc = 1
			continue
		}
		for _, n := range notices {
			fmt.Fprintf(os.Stderr, "log rotate: notice: %s\n", n)
		}
		for _, st := range stanzas {
			if *dry {
				fmt.Printf("would rotate %s (from %s)\n", st.Path, st.Source)
				continue
			}
			res, err := rotate.Rotate(st, g, now, *force, state)
			switch {
			case err != nil:
				fmt.Fprintf(os.Stderr, "log rotate: %s: %v\n", res.Path, err)
				rc = 1
			case res.Rotated:
				fmt.Printf("rotated %s (pruned %d)\n", res.Path, res.Pruned)
			default:
				fmt.Printf("skipped %s: %s\n", res.Path, res.Reason)
			}
		}
	}
	return rc
}

func fragmentFiles(dir, compat string) []string {
	if files := listFragments(dir); len(files) > 0 {
		return files
	}
	if compat != "" && compat != dir {
		return listFragments(compat)
	}
	return nil
}

func listFragments(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || e.Name() == ".nfrastack" {
			continue
		}
		out = append(out, filepath.Join(dir, e.Name()))
	}
	return out
}
