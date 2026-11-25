// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// hidden meta applets used for multicall dispatch between sibling binaries

package main

import "fmt"

func init() {
	registerHidden("__applets", "", "", runMetaApplets)
	registerHidden("__probe", "", "", runMetaProbe)
}

// runMetaApplets lists this binary's applets for help aggregation by a sibling.
func runMetaApplets(args []string) int {
	for _, n := range appletNames(false) {
		fmt.Printf("%s\t%s\n", n, applets[n].short)
	}
	return 0
}

// runMetaProbe reports whether this binary owns an applet: 0 = yes, 3 = no.
func runMetaProbe(args []string) int {
	if len(args) != 1 {
		return 2
	}
	if _, ok := applets[args[0]]; ok {
		return 0
	}
	return 3
}
