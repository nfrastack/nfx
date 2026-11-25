// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"

	"github.com/nfrastack/nfx/internal/featurespec"
)

func main() {
	schema := flag.String("schema", "internal/license/features.yaml", "schema file to read")
	out := flag.String("out", "internal/license/features_gen.go", "generated Go file to write")
	check := flag.Bool("check", false, "verify -out matches the schema instead of writing")
	flag.Parse()

	raw, err := os.ReadFile(*schema)
	if err != nil {
		fatal(err)
	}
	spec, err := featurespec.Parse(raw)
	if err != nil {
		fatal(err)
	}
	rendered, err := featurespec.RenderGo(spec)
	if err != nil {
		fatal(err)
	}

	if *check {
		cur, err := os.ReadFile(*out)
		if err != nil {
			fatal(err)
		}
		if !bytes.Equal(cur, rendered) {
			fatal(fmt.Errorf("%s is out of date; regenerate from %s", *out, *schema))
		}
		fmt.Printf("features-gen: %s matches %s (%d features)\n", *out, *schema, len(spec.Features))
		return
	}
	if err := os.WriteFile(*out, rendered, 0o644); err != nil {
		fatal(err)
	}
	fmt.Printf("features-gen: wrote %s from %s (%d features)\n", *out, *schema, len(spec.Features))
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "features-gen: %v\n", err)
	os.Exit(1)
}
