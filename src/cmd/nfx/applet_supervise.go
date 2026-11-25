// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nfrastack/nfx/internal/schedule"
	"github.com/nfrastack/nfx/internal/supervise"
)

func init() {
	register("supervise", "supervise service directories", "", runSupervise)
}

func runSupervise(args []string) int {
	fs := flag.NewFlagSet("supervise", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dir := fs.String("dir", "", "service directory (default: $NFX_SERVICES_DIR, "+newServicesDir+", or "+legacyServicesDir+")")
	stateDir := fs.String("state-dir", "/container/state/supervise", "state directory")
	maxRestarts := fs.Int("max-restarts", 10, "restart cap before leaving a service down (0 = forever)")
	prefix := fs.Bool("prefix", false, "tag each child output line with [service]")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if len(fs.Args()) != 0 {
		fmt.Fprintln(os.Stderr, "supervise: no arguments (usage: nfx supervise [--dir D])")
		return 2
	}
	if strings.TrimSpace(*dir) == "" {
		*dir = autoServicesDir()
	}

	if _, err := repairPerms(defaultPermRoots); err != nil {
		logWarnf("supervise: perms repair: %v\n", err)
	}
	services, err := supervise.Discover(*dir)
	if err != nil {
		logErrorf("supervise: %v\n", err)
		return 1
	}
	writeShipRegistry(services)
	live := 0
	for _, s := range services {
		if !s.Down() {
			live++
		}
	}
	if live == 0 {
		logErrorf("supervise: nothing to supervise in %s\n", *dir)
		return 1
	}
	out, err := schedule.LoadState(*stateDir)
	if err != nil {
		logErrorf("supervise: state: %v\n", err)
		return 1
	}
	clearStalePidfiles(*stateDir)
	if err := writeSupervisorPid(*stateDir); err != nil {
		fmt.Fprintf(os.Stderr, "supervise: %v\n", err)
		return 1
	}
	defer removeSupervisorPid(*stateDir)

	var stateMu sync.Mutex
	r := supervise.NewRunner(0, *maxRestarts,
		func(id string, pid int) { writeChildPid(*stateDir, id, pid) },
		func(id string, code int, count int, restart bool, operator bool, delay time.Duration) {
			stateMu.Lock()
			defer stateMu.Unlock()
			removeChildPid(*stateDir, id)
			schedule.Record(out, id, time.Now(), code)
			if err := schedule.SaveState(*stateDir, out); err != nil {
				logWarnf("supervise: state: %v\n", err)
			}
			n := ""
			if processCounterOn() {
				n = fmt.Sprintf(" (execution #%d)", count)
			}
			if restart && delay > 0 {
				n += fmt.Sprintf(", next attempt in %s", delay.Round(time.Second))
			}
			if restart && operator {
				logNoticef("supervise: %s restarting due to console operation%s\n", supervise.ShortID(id), n)
			} else if restart {
				if code == 0 {
					logDebugf("supervise: %s exited %d, restarting%s\n", supervise.ShortID(id), code, n)
				} else {
					logNoticef("supervise: %s exited %d, restarting%s\n", supervise.ShortID(id), code, n)
				}
			} else {
				if code == supervise.FatalExit {
					logErrorf("supervise: %s exited %d (configuration error), not restarting\n", supervise.ShortID(id), code)
				} else if code == 0 {
					logDebugf("supervise: %s exited %d\n", supervise.ShortID(id), code)
				} else {
					logNoticef("supervise: %s exited %d\n", supervise.ShortID(id), code)
				}
			}
		},
		func(id string, n int) {
			logErrorf("supervise: POTENTIAL RUNAWAY DETECTED: leaving '%s' down after %d restarts\n", supervise.ShortID(id), n)
		},
		func(id string, code int, restarts int, msg string) {
			logErrorf("supervise: %s: %s\n", supervise.ShortID(id), msg)
		},
	)
	r.SetPrefix(*prefix)
	for _, svc := range services {
		if !svc.Down() {
			logDebugf("supervise: starting %s\n", supervise.ShortID(svc.ID))
		}
	}
	go r.Sync(services)

	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for range hup {
			logDebugf("supervise: rescanning\n")
			svcs, err := supervise.Discover(*dir)
			if err != nil {
				logWarnf("supervise: rescan: %v\n", err)
				continue
			}
			r.Sync(svcs)
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	<-sig
	signal.Stop(sig)
	signal.Stop(hup)
	logNoticef("supervise: shutting down\n")
	r.StopAll()
	return 0
}
