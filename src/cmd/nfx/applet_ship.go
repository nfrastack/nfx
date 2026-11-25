// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/nfrastack/nfx/internal/ship"
)

func init() {
}

func runShip(args []string) int {
	fs := flag.NewFlagSet("ship", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	tails := fs.String("tail", "", "log file(s), comma-separated")
	tag := fs.String("tag", "", "envelope tag (default: per-file or ship)")
	match := fs.String("match", "", "only ship lines matching this Go regexp")
	var sourceSpecs sourceList
	fs.Var(&sourceSpecs, "source", "path[,tag=T][,match=RE][,stream=S] (repeatable)")
	forward := fs.String("forward", "", "TCP host:port(s), comma-separated, newline-JSON")
	httpURL := fs.String("http", "", "POST URL(s), comma-separated, one JSON array per chunk")
	syslog := fs.String("syslog", "", "tcp://host:port or udp://host:port, comma-separated, RFC5424")
	stateDir := fs.String("state-dir", ship.DefaultStateDir, "chunk/cursor/offset state")
	chunkSize := fs.String("chunk-size", "1MB", "seal a chunk past this (eg 1MB, 64K)")
	storageMax := fs.String("storage-max", "128MB", "drop oldest past this (eg 128MB)")
	backoffMax := fs.String("backoff-max", "60s", "cap per-output backoff")
	host := fs.String("host", "", "envelope host (default: hostname)")
	dry := fs.Bool("dry-run", false, "print envelopes without storing or sending")
	check := fs.Bool("check", false, "validate sources and outputs, then exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.Trim(*tails, ", ") == "" && len(sourceSpecs) == 0 && os.Getenv("NFX_SHIP_SOURCES") != "" {
		for _, spec := range shipSourcesFromEnv() {
			sourceSpecs = append(sourceSpecs, spec)
		}
	}
	if *forward == "" {
		*forward = os.Getenv("NFX_SHIP_FORWARD")
	}
	if *httpURL == "" {
		*httpURL = os.Getenv("NFX_SHIP_HTTP")
	}
	if *syslog == "" {
		*syslog = os.Getenv("NFX_SHIP_SYSLOG")
	}
	if *stateDir == ship.DefaultStateDir {
		if v := os.Getenv("NFX_SHIP_STATE_DIR"); v != "" {
			*stateDir = v
		}
	}
	if *chunkSize == "1MB" {
		if v := os.Getenv("NFX_SHIP_CHUNK_SIZE"); v != "" {
			*chunkSize = v
		}
	}
	if *storageMax == "128MB" {
		if v := os.Getenv("NFX_SHIP_STORAGE_MAX"); v != "" {
			*storageMax = v
		}
	}
	if *backoffMax == "60s" {
		if v := os.Getenv("NFX_SHIP_BACKOFF_MAX"); v != "" {
			*backoffMax = v
		}
	}
	var paths []string
	for _, p := range strings.Split(*tails, ",") {
		if p = strings.TrimSpace(p); p != "" {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 && len(sourceSpecs) == 0 {
		fmt.Fprintln(os.Stderr, "ship: --tail or --source needs at least one file")
		return 2
	}
	chunk, err := parseShipSize(*chunkSize)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ship: --chunk-size: %v\n", err)
		return 2
	}
	stmax, err := parseShipSize(*storageMax)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ship: --storage-max: %v\n", err)
		return 2
	}
	backoff, err := ship.ParseDuration(*backoffMax)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ship: --backoff-max: %v\n", err)
		return 2
	}
	opts := ship.Options{
		StateDir: *stateDir, ChunkSize: chunk, StorageMax: stmax,
		Forward: splitCSV(*forward), HTTP: splitCSV(*httpURL), Syslog: splitCSV(*syslog),
		DryRun: *dry, Host: *host, BackoffMax: backoff,
	}
	for _, p := range paths {
		opts.Sources = append(opts.Sources, ship.Source{Path: p, Tag: *tag, Match: *match})
	}
	for _, spec := range sourceSpecs {
		src, err := ship.ParseSourceSpec(spec)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ship: --source: %v\n", err)
			return 2
		}
		opts.Sources = append(opts.Sources, src)
	}
	if *check {
		srcs, outs, err := ship.Validate(opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ship: %v\n", err)
			return 1
		}
		fmt.Printf("ship: ok (%d source, %d output)\n", srcs, outs)
		return 0
	}
	if len(opts.Sources) == 0 {
		fmt.Fprintln(os.Stderr, "ship: --tail or --source needed")
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	return ship.Run(ctx, opts)
}

func shipSourcesFromEnv() []string {
	var lines []string
	seen := map[string]bool{}
	add := func(spec string) {
		if spec = strings.TrimSpace(spec); spec != "" && !seen[spec] {
			seen[spec] = true
			lines = append(lines, spec)
		}
	}
	readList := func(path string) {
		data, err := os.ReadFile(path)
		if err != nil || len(bytes.TrimSpace(data)) == 0 {
			return
		}
		for _, ln := range strings.Split(string(data), "\n") {
			if i := strings.IndexByte(ln, '#'); i >= 0 {
				ln = ln[:i]
			}
			add(ln)
		}
	}
	srcDir := strings.TrimSuffix(os.Getenv("NFX_SHIP_SOURCE_DIR"), "/")
	if srcDir != "" {
		readList(srcDir + "/sources")
		readList(srcDir + "/sources.manifests")
	}
	for _, spec := range strings.Split(os.Getenv("NFX_SHIP_SOURCES"), ";") {
		add(spec)
	}
	return lines
}

type sourceList []string

func (s *sourceList) String() string { return strings.Join(*s, ";") }

func (s *sourceList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseShipSize(s string) (int64, error) {
	mult := int64(1)
	for _, suf := range []struct {
		s string
		m int64
	}{{"KB", 1024}, {"MB", 1024 * 1024}, {"GB", 1024 * 1024 * 1024}, {"K", 1024}, {"M", 1024 * 1024}, {"G", 1024 * 1024 * 1024}} {
		if rest, ok := strings.CutSuffix(strings.ToUpper(s), suf.s); ok {
			s, mult = rest, suf.m
		}
	}
	var n int64
	if _, err := fmt.Sscanf(strings.TrimSpace(s), "%d", &n); err != nil || n < 0 {
		return 0, fmt.Errorf("bad size %q", s)
	}
	return n * mult, nil
}
