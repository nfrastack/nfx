// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !nfx_runtime

package main

import (
	"flag"
	"fmt"
	"net"
	"os"
)

func init() {
	register("resolve", "address resolver", "", runResolve)
}

func runResolve(args []string) int {
	fs := flag.NewFlagSet("resolve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "resolve <hostname>")
		return 2
	}
	ip, err := net.ResolveIPAddr("ip4", fs.Arg(0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve: %v\n", err)
		return 1
	}
	fmt.Println(ip.IP.String())
	return 0
}
