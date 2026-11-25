// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/nfrastack/nfx/internal/blocker"
)

func init() {
	register("blocker", "ban repeat offenders from logs", "", runBlocker)
}

func runBlocker(args []string) int {
	fs := flag.NewFlagSet("blocker", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	filter := fs.String("filter", "", "filter file (failregex/ignoreregex subset)")
	inline := fs.String("filter-inline", "", "single pattern instead of --filter")
	logpaths := fs.String("logpath", "", "log file(s), comma-separated")
	maxretry := fs.Int("maxretry", 5, "hits inside --findtime before banning")
	findtime := fs.String("findtime", "10m", "window hits must fall in (eg 10m, 600)")
	bantime := fs.String("bantime", "10m", "how long a ban lasts (eg 10m, 3600)")
	action := fs.String("action", blocker.DefaultAction, "ban command template ({ip} substituted)")
	unban := fs.String("unban-action", "", "unban template (default: ban with -I -> -D)")
	dry := fs.Bool("dry-run", false, "log bans/unbans without running anything")
	check := fs.Bool("check", false, "validate filter + logpaths and exit")
	status := fs.Bool("status", false, "print live bans from the state dir")
	stateDir := fs.String("state-dir", blocker.DefaultStateDir, "ban expiry persistence (restarts resume live bans)")
	ignore := fs.String("ignore-ip", "127.0.0.0/8,::1/128", "never ban these (exact or CIDR, comma-separated)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	find, err := blocker.ParseDuration(*findtime)
	if err != nil {
		fmt.Fprintf(os.Stderr, "blocker: --findtime: %v\n", err)
		return 2
	}
	ban, err := blocker.ParseDuration(*bantime)
	if err != nil {
		fmt.Fprintf(os.Stderr, "blocker: --bantime: %v\n", err)
		return 2
	}
	var paths []string
	for _, p := range strings.Split(*logpaths, ",") {
		if p = strings.TrimSpace(p); p != "" {
			paths = append(paths, p)
		}
	}
	var ignores []string
	for _, ip := range strings.Split(*ignore, ",") {
		if ip = strings.TrimSpace(ip); ip != "" {
			ignores = append(ignores, ip)
		}
	}
	opts := blocker.Options{
		LogPaths:    paths,
		MaxRetry:    *maxretry,
		FindTime:    find,
		BanTime:     ban,
		Action:      *action,
		UnbanAction: *unban,
		DryRun:      *dry,
		IgnoreIPs:   ignores,
		StateDir:    *stateDir,
	}
	switch {
	case *filter != "" && *inline != "":
		fmt.Fprintln(os.Stderr, "blocker: --filter and --filter-inline are exclusive")
		return 2
	case *inline != "":
		opts.Filter = *inline
		opts.FilterInline = true
	default:
		opts.Filter = *filter
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if *check {
		return runBlockerCheck(opts)
	}
	if *status {
		return runBlockerStatus(*stateDir)
	}
	return runBlockerCtx(ctx, opts)
}

func runBlockerCheck(opts blocker.Options) int {
	var filter *blocker.Filter
	var err error
	if opts.FilterInline {
		filter, err = blocker.CompileInline(opts.Filter)
	} else {
		filter, err = blocker.ParseFilterFile(opts.Filter)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "blocker: %v\n", err)
		return 1
	}
	if len(filter.Fail) == 0 {
		fmt.Fprintln(os.Stderr, "blocker: no failregexes (nothing would ever ban)")
		return 1
	}
	if len(opts.LogPaths) == 0 {
		fmt.Fprintln(os.Stderr, "blocker: no --logpath (nothing to watch)")
		return 1
	}
	fmt.Printf("blocker: ok (%d failregex, %d logpath)\n", len(filter.Fail), len(opts.LogPaths))
	return 0
}

func runBlockerStatus(stateDir string) int {
	bans, err := blocker.LoadBans(stateDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "blocker: %v\n", err)
		return 1
	}
	ids := make([]string, 0, len(bans))
	for ip := range bans {
		ids = append(ids, ip)
	}
	sort.Strings(ids)
	now := time.Now()
	for _, ip := range ids {
		fmt.Printf("%-24s lifts in %s (%s)\n", ip, bans[ip].Sub(now).Truncate(time.Second), bans[ip].Format(time.RFC3339))
	}
	fmt.Printf("blocker: %d live ban(s)\n", len(ids))
	return 0
}

func runBlockerCtx(ctx context.Context, opts blocker.Options) int {
	return blocker.Run(ctx, opts)
}
