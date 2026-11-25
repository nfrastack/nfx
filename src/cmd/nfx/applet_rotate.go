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
	"time"

	"github.com/nfrastack/nfx/internal/rotate"
)

func init() {
}

func runRotate(args []string) int {
	fs := flag.NewFlagSet("log rotate", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dir := fs.String("dir", rotate.DefaultDir, "fragment directory")
	conf := fs.String("conf", "", "global policy file (empty disables, fragments only)")
	keep := fs.Int("keep", -1, "rotated copies to keep")
	compress := fs.Bool("compress", false, "compress rotated copies (gzip, or zstd via --compress-cmd)")
	compressCmd := fs.String("compress-cmd", "", "compression command (e.g. zstd for native zstd, empty = gzip)")
	compressExt := fs.String("compress-ext", "", "compressed file extension (default .gz, or .zst with zstd)")
	noCompress := fs.Bool("no-compress", false, "never compress")
	force := fs.Bool("force", false, "rotate even if state says done today")
	dry := fs.Bool("dry-run", false, "print what would rotate without touching anything")
	writePolicy := fs.String("write-policy", "", "write resolved policy from CONTAINER_LOGROTATE_* to PATH and exit")
	statePath := fs.String("state", rotate.DefaultState, "status file")
	status := fs.Bool("status", false, "show rotation state and exit")
	dateSuffix := fs.String("date-suffix", "now", "date suffix for rotated files: now|previous")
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
	if *status {
		return rotateStatus(*dir, *statePath)
	}
	if *writePolicy != "" {
		g, notices := rotate.PolicyFromEnv(os.Getenv)
		for _, n := range notices {
			fmt.Fprintf(os.Stderr, "log rotate: warning: %s\n", n)
		}
		if err := g.WriteFile(*writePolicy); err != nil {
			fmt.Fprintf(os.Stderr, "log rotate: %v\n", err)
			return 1
		}
		logDebugf("[container] wrote %s\n", *writePolicy)
		return 0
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
		logDebugf("[container] registered %s\n", frag)
		return 0
	}

	g := rotate.DefaultGlobal()
	switch strings.ToLower(strings.TrimSpace(*dateSuffix)) {
	case "", "now":
	case "previous", "prev", "yesterday":
		g.PrevSuffix = true
	default:
		fmt.Fprintf(os.Stderr, "log rotate: bad --date-suffix %q (want now|previous)\n", *dateSuffix)
		return 2
	}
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
		files = fragmentFiles(*dir)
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

func fragmentFiles(dir string) []string {
	return listFragments(dir)
}

func listFragments(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.Type().IsRegular() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		out = append(out, filepath.Join(dir, e.Name()))
	}
	return out
}

func rotateStatus(dir, statePath string) int {
	files := listFragments(dir)
	if len(files) == 0 {
		fmt.Fprintf(os.Stderr, "log rotate: no fragments in %s\n", dir)
		return 1
	}
	st, err := rotate.LoadState(statePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "log rotate: state: %v\n", err)
		return 1
	}
	entries := st.Entries()
	now := time.Now()
	rc := 0
	for _, f := range files {
		stanzas, _, err := rotate.ParseFragment(f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "log rotate: %s: %v\n", f, err)
			rc = 1
			continue
		}
		for _, s := range stanzas {
			last := entries[s.Path]
			if last == "" {
				last = "-"
			}
			state := "due"
			if st.DoneToday(s.Path, now) {
				state = "done today"
			}
			size := int64(-1)
			if matches, _ := filepath.Glob(s.Path); len(matches) > 0 {
				if fi, err := os.Stat(matches[0]); err == nil {
					size = fi.Size()
				}
			}
			su := ""
			if s.User != "" {
				su = fmt.Sprintf(" su=%s:%s", s.User, s.Group)
			}
			fmt.Printf("%-40s last=%-12s %-10s size=%d%s\n", s.Path, last, state, size, su)
		}
	}
	return rc
}
