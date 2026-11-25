// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: LicenseRef-NSLv1

//go:build !community

package supported

const Edition = "supported"

var Features = []string{}

func Summary() string {
	if len(Features) == 0 {
		return "supported (no gated features yet)"
	}
	out := ""
	for i, f := range Features {
		if i > 0 {
			out += ", "
		}
		out += f
	}
	return "supported: " + out
}
