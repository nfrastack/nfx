// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// pid 1 runner

package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/nfrastack/nfx/internal/manifest"
	"github.com/nfrastack/nfx/internal/reaper"
	"github.com/nfrastack/nfx/internal/schedule"
	"github.com/nfrastack/nfx/internal/supervise"
)

func init() {
	register("init", "run container init and supervise services (pid 1)", "", runNfxInit)
}

func isInitSymlink() bool {
	base := filepath.Base(os.Args[0])
	base = strings.TrimSuffix(base, ".exe")
	return base == "init"
}

func initSymlinkRewrite(args []string) []string {
	hasPrefix := false
	hasDashDash := false
	for _, a := range args {
		if a == "--prefix" || strings.HasPrefix(a, "--prefix=") {
			hasPrefix = true
		}
		if a == "--" {
			hasDashDash = true
		}
	}
	if len(args) == 0 {
		if hasPrefix {
			return args
		}
		return append([]string{"--prefix"}, args...)
	}
	if strings.HasPrefix(args[0], "-") {
		if !hasDashDash {
			for i, a := range args {
				if !strings.HasPrefix(a, "-") {
					args = append(args[:i], append([]string{"--"}, args[i:]...)...)
					break
				}
			}
		}
		if hasPrefix {
			return args
		}
		return append([]string{"--prefix"}, args...)
	}
	if hasPrefix {
		return append([]string{"--"}, args...)
	}
	return append([]string{"--prefix", "--"}, args...)
}

func runNfxInit(args []string) int {
	if isInitSymlink() {
		args = initSymlinkRewrite(args)
	}
	if len(args) > 0 && args[0] == "run" {
		return runInit(args[1:])
	}
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	initScript := fs.String("init", "", "legacy single init script (default: orchestrate "+baseInitDirDefault+" + "+siteInitDirDefault+" when present, else "+legacyInitScript+")")
	manifestFile := fs.String("manifest", "", "run a single nfx manifest file (init stage) and exit")
	baseDir := fs.String("base-dir", baseInitDirDefault, "base init stages directory")
	siteDir := fs.String("site-dir", siteInitDirDefault, "site init stages directory")
	servicesDir := fs.String("services-dir", "", "supervised service directory (default: $NFX_SERVICES_DIR, "+newServicesDir+", or "+legacyServicesDir+")")
	stateDir := fs.String("state-dir", manifest.StateDir()+"/supervise", "supervision outcome state directory")
	maxRestarts := fs.Int("max-restarts", 10, "restart cap before leaving a service down (0 = forever)")
	prefix := fs.Bool("prefix", false, "tag each child output line with [service]")
	initOnly := fs.Bool("init-only", false, "run init script and exit with its code (no supervision)")
	var cmd []string
	if i := indexDashDash(args); i >= 0 {
		cmd = args[i+1:]
		args = args[:i]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if len(fs.Args()) != 0 {
		fmt.Fprintln(os.Stderr, "[container] no arguments (usage: nfx init [--init-only] [-- CMD...])")
		return 2
	}
	if *initOnly && len(cmd) > 0 {
		fmt.Fprintln(os.Stderr, "[container] --init-only runs no command")
		return 2
	}
	if !reaper.IsInit() {
		if isTerminal(os.Stdin) {
			logTracef("[container] not PID 1, orphan reaping disabled\n")
		} else {
			logWarnf("[container] [warning]: not PID 1, orphan reaping disabled\n")
		}
	}
	reaper.Start()

	if n, err := repairPerms(defaultPermRoots); err != nil {
		logWarnf("[container] perms repair: %v\n", err)
	} else if n > 0 {
		logTracef("[container] perms repaired %d director%s\n", n, plural(n))
	}

	materializeContainerEnv()
	explicit := map[string]bool{}
	for _, kv := range os.Environ() {
		if i := strings.IndexByte(kv, '='); i >= 0 {
			explicit[kv[:i]] = true
		}
	}
	preloadBuildEnv(explicit)
	loadBootDefaults()

	mirrorConsoleToFile()

	liveDir := strings.TrimSpace(*servicesDir)
	if liveDir == "" {
		liveDir = autoServicesDir()
	}

	if *manifestFile != "" {
		env := map[string]string{}
		for _, kv := range os.Environ() {
			if k, v, ok := strings.Cut(kv, "="); ok {
				env[k] = v
			}
		}
		code := 0
		if _, err := manifest.RunInitFile(*manifestFile, manifest.InitOptions{Env: env, Out: os.Stdout}); err != nil {
			logErrorf("[container] %s: %v\n", *manifestFile, err)
			code = 1
		}
		return code
	}
	if *initScript != "" {
		start := time.Now()
		logTracef("[container] running %s\n", *initScript)
		code := runScript(*initScript)
		logTracef("[container] init exited %d elapsed=%s\n", code, time.Since(start).Truncate(time.Millisecond))
		if code != 0 || *initOnly {
			return code
		}
	} else if isDir(*baseDir) {
		if strings.TrimSpace(*servicesDir) == "" {
			liveDir = orchServicesDir()
		}
		start := time.Now()
		logTracef("[container] orchestrating %s + %s\n", *baseDir, *siteDir)
		code := runOrchestrated(*baseDir, *siteDir, liveDir, os.Stdout, explicit)
		logTracef("[container] init exited %d elapsed=%s\n", code, time.Since(start).Truncate(time.Millisecond))
		if code != 0 || *initOnly {
			return code
		}
	} else {
		start := time.Now()
		logTracef("[container] running %s\n", legacyInitScript)
		code := runScript(legacyInitScript)
		logTracef("[container] init exited %d elapsed=%s\n", code, time.Since(start).Truncate(time.Millisecond))
		if code != 0 || *initOnly {
			return code
		}
	}

	return runSupervision(liveDir, *stateDir, *servicesDir, *maxRestarts, *prefix, cmd)
}

func runSupervision(liveDir, stateDir, servicesDir string, maxRestarts int, prefix bool, cmd []string) int {
	if _, err := os.Stat(consoleMarkerPath()); os.IsNotExist(err) {
		writeConsoleMarker(consoleEnabledFromEnv())
	}
	services, err := supervise.Discover(liveDir)
	if err != nil {
		logErrorf("[container] %v\n", err)
		return 1
	}
	writeShipRegistry(services)
	if len(services) == 0 {
		if len(cmd) == 0 {
			logDebugf("[container] no services in %s - idling\n", liveDir)
			sig := make(chan os.Signal, 1)
			signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
			<-sig
			return 0
		}
	}
	out, err := schedule.LoadState(stateDir)
	if err != nil {
		logErrorf("[container] [state]: %v\n", err)
		return 1
	}
	clearStalePidfiles(stateDir)
	if err := writeSupervisorPid(stateDir); err != nil {
		if os.Geteuid() != 0 {
			logWarnf("[container] state unwritable, continuing without supervisor pidfile: %v\n", err)
		} else {
			logErrorf("[container] %v\n", err)
			return 1
		}
	}
	defer removeSupervisorPid(stateDir)
	r := supervise.NewRunner(0, maxRestarts,
		func(id string, pid int) { writeChildPid(stateDir, id, pid) },
		func(id string, c int, count int, restart bool, operator bool, delay time.Duration) {
			removeChildPid(stateDir, id)
			schedule.Record(out, id, time.Now(), c)
			if err := schedule.SaveState(stateDir, out); err != nil {
				logWarnf("[container] [state]: %v\n", err)
			}
			n := ""
			if processCounterOn() {
				n = fmt.Sprintf(" (execution #%d)", count)
			}
			if restart && delay > 0 {
				n += fmt.Sprintf(", next attempt in %s", delay.Round(time.Second))
			}
			if restart && operator {
				logNoticef("[container] %s restarting due to console operation%s\n", supervise.ShortID(id), n)
			} else if restart {
				if c == 0 {
					logDebugf("[container] %s exited %d, restarting%s\n", supervise.ShortID(id), c, n)
				} else {
					logNoticef("[container] %s exited %d, restarting%s\n", supervise.ShortID(id), c, n)
				}
			} else {
				if c == supervise.FatalExit {
					logErrorf("[container] %s exited %d (configuration error), not restarting\n", supervise.ShortID(id), c)
				} else if c == 0 {
					logDebugf("[container] %s exited %d\n", supervise.ShortID(id), c)
				} else {
					logNoticef("[container] %s exited %d\n", supervise.ShortID(id), c)
				}
			}
		},
		func(id string, n int) {
			logErrorf("[container] POTENTIAL RUNAWAY DETECTED: leaving '%s' down after %d restarts\n", supervise.ShortID(id), n)
		},
		func(id string, code int, restarts int, msg string) {
			logErrorf("[container] %s: %s\n", supervise.ShortID(id), msg)
		},
	)
	r.SetPrefix(prefix)
	for _, svc := range services {
		if !svc.Down() {
			logDebugf("[container] starting %s\n", supervise.ShortID(svc.ID))
		}
	}
	go r.Sync(services)

	syncStop := make(chan struct{})
	defer close(syncStop)
	go newEnvSyncer().run(syncStop)

	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for range hup {
			logDebugf("[container] rescanning\n")
			svcs, err := supervise.Discover(servicesDir)
			if err != nil {
				logWarnf("[container] [rescan]: %v\n", err)
				continue
			}
			r.Sync(svcs)
		}
	}()

	if len(cmd) == 0 {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
		<-sig
		signal.Stop(sig)
		signal.Stop(hup)
		logNoticef("[container] shutting down\n")
		r.StopAll()
		return 0
	}
	code := runAttached(cmd)
	signal.Stop(hup)
	logNoticef("[container] shutting down\n")
	r.StopAll()
	return code
}

func runAttached(cmd []string) int {
	c := exec.Command(cmd[0], cmd[1:]...)
	c.Stdin = os.Stdin
	if consoleStdout != nil {
		c.Stdout = consoleStdout
	} else {
		c.Stdout = os.Stdout
	}
	if consoleStderr != nil {
		c.Stderr = consoleStderr
	} else {
		c.Stderr = os.Stderr
	}
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigs)
	if err := c.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "[container] cannot start %q: %v\n", cmd[0], err)
		return 127
	}
	done := make(chan error, 1)
	go func() { done <- reaper.Wait(c) }()
	select {
	case sig := <-sigs:
		_ = c.Process.Signal(sig)
		<-done
		return 143
	case err := <-done:
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "[container] %v\n", err)
			return 127
		}
		return 0
	}
}

func runScript(path string) int {
	cmd := exec.Command(path)
	cmd.Stdin = nil
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := reaper.Run(cmd); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		logErrorf("[container] %v\n", err)
		return 127
	}
	return 0
}

func materializeContainerEnv() {
	const dir = "/run/s6/container_environment"
	if err := os.MkdirAll(dir, 0755); err != nil {
		return
	}
	for _, kv := range os.Environ() {
		name := kv
		val := ""
		if i := strings.IndexByte(kv, '='); i >= 0 {
			name, val = kv[:i], kv[i+1:]
		}
		if name == "" || strings.ContainsAny(name, "/\n") {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(val), 0644); err != nil {
			return
		}
	}
}

func loadBootDefaults() {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	warns, notes, _ := manifest.LoadDefaultsDirs([]string{
		"/container/base/defaults",
		"/container/defaults",
	}, env)
	for _, w := range warns {
		logWarnf("[container] [defaults]: %s", w)
	}
	for _, n := range notes {
		logTracef("[container] [defaults]: %s", n)
	}
	for k, v := range env {
		os.Setenv(k, v)
	}
}
