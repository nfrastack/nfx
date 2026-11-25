// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"

	"github.com/nfrastack/nfx/internal/license"
)

func init() {
	register("version", "print version and exit", "", runVersion)
}

func runVersion(_ []string) int {
	fmt.Printf("nfx %s (%s, %s)\n", Version, buildCommit, BuildTime)
	fmt.Println("Copyright © 2026 Nfrastack <https://nfrastack.com>")
	fmt.Println("Homepage: https://github.com/nfrastack/nfx")
	fmt.Printf("License: %s\n", licenseStatus())
	return 0
}

func licenseStatus() string {
	keys, err := license.TrustStore()
	if err != nil {
		return "AGPL-3.0-only"
	}
	verified, _ := license.LoadBundleWithKeys(keys)
	if len(verified) == 0 {
		return "AGPL-3.0-only"
	}
	v := verified[0]
	line := "LicenseRef-NSLv1 (tier " + v.Doc.Tier
	if v.Doc.ExpiresAt != "" {
		line += ", expires " + v.Doc.ExpiresAt
	}
	return line + ")"
}
