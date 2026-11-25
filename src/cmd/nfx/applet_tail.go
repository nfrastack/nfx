// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func init() {
	register("tail", "print the last lines of files and optionally follow them", "", runTail)
}

type tailFile struct {
	path  string
	label string
	off   int64
	ino   uint64
	rest  string
}

func expandTailShorthand(args []string) []string {
	valueFlags := map[string]bool{
		"n": true, "lines": true, "poll": true, "prefix": true,
	}
	out := make([]string, 0, len(args)+2)
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			out = append(out, args[i:]...)
			break
		}
		if len(a) < 2 || a[0] != '-' {
			out = append(out, args[i:]...)
			break
		}
		name := tailFlagName(a)
		if !strings.ContainsRune(a, '=') && valueFlags[name] {
			out = append(out, a)
			if i+1 < len(args) {
				out = append(out, args[i+1])
				i++
			}
			continue
		}
		if expanded, ok := tailLegacyNumeric(a); ok {
			out = append(out, expanded...)
			continue
		}
		out = append(out, a)
	}
	return out
}

func tailFlagName(a string) string {
	name := strings.TrimLeft(a, "-")
	if i := strings.IndexByte(name, '='); i >= 0 {
		name = name[:i]
	}
	return name
}

func tailLegacyNumeric(a string) ([]string, bool) {
	if len(a) < 2 || a[0] != '-' || a[1] == '-' {
		return nil, false
	}
	rest := a[1:]
	follow := false
	if strings.HasSuffix(rest, "f") {
		follow = true
		rest = rest[:len(rest)-1]
	}
	if rest == "" || !tailAllDigits(rest) {
		return nil, false
	}
	expanded := []string{"-n", rest}
	if follow {
		expanded = append(expanded, "-f")
	}
	return expanded, true
}

func tailAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func runTail(args []string) int {
	fs := flag.NewFlagSet("tail", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	lines := fs.Int("n", 10, "print the last N lines of each file (also -NUMBER, e.g. -45)")
	fs.IntVar(lines, "lines", 10, "alias for -n")
	follow := fs.Bool("f", false, "follow the files as they grow")
	fs.BoolVar(follow, "follow", false, "alias for -f")
	poll := fs.Duration("poll", time.Second, "poll interval while following")
	prefixMode := fs.String("prefix", "", "line prefix: name (basename), path (full path), none (default: name for multiple files, none for one)")
	args = expandTailShorthand(args)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	prefixSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "prefix" {
			prefixSet = true
		}
	})
	if prefixSet && *prefixMode != "name" && *prefixMode != "path" && *prefixMode != "none" {
		fmt.Fprintln(os.Stderr, "tail: --prefix must be name, path or none")
		return 2
	}
	if *lines < 0 {
		*lines = 0
	}
	patterns := fs.Args()
	if len(patterns) == 0 {
		fmt.Fprintln(os.Stderr, "tail [-n N | -N] [-f] [--poll 1s] [--prefix name|path|none] PATH...")
		return 2
	}
	if !prefixSet {
		*prefixMode = "none"
		if len(patterns) > 1 {
			*prefixMode = "name"
		} else if matches, _ := filepath.Glob(patterns[0]); len(matches) > 1 {
			*prefixMode = "name"
		}
	}
	files := map[string]*tailFile{}
	var order []*tailFile
	emit := func(f *tailFile, line string) {
		if f.label != "" {
			fmt.Printf("[%s] %s\n", f.label, line)
			return
		}
		fmt.Println(line)
	}
	add := func(p string, initial bool) {
		matches, _ := filepath.Glob(p)
		if len(matches) == 0 {
			if strings.ContainsAny(p, "*?[") {
				return
			}
			matches = []string{p}
		}
		for _, m := range matches {
			if _, ok := files[m]; ok {
				continue
			}
			label := ""
			switch *prefixMode {
			case "name":
				label = filepath.Base(m)
			case "path":
				label = m
			}
			f := &tailFile{path: m, label: label}
			files[m] = f
			order = append(order, f)
			st, err := os.Stat(m)
			if err != nil {
				continue
			}
			f.ino = inodeOf(st)
			if initial {
				printLastLines(f, *lines, emit)
			}
			f.off = st.Size()
		}
	}
	for _, p := range patterns {
		add(p, true)
	}
	if !*follow {
		return 0
	}
	if *poll < 100*time.Millisecond {
		*poll = 100 * time.Millisecond
	}
	for {
		for _, p := range patterns {
			add(p, false)
		}
		for _, f := range order {
			st, err := os.Stat(f.path)
			if err != nil {
				continue
			}
			ino := inodeOf(st)
			if f.ino != 0 && (ino != f.ino || st.Size() < f.off) {
				f.off = 0
				f.rest = ""
			}
			f.ino = ino
			if st.Size() <= f.off {
				continue
			}
			fh, err := os.Open(f.path)
			if err != nil {
				continue
			}
			if _, err := fh.Seek(f.off, io.SeekStart); err == nil {
				data, _ := io.ReadAll(fh)
				f.off += int64(len(data))
				chunk := f.rest + string(data)
				f.rest = ""
				parts := strings.Split(chunk, "\n")
				if !strings.HasSuffix(chunk, "\n") {
					f.rest = parts[len(parts)-1]
					parts = parts[:len(parts)-1]
				}
				for _, ln := range parts {
					if ln != "" {
						emit(f, ln)
					}
				}
			}
			fh.Close()
		}
		time.Sleep(*poll)
	}
}

// printLastLines emits the final n lines of f, keeping blank lines out the
// same way the follow path does.
func printLastLines(f *tailFile, n int, emit func(*tailFile, string)) {
	if n == 0 {
		return
	}
	fh, err := os.Open(f.path)
	if err != nil {
		return
	}
	defer fh.Close()
	// Ring buffer keeps memory bounded for very large files.
	ring := make([]string, n)
	count := 0
	var rest string
	buf := make([]byte, 64*1024)
	for {
		r, err := fh.Read(buf)
		if r > 0 {
			chunk := rest + string(buf[:r])
			rest = ""
			parts := strings.Split(chunk, "\n")
			rest = parts[len(parts)-1]
			for _, ln := range parts[:len(parts)-1] {
				ring[count%n] = ln
				count++
			}
		}
		if err != nil {
			break
		}
	}
	if rest != "" {
		ring[count%n] = rest
		count++
	}
	start := 0
	if count > n {
		start = count - n
	}
	for i := start; i < count; i++ {
		if ln := ring[i%n]; ln != "" {
			emit(f, ln)
		}
	}
}

func inodeOf(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Ino
	}
	return 0
}
