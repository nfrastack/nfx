// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !nfx_runtime

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nfrastack/nfx/internal/manifest"
)

func init() {
	registerHidden("shell-init", "export container env for shells", "", runShellInit)
}

func runShellInit(args []string) int {
	fs := flag.NewFlagSet("shell-init", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	quiet := fs.Bool("quiet", false, "skip banner - only print exports")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if !*quiet {
		stamp := "/tmp/.nfx-banner-ts"
		show := true
		if fi, err := os.Stat(stamp); err == nil {
			if time.Since(fi.ModTime()) < 10*time.Minute {
				show = false
			}
		}

		if show {
			if fi, err := os.Stat(filepath.Join(manifest.InitStateDir(), "zzz-container")); err == nil {
				if time.Since(fi.ModTime()) < 10*time.Minute {
					show = false
				}
			}
		}

		if show {
			for _, l := range nfrastackLogo {
				fmt.Fprintln(os.Stderr, l)
			}
			if image := strings.TrimSpace(os.Getenv("IMAGE_NAME")); image != "" {
				line := "Image: " + image
				if v := bootImageVersion(image, os.Getenv("IMAGE_REPO_URL")); v != "" {
					line += " | Version " + v
					if sha := bootImageGitSHA(image, os.Getenv("IMAGE_REPO_URL")); sha != "" {
						line += " (" + sha + ")"
					}
					line += " Type 'image_changelog' for details"
				}
				fmt.Fprintln(os.Stderr, line)
				fmt.Fprintln(os.Stderr, bootstrapModeRow())
				if u := strings.TrimSpace(os.Getenv("IMAGE_REPO_URL")); u != "" {
					fmt.Fprintln(os.Stderr, "Repository/Documentation: "+u)
				}
				fmt.Fprintln(os.Stderr)
				fmt.Fprintln(os.Stderr, "License: MIT - 2026 © Nfrastack | More info: https://www.nfrastack.com")
				fmt.Fprintln(os.Stderr)
				fmt.Fprintln(os.Stderr, "For support, development, updates, and feature request fulfillment, fund my work.")
				fmt.Fprintln(os.Stderr)
			}
			fh, _ := os.OpenFile(stamp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
			if fh != nil {
				fh.Close()
			}
		}
	}

	if promptEnabled() {
		if p := strings.TrimSpace(os.Getenv("CONTAINER_CUSTOM_BASH_PROMPT")); p != "" {
			fmt.Printf("export PS1=%q\n", p)
		} else {
			img := strings.TrimSpace(os.Getenv("IMAGE_NAME"))
			if img == "" {
				img = "nfrastack"
			}
			fmt.Printf("export PS1=%q\n", "["+img+" \\t \\w] $ ")
		}
	}

	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	_, _, _ = manifest.LoadDefaultsDirs([]string{
		"/container/base/defaults",
		"/container/defaults",
	}, env)
	for k, v := range env {
		if !strings.HasPrefix(k, "CONTAINER_") && !strings.HasPrefix(k, "NFX_") {
			continue
		}
		fmt.Printf("export %s=%q\n", k, v)
	}
	fmt.Println(`[ -t 0 ] && [ -t 1 ] && [ -z "${NFX_CONSOLE_ACTIVE:-}" ] && command -v nfx >/dev/null 2>&1 && nfx console --login`)
	_ = filepath.Separator
	return 0
}

func promptEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CONTAINER_ENABLE_CUSTOM_BASH_PROMPT"))) {
	case "false", "no", "0":
		return false
	}
	return true
}
