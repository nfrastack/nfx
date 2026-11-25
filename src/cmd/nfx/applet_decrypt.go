// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !nfx_runtime

package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/nfrastack/nfx/internal/decrypt"
)

func init() {
	register("decrypt", "decrypt files with X25519 or post-quantum hybrid (ML-KEM) age identities", "", runDecrypt)
}

func runDecrypt(args []string) int {
	fs := flag.NewFlagSet("decrypt", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	idFile := fs.String("identity-file", "", "")
	idEnv := fs.String("identity-env", "", "")
	modeStr := fs.String("mode", "0600", "")
	out := fs.String("o", "", "")
	fs.StringVar(out, "output", "", "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	files := fs.Args()
	if len(files) == 0 {
		fmt.Fprintln(os.Stderr, "decrypt: no input files (usage: nfx decrypt --identity-file F|--identity-env V [-o OUT] [--mode M] FILE.age...)")
		return 2
	}
	if *out != "" && len(files) != 1 {
		fmt.Fprintln(os.Stderr, "decrypt: -o/--output takes a single input file")
		return 2
	}
	if *idFile == "" && *idEnv == "" {
		fmt.Fprintln(os.Stderr, "decrypt: one of --identity-file or --identity-env is required")
		return 2
	}
	mode, err := parseOctalMode(*modeStr, "--mode")
	if err != nil {
		fmt.Fprintf(os.Stderr, "decrypt: %v\n", err)
		return 2
	}
	var raw []byte
	if *idFile != "" {
		raw, err = os.ReadFile(*idFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "decrypt: %v\n", err)
			return 1
		}
	} else {
		raw = []byte(os.Getenv(*idEnv))
		if len(raw) == 0 {
			fmt.Fprintf(os.Stderr, "decrypt: env var %s is empty or unset\n", *idEnv)
			return 1
		}
	}
	ids, err := decrypt.ParseIdentities(raw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "decrypt: %v\n", err)
		return 1
	}
	rc := 0
	for _, f := range files {
		dest := *out
		if dest == "" {
			if !strings.HasSuffix(f, ".age") {
				fmt.Fprintf(os.Stderr, "decrypt: %s: no .age suffix, need -o\n", f)
				rc = 1
				continue
			}
			dest = strings.TrimSuffix(f, ".age")
		}
		if err := decrypt.DecryptFile(f, dest, mode, ids); err != nil {
			fmt.Fprintf(os.Stderr, "decrypt: %v\n", err)
			rc = 1
		}
	}
	return rc
}
