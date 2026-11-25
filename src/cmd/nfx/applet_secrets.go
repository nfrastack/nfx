// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// fetch secrets from openbao|infisical backends into files

//go:build !nfx_runtime

package main

import (
	"flag"
	"fmt"
	"os"
)

func init() {
	register("secrets", "fetch secrets from backends", "", runSecrets)
}

var execRunner = defaultExecRunner

func runSecrets(args []string) int {
	if len(args) == 0 {
		secretsUsage()
		return 2
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "openbao":
		return runSecretsOpenBao(rest)
	case "infisical":
		return runSecretsInfisical(rest)
	case "fetch":
		return runSecretsFetch(rest)
	case "-h", "--help", "help":
		secretsUsage()
		return 0
	case "-V", "--version", "version":
		fmt.Printf("secrets %s (%s)\n", Version, BuildTime)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "secrets: unknown command %q\n\n", cmd)
		secretsUsage()
		return 2
	}
}

func secretsUsage() {
	fmt.Fprint(os.Stderr, `secrets - downstream secret fetchers (nfx applet)

Usage:
  nfx secrets <command> [args...]

Commands:
  fetch --backend openbao|infisical
                                fetch configured secrets
  openbao                       fetch from OpenBao/Vault (SECRET_* env)
  infisical                     fetch via infisical CLI (INFISICAL_* env)
`)
}

func runSecretsFetch(args []string) int {
	fs := flag.NewFlagSet("fetch", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	backend := fs.String("backend", "", "openbao|vault|bao|infisical (required)")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	switch *backend {
	case "openbao", "vault", "bao":
		return runSecretsOpenBao(fs.Args())
	case "infisical":
		return runSecretsInfisical(fs.Args())
	case "":
		fmt.Fprintln(os.Stderr, "secrets fetch: --backend is required")
		return 2
	default:
		fmt.Fprintf(os.Stderr, "secrets fetch: unknown backend %q\n", *backend)
		return 2
	}
}
