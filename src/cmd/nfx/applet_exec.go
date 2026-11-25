// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// run a command with timestamped teed output
// syntax: nfx exec run [--prefix P] [--output F] -- cmd...

package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nfrastack/nfx/internal/blocker"
	nfxexec "github.com/nfrastack/nfx/internal/exec"
	"github.com/nfrastack/nfx/internal/manifest"
	"github.com/nfrastack/nfx/internal/overrides"
	"github.com/nfrastack/nfx/internal/ship"
)

func init() {
	register("exec", "run commands: run, env, as", "", runExec)
}

func runExec(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "exec: run|env|as")
		return 2
	}
	switch args[0] {
	case "run":
		return runExecApplet(args[1:])
	case "env":
		return runEnv(args[1:])
	case "as":
		return runSetUIDGID(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "exec: unknown command %q\n", args[0])
		return 2
	}
}

func runExecApplet(args []string) int {
	var flagArgs, cmdArgs []string
	if idx := indexDashDash(args); idx >= 0 {
		flagArgs = args[:idx]
		cmdArgs = args[idx+1:]
	} else {
		fmt.Fprintln(os.Stderr, "exec: missing -- before command (usage: nfx exec [flags] -- cmd [args...])")
		return 2
	}
	if len(cmdArgs) == 0 {
		fmt.Fprintln(os.Stderr, "exec: missing command after --")
		return 2
	}

	fs := flag.NewFlagSet("exec", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var incremental, sinceStart, monotonic, relative, utcShort, utc, iso8601, rfc3339, truncate, quiet bool
	var tz, prefix, stripPrefix, output, outputModeStr, runUser, outputUser, outputGroup, format, timeoutStr, timeoutGraceStr, logType, serviceID string
	var filePrefix, fileFormat string
	var stripANSIConsole, stripANSIFile bool
	var noTimestamp bool
	var linesHead string
	var linesTail int
	var stripPrefixEcho string
	var shipForward, shipHTTP, shipSyslog, shipTag, shipMatch, shipStateDir, shipHost string
	var shipChunk, shipStorage, shipBackoff, shipCloseTimeout string
	var blockerFilter, blockerInline, blockerFindtime, blockerBantime, blockerAction, blockerUnban, blockerIgnore, blockerState string
	var blockerMaxretry int
	var blockerDry bool
	fs.BoolVar(&incremental, "i", false, "")
	fs.BoolVar(&sinceStart, "s", false, "")
	fs.BoolVar(&monotonic, "m", false, "")
	fs.BoolVar(&relative, "r", false, "")
	fs.BoolVar(&utcShort, "u", false, "")
	fs.BoolVar(&utc, "utc", false, "")
	fs.StringVar(&tz, "tz", "", "")
	fs.StringVar(&tz, "timezone", "", "")
	fs.BoolVar(&iso8601, "iso8601", false, "")
	fs.BoolVar(&rfc3339, "rfc3339", false, "")
	fs.StringVar(&prefix, "prefix", "", "")
	fs.StringVar(&stripPrefix, "strip-prefix", "", "regexp removed from the start of each output line before timestamping")
	fs.StringVar(&stripPrefixEcho, "strip-prefix-echo", "", "regexp removed from console/echo lines only (file output untouched)")
	fs.BoolVar(&stripANSIConsole, "strip-ansi-console", false, "remove ANSI colour/escape codes from console output")
	fs.BoolVar(&stripANSIFile, "strip-ansi-file", false, "remove ANSI colour/escape codes from file output")
	fs.StringVar(&filePrefix, "file-prefix", "\x00unset", "")
	fs.StringVar(&fileFormat, "file-format", "\x00unset", "")
	fs.BoolVar(&noTimestamp, "no-timestamp", false, "")
	fs.StringVar(&output, "output", "", "")
	fs.BoolVar(&truncate, "truncate", false, "")
	fs.StringVar(&outputModeStr, "output-mode", "", "")
	fs.StringVar(&runUser, "run-user", "", "")
	fs.StringVar(&outputUser, "output-user", "", "")
	fs.StringVar(&outputGroup, "output-group", "", "")
	fs.StringVar(&logType, "log-type", "", "initial log routing for supervised services: console|file|both|none (switchable live via overrides)")
	fs.StringVar(&serviceID, "service-id", "", "supervised service id for live log-type overrides")
	fs.BoolVar(&quiet, "q", false, "")
	fs.BoolVar(&quiet, "quiet", false, "")
	fs.StringVar(&format, "format", "", "timestamp format (e.g. %Y-%m-%d.%H:%M:%S)")
	fs.StringVar(&linesHead, "lines-head", "", "head line selector: N (first N), A-B range, or comma list e.g. 1,5-7")
	fs.IntVar(&linesTail, "lines-tail", 0, "echo last N lines when the process exits (quiet/file sinks)")
	fs.StringVar(&timeoutStr, "timeout", "", "")
	fs.StringVar(&timeoutGraceStr, "timeout-grace", "5s", "")
	fs.StringVar(&shipForward, "ship-forward", "", "TCP host:port(s), comma-separated, newline-JSON")
	fs.StringVar(&shipHTTP, "ship-http", "", "HTTP POST URL(s), comma-separated, JSON array per chunk")
	fs.StringVar(&shipSyslog, "ship-syslog", "", "tcp://host:port or udp://host:port, RFC5424")
	fs.StringVar(&shipTag, "ship-tag", "exec", "envelope tag for command output")
	fs.StringVar(&shipMatch, "ship-match", "", "only ship raw lines matching this Go regexp")
	fs.StringVar(&shipStateDir, "ship-state-dir", "", "durable stream state (default: /container/state/ship/exec-<tag>)")
	fs.StringVar(&shipHost, "ship-host", "", "envelope host (default: hostname)")
	fs.StringVar(&shipChunk, "ship-chunk-size", "1MB", "seal a chunk past this size")
	fs.StringVar(&shipStorage, "ship-storage-max", "128MB", "drop oldest past this buffered size")
	fs.StringVar(&shipBackoff, "ship-backoff-max", "60s", "cap per-output backoff")
	fs.StringVar(&shipCloseTimeout, "ship-close-timeout", "5s", "best effort delivery wait after command exit")
	fs.StringVar(&blockerFilter, "blocker-filter", "", "ban off output lines: filter file (failregex/ignoreregex compatible)")
	fs.StringVar(&blockerInline, "blocker-inline", "", "ban off output lines: single pattern instead of --blocker-filter")
	fs.StringVar(&blockerFindtime, "blocker-findtime", "10m", "hits inside this window before banning")
	fs.StringVar(&blockerBantime, "blocker-bantime", "10m", "how long a ban lasts")
	fs.IntVar(&blockerMaxretry, "blocker-maxretry", 5, "hits inside --blocker-findtime before banning")
	fs.StringVar(&blockerAction, "blocker-action", blocker.DefaultAction, "ban command template ({ip} substituted)")
	fs.StringVar(&blockerUnban, "blocker-unban-action", "", "unban template (default: ban with -I -> -D)")
	fs.StringVar(&blockerIgnore, "blocker-ignore-ip", "127.0.0.0/8,::1/128", "never ban these (exact or CIDR, csv)")
	fs.StringVar(&blockerState, "blocker-state-dir", blocker.DefaultStateDir, "ban expiry persistence (restarts resume live bans)")
	fs.BoolVar(&blockerDry, "blocker-dry-run", false, "log bans/unbans without running anything")
	var positional []string
	for rest := flagArgs; len(rest) > 0; {
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		args := fs.Args()
		if len(args) == 0 {
			break
		}
		positional = append(positional, args[0])
		rest = args[1:]
	}
	_ = monotonic
	utc = utc || utcShort

	if incremental && sinceStart {
		fmt.Fprintln(os.Stderr, "exec: -i and -s are mutually exclusive")
		return 2
	}
	var formatSet bool
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "format" {
			formatSet = true
		}
	})
	switch len(positional) {
	case 0:
		if formatSet {
		} else if noTimestamp {
			format = ""
		} else if incremental || sinceStart {
			format = "%H:%M:%S"
		} else {
			format = manifest.StandardTimestampFormat
		}
	case 1:
		if formatSet {
			fmt.Fprintln(os.Stderr, "exec: --format and positional format argument are mutually exclusive")
			return 2
		}
		format, formatSet = positional[0], true
	default:
		fmt.Fprintf(os.Stderr, "exec: at most one format argument is allowed, got %q (use --format)\n", positional)
		return 2
	}
	if logType != "" && !overrides.ValidateLogType(logType) {
		fmt.Fprintf(os.Stderr, "exec: bad --log-type %q (want console|file|both|none)\n", logType)
		return 2
	}
	if quiet && output == "" {
		fmt.Fprintln(os.Stderr, "exec: -q/--quiet requires --output")
		return 2
	}
	if utc && tz != "" {
		fmt.Fprintln(os.Stderr, "exec: -u/--utc and --tz are mutually exclusive (use --tz UTC)")
		return 2
	}
	loc, err := nfxexec.ResolveLocation(tz, utc)
	if err != nil {
		fmt.Fprintf(os.Stderr, "exec: %v\n", err)
		return 2
	}
	fileMode, modeSet, err := parseExecOutputMode(outputModeStr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "exec: %v\n", err)
		return 2
	}
	if modeSet && output == "" {
		fmt.Fprintln(os.Stderr, "exec: --output-mode requires --output")
		return 2
	}
	if (outputUser != "" || outputGroup != "") && output == "" {
		fmt.Fprintln(os.Stderr, "exec: --output-user/--output-group require --output")
		return 2
	}
	runID, err := nfxexec.ResolveRunUser(runUser)
	if err != nil {
		fmt.Fprintf(os.Stderr, "exec: %v\n", err)
		return 2
	}
	timeout, err := parseExecDuration(timeoutStr, "--timeout")
	if err != nil {
		fmt.Fprintf(os.Stderr, "exec: %v\n", err)
		return 2
	}
	timeoutGrace, err := parseExecDuration(timeoutGraceStr, "--timeout-grace")
	if err != nil {
		fmt.Fprintf(os.Stderr, "exec: %v\n", err)
		return 2
	}
	outputID, err := nfxexec.ResolveOutputUser(outputUser, outputGroup)
	if err != nil {
		fmt.Fprintf(os.Stderr, "exec: %v\n", err)
		return 2
	}

	var stream *ship.Stream
	var outputHook func(string, string)
	var exitHook func(int)
	if shipForward != "" || shipHTTP != "" || shipSyslog != "" {
		chunkSize, err := parseShipSize(shipChunk)
		if err != nil {
			fmt.Fprintf(os.Stderr, "exec: --ship-chunk-size: %v\n", err)
			return 2
		}
		storageMax, err := parseShipSize(shipStorage)
		if err != nil {
			fmt.Fprintf(os.Stderr, "exec: --ship-storage-max: %v\n", err)
			return 2
		}
		backoffMax, err := ship.ParseDuration(shipBackoff)
		if err != nil {
			fmt.Fprintf(os.Stderr, "exec: --ship-backoff-max: %v\n", err)
			return 2
		}
		closeTimeout, err := parseExecDuration(shipCloseTimeout, "--ship-close-timeout")
		if err != nil || closeTimeout <= 0 {
			fmt.Fprintf(os.Stderr, "exec: --ship-close-timeout must be positive\n")
			return 2
		}
		if shipStateDir == "" {
			shipStateDir = ship.DefaultStateDir + "/exec-" + safeStateTag(shipTag)
		}
		stream, err = ship.OpenStream(context.Background(), ship.Options{
			StateDir: shipStateDir, ChunkSize: chunkSize, StorageMax: storageMax,
			Forward: splitCSV(shipForward), HTTP: splitCSV(shipHTTP), Syslog: splitCSV(shipSyslog),
			Host: shipHost, BackoffMax: backoffMax, Tag: shipTag, Match: shipMatch,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "exec: ship: %v\n", err)
			return 1
		}
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
			defer cancel()
			if err := stream.Close(ctx); err != nil && ctx.Err() == nil {
				fmt.Fprintf(os.Stderr, "exec: ship close: %v\n", err)
			}
		}()
		outputHook = func(streamName, line string) {
			if err := stream.Append(streamName, line); err != nil {
				fmt.Fprintf(os.Stderr, "exec: ship append: %v\n", err)
			}
		}
		exitHook = func(code int) {
			if err := stream.AppendExit(code); err != nil {
				fmt.Fprintf(os.Stderr, "exec: ship exit: %v\n", err)
			}
		}
	}
	if blockerFilter != "" || blockerInline != "" {
		bhook, bstop, berr := blockerHook(blockerFilter, blockerInline, blockerFindtime, blockerBantime, blockerMaxretry, blockerAction, blockerUnban, blockerIgnore, blockerState, blockerDry)
		if berr != nil {
			fmt.Fprintf(os.Stderr, "exec: %v\n", berr)
			return 2
		}
		defer bstop()
		if outputHook != nil {
			prev := outputHook
			outputHook = func(stream, line string) { prev(stream, line); bhook(stream, line) }
		} else {
			outputHook = bhook
		}
	}
	if prefix == "" {
		prefix = os.Getenv("NFX_LOG_PREFIX")
	}
	return nfxexec.Run(nfxexec.Options{
		Incremental:      incremental,
		SinceStart:       sinceStart,
		Relative:         relative,
		ISO8601:          iso8601,
		RFC3339:          rfc3339,
		Format:           format,
		FormatSet:        formatSet,
		Prefix:           prefix,
		StripPrefix:      stripPrefix,
		StripPrefixEcho:  stripPrefixEcho,
		StripANSIConsole: stripANSIConsole,
		StripANSIFile:    stripANSIFile,
		Bare:             noTimestamp,
		FilePrefix:       filePrefix,
		FilePrefixSet:    filePrefix != "\x00unset",
		FileFormat:       fileFormat,
		FileFormatSet:    fileFormat != "\x00unset",
		Output:           output,
		Truncate:         truncate,
		Mode:             fileMode,
		ModeSet:          modeSet,
		Run:              runID,
		RunSpec:          runUser,
		OutputOwner:      outputID,
		Quiet:            quiet,
		LinesHead:        linesHead,
		LinesTail:        linesTail,
		Loc:              loc,
		Timeout:          timeout,
		TimeoutGrace:     timeoutGrace,
		OutputHook:       outputHook,
		ExitHook:         exitHook,
		ServiceID:        serviceID,
		LogType:          logType,
	}, cmdArgs)
}

func blockerHook(filterFile, inline, findtime, bantime string, maxretry int, action, unban, ignore, stateDir string, dry bool) (func(string, string), func(), error) {
	var filter *blocker.Filter
	var err error
	switch {
	case filterFile != "" && inline != "":
		return nil, nil, fmt.Errorf("blocker: --blocker-filter and --blocker-inline are exclusive")
	case inline != "":
		filter, err = blocker.CompileInline(inline)
	default:
		filter, err = blocker.ParseFilterFile(filterFile)
	}
	if err != nil {
		return nil, nil, err
	}
	if len(filter.Fail) == 0 {
		return nil, nil, fmt.Errorf("blocker: no failregexes (nothing would ever ban)")
	}
	if maxretry <= 0 {
		return nil, nil, fmt.Errorf("blocker: --blocker-maxretry must be >= 1")
	}
	find, err := blocker.ParseDuration(findtime)
	if err != nil {
		return nil, nil, fmt.Errorf("blocker: --blocker-findtime: %v", err)
	}
	ban, err := blocker.ParseDuration(bantime)
	if err != nil {
		return nil, nil, fmt.Errorf("blocker: --blocker-bantime: %v", err)
	}
	var ignores []string
	for _, ip := range strings.Split(ignore, ",") {
		if ip = strings.TrimSpace(ip); ip != "" {
			ignores = append(ignores, ip)
		}
	}
	track := blocker.NewTracker(maxretry, find, ban, ignores, nil)
	if stateDir != "" {
		if bans, lerr := blocker.LoadBans(stateDir); lerr != nil {
			fmt.Fprintf(os.Stderr, "exec: blocker state: %v\n", lerr)
		} else {
			track.Restore(bans)
		}
	}
	persist := func() {
		if stateDir == "" {
			return
		}
		if serr := blocker.SaveBans(stateDir, track.Snapshot()); serr != nil {
			fmt.Fprintf(os.Stderr, "exec: blocker state: %v\n", serr)
		}
	}
	unbanTmpl := blocker.DeriveUnban(action, unban)
	run := func(template, ip, verb string) {
		cmd := strings.ReplaceAll(template, "{ip}", ip)
		if dry {
			fmt.Printf("exec: blocker dry-run: would %s %s (%s)\n", verb, ip, cmd)
			return
		}
		fmt.Printf("exec: blocker %s %s\n", verb, ip)
		c := exec.Command("sh", "-c", cmd)
		c.Stdout = os.Stdout
		c.Stderr = os.Stderr
		if err := c.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "exec: blocker %s %s: %v\n", verb, ip, err)
		}
	}
	var mu sync.Mutex
	stop := make(chan struct{})
	var once sync.Once
	sweep := func() {
		mu.Lock()
		ips := track.Sweep()
		mu.Unlock()
		for _, ip := range ips {
			run(unbanTmpl, ip, "unban")
		}
		if len(ips) > 0 {
			mu.Lock()
			persist()
			mu.Unlock()
		}
	}
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				sweep()
			}
		}
	}()
	return func(_, line string) {
			ip := filter.MatchIP(line)
			if ip == "" {
				return
			}
			mu.Lock()
			fire := track.Observe(ip)
			mu.Unlock()
			if fire {
				run(action, ip, "ban")
				mu.Lock()
				persist()
				mu.Unlock()
			}
		}, func() {
			once.Do(func() { close(stop) })
			sweep()
			mu.Lock()
			persist()
			mu.Unlock()
		}, nil
}

func safeStateTag(tag string) string {
	var b strings.Builder
	for _, r := range tag {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "exec"
	}
	return b.String()
}

func parseExecDuration(s, flag string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		return d, nil
	}
	if n, err := strconv.Atoi(s); err == nil && n >= 0 {
		return time.Duration(n) * time.Second, nil
	}
	return 0, fmt.Errorf("%s: bad duration %q", flag, s)
}

func parseExecOutputMode(s string) (os.FileMode, bool, error) {
	if s == "" {
		return 0, false, nil
	}
	m, err := parseOctalMode(s, "--output-mode")
	return m, err == nil, err
}
