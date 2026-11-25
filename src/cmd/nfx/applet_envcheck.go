// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"strings"
)

func init() {
}

func runEnvCheck(args []string) int {
	fs := flag.NewFlagSet("env check", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	example := fs.String("file", "", "read required names from example file (VAR=val or bare VAR per line)")
	allowEmpty := fs.Bool("allow-empty", false, "only require vars to be set - empty is fine")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	var names []string
	if *example != "" {
		f, err := os.Open(*example)
		if err != nil {
			fmt.Fprintf(os.Stderr, "env: %v\n", err)
			return 1
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if strings.HasPrefix(line, "export ") {
				line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
			}
			name := line
			if i := strings.IndexAny(line, "= \t"); i >= 0 {
				name = line[:i]
			}
			name = strings.TrimSpace(name)
			if name != "" {
				names = append(names, name)
			}
		}
		f.Close()
		if err := sc.Err(); err != nil {
			fmt.Fprintf(os.Stderr, "env: %v\n", err)
			return 1
		}
	}
	names = append(names, fs.Args()...)
	if len(names) == 0 {
		fmt.Fprintln(os.Stderr, "env check [--file example] [--allow-empty] [VAR...]")
		return 2
	}
	seen := map[string]bool{}
	var missing, empty []string
	for _, n := range names {
		if seen[n] {
			continue
		}
		seen[n] = true
		v, ok := os.LookupEnv(n)
		if !ok {
			missing = append(missing, n)
		} else if !*allowEmpty && v == "" {
			empty = append(empty, n)
		}
	}
	for _, n := range missing {
		fmt.Fprintf(os.Stderr, "env: missing: %s\n", n)
	}
	for _, n := range empty {
		fmt.Fprintf(os.Stderr, "env: empty: %s\n", n)
	}
	if len(missing)+len(empty) > 0 {
		fmt.Fprintf(os.Stderr, "env: %d missing, %d empty\n", len(missing), len(empty))
		return 1
	}
	fmt.Printf("env: ok (%d vars)\n", len(names))
	return 0
}
