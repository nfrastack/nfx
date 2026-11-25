// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import "fmt"

func init() {
	register("version", "print version and exit", "", runVersion)
}

func runVersion(_ []string) int {
	fmt.Printf("nfx %s (%s, %s)\n", Version, buildCommit, BuildTime)
	fmt.Println("Copyright © 2026 Nfrastack <https://nfrastack.com>")
	fmt.Println("Homepage: https://github.com/nfrastack/nfx")
	fmt.Printf("Edition: %s\n", editionLabel())
	fmt.Printf("Supported: %s\n", supportedSummary())
	fmt.Printf("License: %s\n", licenseStatus())
	return 0
}

func licenseStatus() string {
	keys, err := licenseKeys()
	if err != nil {
		return "AGPL-3.0-only (no license keys configured)"
	}
	v, err := verifyLicenseFile("", "", keys)
	if err != nil {
		return "AGPL-3.0-only (no valid supporter license)"
	}
	line := "LicenseRef-NSLv1 (tier " + v.doc.Tier
	if v.doc.ExpiresAt != "" {
		line += ", expires " + v.doc.ExpiresAt
	}
	return line + ")"
}
