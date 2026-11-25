// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// syntax: <base64url(payload)>.<base64url(sig)>, ed25519

package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nfrastack/nfx/internal/license"
)

func init() {
	register("license", "license tools: show, check, features", "", runLicense)
}

func runLicense(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "license: show|check|features")
		return 2
	}
	switch args[0] {
	case "show":
		return runLicenseShow(args[1:])
	case "check":
		return runLicenseCheck(args[1:])
	case "features":
		return runLicenseFeatures(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "license: unknown subcommand %q\n", args[0])
		return 2
	}
}

func printLicense(v *license.Verified) {
	d := v.Doc
	fmt.Printf("customer: %s <%s>\n", d.Customer.Name, d.Customer.Email)
	if d.Customer.OrgID != "" {
		fmt.Printf("org: %s\n", d.Customer.OrgID)
	}
	fmt.Printf("tier: %s\n", d.Tier)
	fmt.Printf("tool: %s\n", d.Tool)
	fmt.Printf("key: %s", d.KeyID)
	if d.LicenseID != "" {
		fmt.Printf(" license: %s", d.LicenseID)
	}
	fmt.Println()
	fmt.Printf("features: %s\n", strings.Join(d.Features, ","))
	if d.Limits != nil {
		parts := []string{}
		if d.Limits.MaxJobs != nil {
			parts = append(parts, fmt.Sprintf("max_jobs=%d", *d.Limits.MaxJobs))
		}
		if d.Limits.MaxInstances != nil {
			parts = append(parts, fmt.Sprintf("max_instances=%d", *d.Limits.MaxInstances))
		}
		if len(parts) > 0 {
			fmt.Printf("limits: %s\n", strings.Join(parts, " "))
		}
	}
	exp, _ := time.Parse(time.RFC3339, d.ExpiresAt)
	days := int(time.Until(exp).Hours() / 24)
	fmt.Printf("expires: %s (%d days left)\n", d.ExpiresAt, days)
	fmt.Printf("source: %s\n", v.Source)
}

func runLicenseShow(args []string) int {
	fs := flag.NewFlagSet("license show", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	file := fs.String("file", "", "read this license instead of resolving")
	keysFile := fs.String("keys", "", "JSON key map file (else baked/env keys)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	keys, err := licenseKeysFromFlag(*keysFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "license: %v\n", err)
		return 1
	}
	if strings.TrimSpace(*file) != "" {
		v, err := license.LoadOneWithKeys(keys, strings.TrimSpace(*file))
		if err != nil {
			fmt.Fprintf(os.Stderr, "license: invalid: %v\n", err)
			return 1
		}
		printLicense(v)
		return 0
	}
	verified, warns := license.LoadBundleWithKeys(keys)
	for _, w := range warns {
		fmt.Fprintf(os.Stderr, "license: warning: %s\n", w)
	}
	if len(verified) == 0 {
		fmt.Fprintln(os.Stderr, "license: no valid license found")
		return 1
	}
	printLicense(verified[0])
	return 0
}

func licenseKeysFromFlag(path string) (map[string][]byte, error) {
	if strings.TrimSpace(path) != "" {
		raw, err := os.ReadFile(strings.TrimSpace(path))
		if err != nil {
			return nil, err
		}
		return license.ParseKeys(raw)
	}
	return license.TrustStore()
}

func runLicenseCheck(args []string) int {
	fs := flag.NewFlagSet("license check", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	file := fs.String("file", "", "read this license instead of resolving")
	keysFile := fs.String("keys", "", "JSON key map file (else $NFX_LICENSE_KEYS_FILE / $NFX_LICENSE_KEYS)")
	tool := fs.String("tool", "", "require license tool to match (default: $IMAGE_NAME basename)")
	warnDays := fs.Int("warn-days", 30, "exit 2 when expiring within this many days")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	feature := ""
	if fs.NArg() > 0 {
		feature = fs.Arg(0)
	}
	expect := strings.TrimSpace(*tool)
	if expect == "" {
		if img := strings.TrimSpace(os.Getenv("IMAGE_NAME")); img != "" {
			parts := strings.Split(img, "/")
			expect = parts[len(parts)-1]
		}
	}
	keys, err := licenseKeysFromFlag(*keysFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "license: %v\n", err)
		return 1
	}
	var granted *license.Verified
	if strings.TrimSpace(*file) != "" {
		one, err := license.LoadOneWithKeys(keys, strings.TrimSpace(*file))
		if err != nil {
			fmt.Fprintf(os.Stderr, "license: invalid: %v\n", err)
			return 1
		}
		if !license.Grants(&one.Doc, expect, feature) {
			fmt.Fprintf(os.Stderr, "license: feature %q not granted (tier %q)\n", feature, one.Doc.Tier)
			return 1
		}
		granted = one
	} else {
		verified, warns := license.LoadBundleWithKeys(keys)
		for _, w := range warns {
			fmt.Fprintf(os.Stderr, "license: warning: %s\n", w)
		}
		for _, v := range verified {
			if license.Grants(&v.Doc, expect, feature) {
				granted = v
				break
			}
		}
		if granted == nil {
			if feature == "" {
				fmt.Fprintln(os.Stderr, "license: invalid")
			} else {
				fmt.Fprintf(os.Stderr, "license: feature %q not granted\n", feature)
			}
			return 1
		}
	}
	exp, _ := time.Parse(time.RFC3339, granted.Doc.ExpiresAt)
	left := time.Until(exp)
	if feature == "" {
		fmt.Printf("license: valid (tier %s)\n", granted.Doc.Tier)
	} else {
		fmt.Printf("license: feature %q granted (tier %s)\n", feature, granted.Doc.Tier)
	}
	if left < time.Duration(*warnDays)*24*time.Hour {
		fmt.Fprintf(os.Stderr, "license: expiring within %d days\n", *warnDays)
		return 2
	}
	return 0
}

func runLicenseFeatures(args []string) int {
	fs := flag.NewFlagSet("license features", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	keysFile := fs.String("keys", "", "JSON key map file (else baked/env keys)")
	product := fs.String("product", "", "product scope (default: $IMAGE_NAME)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	keys, err := licenseKeysFromFlag(*keysFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "license: %v\n", err)
		return 1
	}
	prod := strings.TrimSpace(*product)
	if prod == "" {
		prod = license.ProductFromEnv()
	}
	verified, _ := license.LoadBundleWithKeys(keys)
	ent := license.EntitlementsForProduct(verified, prod)

	if prod != "" {
		fmt.Printf("product: %s\n", prod)
		fmt.Printf("lineage: %s\n", strings.Join(license.ProductLineage(prod), " -> "))
	} else {
		fmt.Printf("product: (none - all licenses count)\n")
	}
	fmt.Printf("licenses: %d granting\n\n", len(ent.Sources))

	granted := 0
	for _, f := range license.Features() {
		if !ent.Allows(f.ID) {
			continue
		}
		granted++
		fmt.Printf("%-28s %s\n", f.ID, f.Summary)
	}
	if granted == 0 {
		fmt.Println("no features granted")
	}
	return 0
}
