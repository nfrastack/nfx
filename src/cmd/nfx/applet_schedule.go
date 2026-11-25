// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// cron compatible job runner with exit code tracking

package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nfrastack/nfx/internal/exec"
	"github.com/nfrastack/nfx/internal/manifest"
	"github.com/nfrastack/nfx/internal/schedule"
)

func init() {
	register("schedule", "run scheduled jobs", "", runSchedule)
}

type schedConfig struct {
	dir          string
	stateDir     string
	outputDir    string
	runSpec      string
	tz           string
	utc          bool
	timeout      time.Duration
	timeoutGrace time.Duration
}

func runSchedule(args []string) int {
	fs := flag.NewFlagSet("schedule", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dir := fs.String("dir", schedule.DefaultDir, "job fragment directory")
	stateDir := fs.String("state-dir", schedule.DefaultStateDir, "outcome state directory")
	outputDir := fs.String("output-dir", "", "per-job log directory (empty: console only)")
	runUser := fs.String("run-user", "", "run all jobs as user[:group] (name or id)")
	timeout := fs.String("timeout", "", "kill jobs after this long (eg 30s, 5m)")
	timeoutGrace := fs.String("timeout-grace", "5s", "wait after SIGTERM before SIGKILL")
	tz := fs.String("tz", "", "timezone for schedule matching (default: local)")
	utc := fs.Bool("utc", false, "match schedules in UTC")
	runOnce := fs.String("run-once", "", "run one job by id now and exit with its code")
	list := fs.Bool("list", false, "print registered jobs and exit")
	status := fs.Bool("status", false, "print last outcomes and exit nonzero if any failed")
	reg := fs.Bool("register", false, "register a job from --name/--spec plus command")
	regName := fs.String("name", "", "job name for --register")
	regSpec := fs.String("spec", "", "schedule spec for --register (5 fields or @nickname)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	schedDir := *dir
	if f := fs.Lookup("dir"); f != nil && schedDir == f.DefValue {
		if v := strings.TrimSpace(os.Getenv("CONTAINER_SCHEDULING_LOCATION")); v != "" {
			schedDir = v
		}
	}
	cfg := schedConfig{dir: schedDir, stateDir: *stateDir, outputDir: *outputDir, runSpec: *runUser, tz: *tz, utc: *utc}
	var err error
	if cfg.timeout, err = parseExecDuration(*timeout, "--timeout"); err != nil {
		fmt.Fprintf(os.Stderr, "schedule: %v\n", err)
		return 2
	}
	if cfg.timeoutGrace, err = parseExecDuration(*timeoutGrace, "--timeout-grace"); err != nil {
		fmt.Fprintf(os.Stderr, "schedule: %v\n", err)
		return 2
	}

	switch {
	case *reg:
		return schedRegister(cfg, *regName, *regSpec, fs.Args())
	case *list:
		return schedList(cfg)
	case *status:
		return schedStatus(cfg)
	case *runOnce != "":
		return schedRunOnce(cfg, *runOnce)
	case len(fs.Args()) != 0:
		fmt.Fprintln(os.Stderr, "schedule: unexpected arguments (usage: nfx schedule [--dir D] [--run-once ID])")
		return 2
	default:
		return schedDaemon(cfg)
	}
}

func loadJobs(cfg schedConfig) ([]schedule.Job, map[string]*schedule.Outcome, error) {
	jobs, notices, err := schedule.LoadDir(cfg.dir)
	if err != nil {
		return nil, nil, err
	}
	for _, n := range notices {
		logNoticef("schedule: notice: %s\n", n)
	}
	out, err := schedule.LoadState(cfg.stateDir)
	if err != nil {
		return nil, nil, err
	}
	return jobs, out, nil
}

func schedList(cfg schedConfig) int {
	jobs, _, err := loadJobs(cfg)
	if err != nil {
		logErrorf("schedule: %v\n", err)
		return 1
	}
	for _, j := range jobs {
		fmt.Printf("%-24s %-16s %s\n", j.ID, j.Spec, j.Command)
	}
	return 0
}

func schedStatus(cfg schedConfig) int {
	_, out, err := loadJobs(cfg)
	if err != nil {
		logErrorf("schedule: %v\n", err)
		return 1
	}
	ids := make([]string, 0, len(out))
	for id := range out {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	rc := 0
	for _, id := range ids {
		o := out[id]
		fmt.Printf("%-24s exit=%-3d runs=%-4d last=%s (%dms)\n",
			id, o.LastExit, o.Runs, o.LastRun.Format(time.RFC3339), o.LastMS)
		if o.LastExit != 0 {
			rc = 1
		}
	}
	return rc
}

func schedRegister(cfg schedConfig, name, spec string, rest []string) int {
	if len(rest) > 0 && rest[0] == "--" {
		rest = rest[1:]
	}
	if len(rest) == 0 {
		fmt.Fprintln(os.Stderr, "schedule: --register needs a command (usage: nfx schedule --register --name N --spec S -- cmd...)")
		return 2
	}
	cmd := joinShell(rest)
	path, err := schedule.Register(cfg.dir, name, spec, cmd)
	if err != nil {
		fmt.Fprintf(os.Stderr, "schedule: %v\n", err)
		return 1
	}
	fmt.Printf("registered %s\n", path)
	return 0
}

func joinShell(args []string) string {
	out := ""
	for i, a := range args {
		if i > 0 {
			out += " "
		}
		if needsQuote(a) {
			out += "'" + quoteRepl(a) + "'"
		} else {
			out += a
		}
	}
	return out
}

func needsQuote(a string) bool {
	if a == "" {
		return true
	}
	for _, c := range a {
		switch c {
		case ' ', '\t', '\n', '"', '\'', '$', '`', '\\', '*', '?', '[', ']', '{', '}', '(', ')', '<', '>', '|', '&', ';', '#', '~', '=':
			return true
		}
	}
	return false
}

func quoteRepl(a string) string {
	out := ""
	for _, c := range a {
		if c == '\'' {
			out += "'\\''"
		} else {
			out += string(c)
		}
	}
	return out
}

type jobRunner struct {
	cfg     schedConfig
	mu      sync.Mutex
	out     map[string]*schedule.Outcome
	loc     *time.Location
	ident   *exec.Identity
	running map[string]bool
}

func newRunner(cfg schedConfig, out map[string]*schedule.Outcome) (*jobRunner, error) {
	loc, err := exec.ResolveLocation(cfg.tz, cfg.utc)
	if err != nil {
		return nil, err
	}
	r := &jobRunner{cfg: cfg, out: out, loc: loc, running: map[string]bool{}}
	if cfg.runSpec != "" {
		id, err := exec.ResolveRunUser(cfg.runSpec)
		if err != nil {
			return nil, fmt.Errorf("run-user: %w", err)
		}
		r.ident = id
	}
	return r, nil
}

// run executes one job, honoring @jitter/@delay, @singleton, @retry/@backoff/
// @until and @on-exit, then records the outcome.
func (r *jobRunner) run(j schedule.Job) int {
	if j.Singleton {
		r.mu.Lock()
		if r.running[j.ID] {
			r.mu.Unlock()
			logDebugf("schedule: job %s still running, skipping\n", j.ID)
			return 0
		}
		r.running[j.ID] = true
		r.mu.Unlock()
		defer func() {
			r.mu.Lock()
			delete(r.running, j.ID)
			r.mu.Unlock()
		}()
	}
	if j.Jitter > 0 {
		time.Sleep(time.Duration(time.Now().UnixNano() % int64(j.Jitter)))
	}
	if j.Delay > 0 {
		time.Sleep(j.Delay)
	}
	attempts := j.Retry + 1
	start := time.Now()
	var code int
	for attempt := 1; attempt <= attempts; attempt++ {
		var stdout string
		code, stdout = r.execOnce(j)
		if attempt == attempts || !retryWanted(j.Until, code, stdout) {
			break
		}
		wait := j.Backoff
		if wait <= 0 {
			wait = time.Second
		}
		logDebugf("schedule: job %s exited %d, retry %d/%d in %s\n", j.ID, code, attempt, j.Retry, wait)
		time.Sleep(wait)
	}
	r.mu.Lock()
	schedule.Record(r.out, j.ID, start, code)
	saveErr := schedule.SaveState(r.cfg.stateDir, r.out)
	r.mu.Unlock()
	if saveErr != nil {
		logWarnf("schedule: state: %v\n", saveErr)
	}
	r.runOnExit(j)
	return code
}

func (r *jobRunner) execOnce(j schedule.Job) (int, string) {
	output := ""
	if r.cfg.outputDir != "" {
		output = filepath.Join(r.cfg.outputDir, j.ID+".log")
	}
	timeout, grace := r.cfg.timeout, r.cfg.timeoutGrace
	if j.Timeout > 0 {
		timeout = j.Timeout
	}
	if j.TimeoutGrace > 0 {
		grace = j.TimeoutGrace
	}
	label := jobLabel(j)
	if tag := serviceTag(); tag != "" {
		label = tag + "/" + label
	}
	opts := exec.Options{Prefix: "[" + label + "]", Bare: true, Output: output, Run: r.ident, Loc: r.loc, Timeout: timeout, TimeoutGrace: grace}
	var stdout strings.Builder
	if strings.HasPrefix(j.Until, "stdout~") {
		opts.OutputHook = func(stream, line string) {
			if stream == "stdout" {
				stdout.WriteString(line)
				stdout.WriteByte('\n')
			}
		}
	}
	argv := manifest.SplitArgs(j.Command)
	if len(argv) == 0 {
		logErrorf("schedule: job %s: empty command\n", j.ID)
		return 1, ""
	}
	return exec.Run(opts, argv), stdout.String()
}

func serviceTag() string {
	p := strings.TrimSpace(os.Getenv("NFX_LOG_PREFIX"))
	p = strings.TrimPrefix(p, "[")
	p = strings.TrimSuffix(p, "]")
	return strings.TrimSpace(p)
}

func jobLabel(j schedule.Job) string {
	if j.Prefix != "" {
		return strings.Trim(strings.TrimSpace(j.Prefix), "[]")
	}
	argv := manifest.SplitArgs(j.Command)
	for i := range argv {
		if !isNfxEntrypoint(filepath.Base(argv[i])) {
			continue
		}
		if i+1 >= len(argv) {
			break
		}
		applet := strings.ToLower(argv[i+1])
		if applet == "exec" {
			continue
		}
		if applet == "log" && i+2 < len(argv) {
			switch sub := strings.ToLower(argv[i+2]); sub {
			case "rotate", "ship", "listen":
				return "log" + sub
			}
		}
		return applet
	}
	return j.ID
}

// retryWanted reports whether the job should try again: the @until condition
// is not satisfied yet. Default is "until it exits 0".
func retryWanted(until string, code int, stdout string) bool {
	switch {
	case strings.HasPrefix(until, "stdout~"):
		re, err := regexp.Compile(strings.TrimPrefix(until, "stdout~"))
		return err != nil || !re.MatchString(stdout)
	case strings.HasPrefix(until, "exit"):
		n, err := strconv.Atoi(strings.TrimPrefix(until, "exit"))
		if err != nil {
			return code != 0
		}
		return code != n
	default:
		return code != 0
	}
}

func (r *jobRunner) runOnExit(j schedule.Job) {
	for _, act := range j.OnExit {
		kind, name, ok := strings.Cut(act, ":")
		if !ok || name == "" {
			logWarnf("schedule: job %s: bad @on-exit %q (want stop:NAME|restart:NAME)\n", j.ID, act)
			continue
		}
		var verb string
		switch kind {
		case "stop":
			verb = "down"
		case "restart":
			verb = "restart"
		default:
			logWarnf("schedule: job %s: bad @on-exit %q (want stop:NAME|restart:NAME)\n", j.ID, act)
			continue
		}
		self, err := os.Executable()
		if err != nil {
			self = "nfx"
		}
		if code := exec.Run(exec.Options{Prefix: "[on-exit]"}, []string{self, "service", verb, name}); code != 0 {
			logWarnf("schedule: job %s: @on-exit %s failed (exit %d)\n", j.ID, act, code)
		}
	}
}

// dropCompletedOnce removes @once jobs that already ran according to the
// persisted outcome state.
func dropCompletedOnce(jobs []schedule.Job, out map[string]*schedule.Outcome) []schedule.Job {
	kept := jobs[:0]
	for _, j := range jobs {
		if j.Once {
			if o := out[j.ID]; o != nil && o.Runs > 0 {
				logDebugf("schedule: @once job %s already ran, skipping\n", j.ID)
				continue
			}
		}
		kept = append(kept, j)
	}
	return kept
}

func schedRunOnce(cfg schedConfig, id string) int {
	jobs, out, err := loadJobs(cfg)
	if err != nil {
		logErrorf("schedule: %v\n", err)
		return 1
	}
	jobs = dropCompletedOnce(jobs, out)
	for _, j := range jobs {
		if j.ID == id || j.File == id {
			r, err := newRunner(cfg, out)
			if err != nil {
				fmt.Fprintf(os.Stderr, "schedule: %v\n", err)
				return 1
			}
			return r.run(j)
		}
	}
	logErrorf("schedule: no such job %q\n", id)
	return 1
}

func schedDaemon(cfg schedConfig) int {
	jobs, out, err := loadJobs(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "schedule: %v\n", err)
		return 1
	}
	jobs = dropCompletedOnce(jobs, out)
	r, err := newRunner(cfg, out)
	if err != nil {
		fmt.Fprintf(os.Stderr, "schedule: %v\n", err)
		return 1
	}
	var wg sync.WaitGroup
	fire := func(j schedule.Job) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code := r.run(j)
			if code == 0 {
				logDebugf("schedule: job %s exited %d\n", j.ID, code)
			} else {
				logNoticef("schedule: job %s exited %d\n", j.ID, code)
			}
		}()
	}
	for _, j := range jobs {
		if j.Reboot {
			fmt.Fprintf(os.Stderr, "schedule: @reboot %s\n", j.ID)
			fire(j)
		}
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	var lastMinute time.Time
	for {
		now := time.Now().In(r.loc).Truncate(time.Minute)
		if now.After(lastMinute) {
			lastMinute = now
			for _, j := range jobs {
				if !j.Reboot && j.Minutes != nil && j.Minutes.Due(now) {
					fire(j)
				}
			}
		}
		next := lastMinute.Add(time.Minute)
		timer := time.NewTimer(time.Until(next))
		select {
		case <-sig:
			signal.Stop(sig)
			signal.Stop(hup)
			timer.Stop()
			logDebugf("schedule: shutting down, waiting for jobs\n")
			wg.Wait()
			return 0
		case <-hup:
			timer.Stop()
			nj, nout, err := loadJobs(cfg)
			if err != nil {
				logErrorf("schedule: reload: %v\n", err)
				continue
			}
			jobs = dropCompletedOnce(nj, nout)
			r.mu.Lock()
			r.out = nout
			r.mu.Unlock()
			logDebugf("schedule: reloaded %d job(s)\n", len(jobs))
		case <-timer.C:
		}
	}
}
