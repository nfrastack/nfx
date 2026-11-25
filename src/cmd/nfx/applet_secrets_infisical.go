// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// fetch secrets from infisical backends into files

//go:build !nfx_runtime

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func runSecretsInfisical(args []string) int {
	fs := flag.NewFlagSet("infisical", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if !isTrueWord(getenv("INFISICAL_CREATE_ENV")) {
		return 0
	}
	required := map[string]string{
		"INFISICAL_TOKEN": "Token to open Secrets Vault",
	}
	for k, what := range required {
		if getenv(k) == "" {
			fmt.Fprintf(os.Stderr, "secrets: %s is not set (%s)\n", k, what)
			return 1
		}
	}
	dir := getenv("INFISICAL_SECRETS_PATH")
	name := getenv("INFISICAL_SECRETS_FILE")
	if dir == "" || name == "" {
		fmt.Fprintln(os.Stderr, "secrets: INFISICAL_SECRETS_PATH and INFISICAL_SECRETS_FILE are required")
		return 1
	}
	dest := filepath.Join(dir, name)
	if err := os.MkdirAll(dir, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "secrets: %v\n", err)
		return 1
	}
	domain := getenv("INFISICAL_API_URL")
	cliArgs := []string{"run", "env"}
	if domain != "" {
		cliArgs = []string{"--domain", domain, "run", "env"}
	}
	raw, err := execRunner("infisical", os.Environ(), cliArgs...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "secrets: infisical run env failed for %s\n", dest)
		return 1
	}
	if err := writeSecretFile(dest, string(raw),
		getenv("INFISICAL_SECRETS_USER"), getenv("INFISICAL_SECRETS_GROUP"),
		getenv("INFISICAL_SECRETS_PERMISSIONS")); err != nil {
		fmt.Fprintf(os.Stderr, "secrets: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "secrets: wrote %s via infisical\n", dest)
	return 0
}

func isTrueWord(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "yes", "1", "on":
		return true
	}
	return false
}
