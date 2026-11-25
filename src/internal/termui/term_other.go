// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !linux

package termui

import (
	"errors"
	"os"
)

func Size(fd uintptr) (int, int) { return 80, 24 }

func MakeRaw(fd uintptr) (func(), error) {
	return func() {}, errors.New("termui: raw mode unsupported on this platform")
}

func IsTTY(f *os.File) bool { return false }
