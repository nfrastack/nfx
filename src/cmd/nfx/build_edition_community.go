// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !nfx_runtime && community

package main

const buildEdition = "community"

func editionLabel() string {
	return "Community (AGPL-3.0-only)"
}

func supportedSummary() string {
	return "community (supported features excluded)"
}
