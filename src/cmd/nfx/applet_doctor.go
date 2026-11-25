// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// runtime state inspection: init stages, services, schedule, logrotate

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nfrastack/nfx/internal/rotate"
	"github.com/nfrastack/nfx/internal/schedule"
)

func init() {
	register("doctor", "inspect runtime state (services, schedule, logrotate)", "", runDoctor)
}

func runDoctor(args []string) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	scheduleDir := fs.String("schedule-dir", schedule.DefaultDir, "job fragment directory")
	rotateDir := fs.String("rotate-dir", rotate.DefaultDir, "logrotate fragment directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "doctor: unexpected args %q\n", fs.Args())
		return 2
	}

	issues := 0
	warn := func(format string, a ...any) {
		issues++
		fmt.Printf("  ! "+format+"\n", a...)
	}

	fmt.Printf("nfx %s (%s)\n", Version, buildCommit)
	fmt.Println(bootstrapModeRow())

	fmt.Println("\n== init ==")
	if entries, err := os.ReadDir("/container/state/nfx/init"); err != nil {
		warn("init state: %v", err)
	} else {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			line := firstLine(filepath.Join("/container/state/nfx/init", e.Name()))
			ok := strings.Contains(strings.ToLower(line), "initialized") || strings.Contains(strings.ToLower(line), "done")
			if !ok {
				warn("%s: %s", e.Name(), line)
			} else {
				fmt.Printf("  %-28s ok\n", e.Name())
			}
		}
	}
	if entries, err := os.ReadDir("/container/run/enabled"); err == nil {
		for _, e := range entries {
			pid := readPid(filepath.Join("/container/state/supervise", e.Name()+".pid"))
			switch {
			case pid == 0:
				fmt.Printf("  service %-24s no pid file\n", e.Name())
			case processAlive(pid):
				fmt.Printf("  service %-24s running (pid %d)\n", e.Name(), pid)
			default:
				warn("service %s: pid %d not running", e.Name(), pid)
			}
		}
	}

	fmt.Println("\n== schedule ==")
	fmt.Printf("  dir: %s\n", *scheduleDir)
	jobs, notices, err := schedule.LoadDir(*scheduleDir)
	if err != nil {
		warn("schedule: %v", err)
	}
	for _, n := range notices {
		warn("%s", n)
	}
	out, _ := schedule.LoadState(schedule.DefaultStateDir)
	if len(jobs) == 0 {
		warn("no scheduled jobs")
	}
	for _, j := range jobs {
		fmt.Printf("  %-20s %-16s %s\n", j.ID, j.Spec, j.Command)
		if o := out[j.ID]; o != nil {
			fmt.Printf("  %-20s   last run %s exit %d (%d runs)\n", "", o.LastRun.Format(time.RFC3339), o.LastExit, o.Runs)
			if o.LastExit != 0 {
				warn("job %s: last exit %d", j.ID, o.LastExit)
			}
		}
	}

	fmt.Println("\n== logrotate ==")
	fmt.Printf("  dir: %s\n", *rotateDir)
	if entries, err := os.ReadDir(*rotateDir); err != nil {
		warn("logrotate: %v", err)
	} else {
		frags := 0
		for _, e := range entries {
			if !e.Type().IsRegular() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			frags++
			frag := filepath.Join(*rotateDir, e.Name())
			stanzas, notices, err := rotate.ParseFragment(frag)
			if err != nil {
				warn("%s: %v", e.Name(), err)
				continue
			}
			for _, n := range notices {
				fmt.Printf("  %-20s notice: %s\n", e.Name(), n)
			}
			for _, st := range stanzas {
				su := ""
				if st.User != "" {
					su = fmt.Sprintf(" (su %s:%s)", st.User, st.Group)
				}
				matches, _ := filepath.Glob(st.Path)
				if len(matches) == 0 {
					if !st.MissingOK {
						warn("%s: no match for %s", e.Name(), st.Path)
					}
					continue
				}
				for _, m := range matches {
					if fi, err := os.Stat(m); err == nil {
						fmt.Printf("  %-20s %s %d bytes%s\n", e.Name(), m, fi.Size(), su)
					}
				}
			}
		}
		if frags == 0 {
			warn("no logrotate fragments")
		}
	}
	policy := filepath.Join(*rotateDir, "state", "policy")
	if fi, err := os.Stat(policy); err != nil {
		warn("policy %s missing: scheduled rotation will use defaults", policy)
	} else {
		fmt.Printf("  policy: %s (%d bytes)\n", policy, fi.Size())
	}
	if data, err := os.ReadFile(rotate.DefaultState); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line != "" {
				fmt.Printf("  state: %s\n", line)
			}
		}
	}

	fmt.Println()
	if issues > 0 {
		fmt.Printf("%d issue(s) found\n", issues)
		return 1
	}
	fmt.Println("no issues found")
	return 0
}

func firstLine(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	return strings.SplitN(strings.TrimSpace(string(data)), "\n", 2)[0]
}

func readPid(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return n
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}
