// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !nfx_runtime && !community

package main

import (
	"github.com/nfrastack/nfx/supported"
)

const buildEdition = "supported"

func editionLabel() string {
	return "Supported (AGPL-3.0-only + LicenseRef-NSLv1)"
}

func supportedSummary() string {
	return supported.Summary()
}
