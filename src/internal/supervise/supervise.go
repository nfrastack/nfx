// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// s6-style service directories  restarts bounded by max-restarts.
package supervise

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nfrastack/nfx/internal/manifest"
	"github.com/nfrastack/nfx/internal/overrides"
	"github.com/nfrastack/nfx/internal/rotate"
	"github.com/nfrastack/nfx/internal/strftime"
	"os/user"
)

const RestartDelay = time.Second

const FatalExit = 99

const RestartRequestFile = "restart-request"

func WriteRestartRequest(svcDir string, pid int) error {
	return os.WriteFile(filepath.Join(svcDir, RestartRequestFile), []byte(strconv.Itoa(pid)+"\n"), 0o644)
}

func RemoveRestartRequest(svcDir string) {
	os.Remove(filepath.Join(svcDir, RestartRequestFile))
}

func consumeRestartRequest(svcDir string, pid int) bool {
	path := filepath.Join(svcDir, RestartRequestFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	os.Remove(path)
	want, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	return err == nil && want == pid && pid > 0
}

func fatalExit(svc Service, extra []int, code int) bool {
	if code == FatalExit {
		return true
	}
	for _, n := range extra {
		if n == code {
			return true
		}
	}
	data, err := os.ReadFile(filepath.Join(svc.Dir, "fatal-exits"))
	if err != nil {
		return false
	}
	for _, f := range strings.FieldsFunc(string(data), func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	}) {
		if n, err := strconv.Atoi(f); err == nil && n == code {
			return true
		}
	}
	return false
}

type Service struct {
	ID           string
	Dir          string
	Run          string
	ManifestPath string
}

func (s Service) Down() bool {
	_, err := os.Stat(filepath.Join(s.Dir, "down"))
	return err == nil
}

func ShortID(id string) string {
	if i := strings.IndexByte(id, '-'); i > 0 {
		head, tail := id[:i], id[i+1:]
		if tail != "" {
			numeric := true
			for _, c := range head {
				if c < '0' || c > '9' {
					numeric = false
					break
				}
			}
			if numeric {
				return tail
			}
		}
	}
	return id
}

func (s Service) Forever() bool {
	_, err := os.Stat(filepath.Join(s.Dir, "forever"))
	return err == nil
}

func Discover(dir string) ([]Service, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, e := range entries {
		if len(e.Name()) == 0 || e.Name()[0] == '.' {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	var out []Service
	for _, n := range names {
		full := filepath.Join(dir, n)
		st, err := os.Stat(full)
		if err != nil || !st.IsDir() {
			continue
		}
		svc := Service{ID: n, Dir: full, Run: filepath.Join(full, "run")}
		if mp := filepath.Join(full, "service.nfx"); isRegularFile(mp) {
			svc.Run = ""
			svc.ManifestPath = mp
			out = append(out, svc)
			continue
		}
		fi, err := os.Stat(svc.Run)
		if err != nil || fi.IsDir() || fi.Mode()&0o111 == 0 {
			continue
		}
		out = append(out, svc)
	}
	return out, nil
}

type Outcome struct {
	Starts    int
	Restarts  int
	LastExit  int
	LastStart time.Time
	LastMS    int64
	Running   bool
}

type handle struct {
	svc     Service
	pid     int
	running bool
	stop    chan struct{}
	done    chan struct{}
	policy  *manifest.RestartPolicy
	fast    []time.Time
	consec  int
	loaded  bool
	mu      sync.Mutex
	recent  []string
	cmdline string
}

type Runner struct {
	mu          sync.Mutex
	prefix      bool
	svcs        map[string]*handle
	outcomes    map[string]*Outcome
	wg          sync.WaitGroup
	delay       time.Duration
	maxRestarts int
	onStart     func(id string, pid int)
	onEvent     func(id string, code int, count int, restart bool, operator bool, delay time.Duration)
	onRunaway   func(id string, restarts int)
	onFatal     func(id string, code int, restarts int, msg string)
}

func NewRunner(delay time.Duration, maxRestarts int, onStart func(string, int), onEvent func(string, int, int, bool, bool, time.Duration), onRunaway func(string, int), onFatal func(string, int, int, string)) *Runner {
	if delay <= 0 {
		delay = RestartDelay
	}
	return &Runner{
		svcs:        map[string]*handle{},
		outcomes:    map[string]*Outcome{},
		delay:       delay,
		maxRestarts: maxRestarts,
		onStart:     onStart,
		onEvent:     onEvent,
		onRunaway:   onRunaway,
		onFatal:     onFatal,
	}
}

func (r *Runner) SetPrefix(b bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prefix = b
}

func (r *Runner) Outcomes() map[string]Outcome {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]Outcome{}
	for id, o := range r.outcomes {
		out[id] = *o
	}
	return out
}

func (r *Runner) outcome(id string) *Outcome {
	o, ok := r.outcomes[id]
	if !ok {
		o = &Outcome{}
		r.outcomes[id] = o
	}
	return o
}

func (r *Runner) Sync(desired []Service) {
	want := map[string]Service{}
	for _, s := range desired {
		if !s.Down() {
			want[s.ID] = s
		}
	}
	r.mu.Lock()
	for id, h := range r.svcs {
		if _, ok := want[id]; !ok {
			delete(r.svcs, id)
			close(h.stop)
		}
	}
	for id, s := range want {
		if _, ok := r.svcs[id]; !ok {
			h := &handle{svc: s, stop: make(chan struct{}), done: make(chan struct{})}
			r.svcs[id] = h
			r.wg.Add(1)
			go r.manage(h)
		}
	}
	r.mu.Unlock()
}

func (r *Runner) StopAll() {
	r.mu.Lock()
	for id, h := range r.svcs {
		delete(r.svcs, id)
		close(h.stop)
	}
	r.mu.Unlock()
	r.wg.Wait()
}

func (r *Runner) Wait() { r.wg.Wait() }

func (r *Runner) manage(h *handle) {
	defer r.wg.Done()
	defer close(h.done)
	id := h.svc.ID
	r.mu.Lock()
	o := r.outcome(id)
	o.Starts++
	r.mu.Unlock()
	starts := 0
	for {
		starts++
		select {
		case <-h.stop:
			return
		default:
		}
		r.waitAfter(h)
		r.mu.Lock()
		o := r.outcome(id)
		o.Running = true
		h.running = true
		r.mu.Unlock()
		started := time.Now()
		r.mu.Lock()
		pfx := ""
		if r.prefix {
			pfx = id
		}
		r.mu.Unlock()
		if !h.loaded {
			h.loaded = true
			policy, perr := resolvePolicy(h.svc)
			h.policy = policy
			if perr != nil {
				if r.onFatal != nil {
					r.onFatal(id, FatalExit, starts, perr.Error())
				} else if r.onEvent != nil {
					r.onEvent(id, FatalExit, starts, false, false, 0)
				}
				return
			}
		}
		sink := func(line string) {
			h.mu.Lock()
			h.recent = append(h.recent, line)
			if len(h.recent) > maxRecentLines {
				h.recent = append([]string{}, h.recent[len(h.recent)-maxRecentLines:]...)
			}
			h.mu.Unlock()
		}
		code, cmdline := launch(h.svc, nil, h.stop, func(pid int) {
			h.mu.Lock()
			h.pid = pid
			h.mu.Unlock()
			if r.onStart != nil {
				r.onStart(id, pid)
			}
			runProcessHelper(id, starts)
		}, starts, sink, pfx)
		h.mu.Lock()
		h.cmdline = cmdline
		h.mu.Unlock()
		runProcessHelper(id, starts)
		r.mu.Lock()
		h.running = false
		o = r.outcome(id)
		o.Running = false
		o.LastExit = code
		o.LastStart = started
		o.LastMS = time.Since(started).Milliseconds()
		r.mu.Unlock()
		operatorRestart := consumeRestartRequest(h.svc.Dir, h.pid)
		select {
		case <-h.stop:
			if r.onEvent != nil {
				r.onEvent(id, code, starts, false, operatorRestart, 0)
			}
			return
		default:
		}
		lifetime := time.Since(started)
		restart, delay, stopKind := r.decide(h, o, code, lifetime, operatorRestart)
		switch stopKind {
		case stopFatal:
			if r.onEvent != nil {
				r.onEvent(id, code, starts, false, operatorRestart, 0)
			}
			r.fatal(id, h, code, lifetime)
			return
		case stopRunaway:
			if r.onEvent != nil {
				r.onEvent(id, code, starts, false, operatorRestart, 0)
			}
			if h.policy != nil {
				r.fatal(id, h, code, lifetime)
			} else {
				dumpRecent(id, h)
				if r.onRunaway != nil {
					r.onRunaway(id, o.Restarts)
				}
			}
			return
		}
		if r.onEvent != nil {
			r.onEvent(id, code, starts, restart, operatorRestart, delay)
		}
		if !restart {
			return
		}
		select {
		case <-h.stop:
			return
		case <-time.After(delay):
		}
	}
}

type stopKind int

const (
	stopNone stopKind = iota
	stopFatal
	stopRunaway
)

func (r *Runner) decide(h *handle, o *Outcome, code int, lifetime time.Duration, operatorRestart bool) (restart bool, delay time.Duration, kind stopKind) {
	if operatorRestart {
		return true, 0, stopNone
	}
	var extra []int
	oneshot := false
	if h.policy != nil {
		extra = h.policy.FatalExits
		oneshot = h.policy.Oneshot
	}
	if oneshot && code == 0 {
		return false, 0, stopNone
	}
	if fatalExit(h.svc, extra, code) {
		return false, 0, stopFatal
	}
	if h.policy != nil {
		if lifetime >= h.policy.MinUptime {
			h.fast, h.consec = nil, 0
		} else {
			now := time.Now()
			h.fast = append(h.fast, now)
			h.fast = manifest.PruneBursts(now, h.policy.Window, h.fast)
			h.consec++
			if len(h.fast) >= h.policy.Burst {
				return false, 0, stopFatal
			}
		}
	}
	o.Restarts++
	effMax, effForever := r.maxRestarts, h.svc.Forever()
	delay = r.delay
	if h.policy != nil {
		if h.policy.Restarts >= 0 {
			effMax = h.policy.Restarts
		}
		if h.policy.ForeverSet {
			effForever = h.policy.Forever
		}
		delay = manifest.BackoffFor(h.policy.Backoff, h.policy.BackoffMax, h.consec)
	}
	if !effForever && effMax > 0 && o.Restarts >= effMax {
		return false, 0, stopRunaway
	}
	return true, delay, stopNone
}

func (r *Runner) fatal(id string, h *handle, code int, lifetime time.Duration) {
	if r.onFatal == nil || h.policy == nil {
		return
	}
	dumpRecent(id, h)
	msg := h.policy.FatalMessage
	r.onFatal(id, code, len(h.fast), fmt.Sprintf("%s (exit %d after %s)", msg, code, lifetime.Truncate(time.Millisecond)))
}

func dumpRecent(id string, h *handle) {
	if !showOutputFinal() {
		return
	}
	h.mu.Lock()
	lines := append([]string{}, h.recent...)
	cmdline := h.cmdline
	h.mu.Unlock()
	if strings.TrimSpace(cmdline) != "" {
		fmt.Fprintf(os.Stderr, "supervise: %s: command: %s\n", ShortID(id), cmdline)
	}
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "supervise: %s: last %d line(s) before leaving down:\n", ShortID(id), len(lines))
	for _, l := range lines {
		fmt.Fprintf(os.Stderr, "supervise: %s: | %s\n", ShortID(id), l)
	}
}

const maxRecentLines = 50

type teeLines struct {
	w    io.Writer
	sink func(string)
	buf  []byte
}

func (t *teeLines) Write(b []byte) (int, error) {
	n, err := t.w.Write(b)
	if n > 0 {
		t.buf = append(t.buf, b[:n]...)
		for {
			i := -1
			for j, c := range t.buf {
				if c == '\n' {
					i = j
					break
				}
			}
			if i < 0 {
				break
			}
			t.sink(string(t.buf[:i]))
			t.buf = append([]byte(nil), t.buf[i+1:]...)
		}
	}
	return n, err
}

func showOutputFinal() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CONTAINER_PROCESS_RUNAWAY_SHOW_OUTPUT_FINAL"))) {
	case "false", "no", "0":
		return false
	}
	return true
}

func helperEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CONTAINER_ENABLE_PROCESS_HELPER"))) {
	case "false", "no", "0":
		return false
	}
	return true
}

func runProcessHelper(id string, count int) {
	if !helperEnabled() {
		return
	}
	dir := strings.TrimSpace(os.Getenv("CONTAINER_PROCESS_HELPER_PATH"))
	if dir == "" {
		dir = "/container/processhelper/"
	}
	name := ShortID(id)
	script := os.Getenv("CONTAINER_PROCESS_HELPER_SCRIPT")
	cands := []string{filepath.Join(dir, name)}
	if script != "" {
		cands = append(cands, filepath.Join(dir, script))
	} else {
		cands = append(cands, filepath.Join(dir, "processhelper.sh"))
	}
	var helper string
	for _, c := range cands {
		fi, err := os.Stat(c)
		if err != nil || fi.IsDir() || fi.Mode().Perm()&0o111 == 0 {
			continue
		}
		helper = c
		break
	}
	if helper == "" {
		return
	}
	host, _ := os.Hostname()
	now := time.Now()
	df := os.Getenv("CONTAINER_PROCESS_HELPER_DATE_FMT")
	if df == "" {
		df = "%Y-%m-%d"
	}
	tf := os.Getenv("CONTAINER_PROCESS_HELPER_TIME_FMT")
	if tf == "" {
		tf = "%H:%M:%S"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, helper,
		strftime.Format(now, df), strftime.Format(now, tf),
		name, strconv.Itoa(count), host)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	_ = cmd.Run()
}

func mergedEnv(svc Service) map[string]string {
	base := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			base[k] = v
		}
	}
	return overrides.Apply(base, overrides.LoadGlobal(), overrides.LoadService(svc.ID))
}

func applyLogTypeOverride(svc Service, r *manifest.Resolved) {
	lt, ok := overrides.LogType(svc.ID)
	if !ok {
		return
	}
	if (lt == "file" || lt == "both") && strings.TrimSpace(r.Log.Path) == "" {
		fmt.Fprintf(os.Stderr, "supervise: %s: ignoring log-type override %q (manifest has no log path)\n", svc.ID, lt)
		return
	}
	r.Log.Type = lt
}

func resolvePolicy(svc Service) (*manifest.RestartPolicy, error) {
	if svc.ManifestPath == "" {
		return nil, nil
	}
	data, err := os.ReadFile(svc.ManifestPath)
	if err != nil {
		return nil, err
	}
	f, err := manifest.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", svc.ManifestPath, err)
	}
	base := mergedEnv(svc)
	r, err := manifest.Resolve(f, base)
	if err != nil {
		return nil, err
	}
	if !r.Restart.Present {
		return nil, nil
	}
	p := r.Restart
	return &p, nil
}

type prefixWriter struct {
	w      *os.File
	prefix string
	buf    []byte
}

func (p *prefixWriter) Write(b []byte) (int, error) {
	p.buf = append(p.buf, b...)
	for {
		i := -1
		for j, c := range p.buf {
			if c == '\n' {
				i = j
				break
			}
		}
		if i < 0 {
			break
		}
		line := append([]byte(p.prefix), p.buf[:i+1]...)
		if _, err := p.w.Write(line); err != nil {
			return 0, err
		}
		p.buf = append([]byte(nil), p.buf[i+1:]...)
	}
	return len(b), nil
}

func isRegularFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

func manifestCmd(svc Service, self string, environ, extraEnv []string) (*exec.Cmd, manifest.Resolved, error) {
	var r manifest.Resolved
	data, err := os.ReadFile(svc.ManifestPath)
	if err != nil {
		return nil, r, err
	}
	f, err := manifest.Parse(data)
	if err != nil {
		return nil, r, err
	}
	base := map[string]string{}
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			base[k] = v
		}
	}
	r, err = manifest.Resolve(f, base)
	if err != nil {
		return nil, r, err
	}
	applyLogTypeOverride(svc, &r)
	if r.Log.Rotate && (r.Log.Type == "file" || r.Log.Type == "both") {
		if err := registerLogRotate(svc, r); err != nil {
			return nil, r, err
		}
	}
	argv := manifest.ExecArgv(svc.ID, r)
	if sep := indexDashDash(argv); sep > 2 {
		opts := argv[2:sep]
		argsFile := filepath.Join(manifest.StateDir(), "nfx", "exec-"+ShortID(svc.ID)+".args")
		lines := make([]string, 0, len(opts))
		for _, o := range opts {
			if o == "" {
				lines = append(lines, `""`)
				continue
			}
			lines = append(lines, o)
		}
		if err := os.MkdirAll(filepath.Dir(argsFile), 0o755); err == nil {
			if err := os.WriteFile(argsFile, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err == nil {
				argv = append(append([]string{"exec", "run", "@" + argsFile}, argv[sep:]...), "")
				argv = argv[:len(argv)-1]
			}
		}
	}
	cmd := exec.Command(self, argv...)
	if r.Title != "" {
		cmd.Args[0] = strings.ReplaceAll(r.Title, "%s", ShortID(svc.ID))
	}
	if r.Dir != "" {
		cmd.Dir = r.Dir
	} else {
		cmd.Dir = svc.Dir
	}
	env := append(append([]string{}, environ...), extraEnv...)
	env = append(env, manifest.LogEnv(ShortID(svc.ID), r)...)
	for _, p := range r.Env {
		env = append(env, p.Key+"="+p.Value)
	}
	for k, v := range overrides.LoadService(svc.ID) {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	if r.Title == "" {
		if cn := environValue(env, "CONTAINER_NAME"); cn != "" {
			cmd.Args[0] = ShortID(svc.ID) + "-" + cn
		}
	}
	return cmd, r, nil
}

func registerLogRotate(svc Service, r manifest.Resolved) error {
	user, group := splitOwner(r.Log.Owner)
	if user != "" && group == "" {
		g, err := primaryGroup(user)
		if err != nil {
			return err
		}
		group = g
	}
	var compress *bool
	if r.Log.RotateCompressSet {
		compress = &r.Log.RotateCompress
	}
	_, err := rotate.RegisterFragment(rotate.DefaultDir, ShortID(svc.ID),
		r.Log.Path, "", user, group, r.Log.RotateKeep, compress, true)
	return err
}

func splitOwner(spec string) (string, string) {
	u, g, _ := strings.Cut(strings.TrimSpace(spec), ":")
	return strings.TrimSpace(u), strings.TrimSpace(g)
}

func primaryGroup(username string) (string, error) {
	u, err := user.Lookup(username)
	if err != nil {
		return "", err
	}
	g, err := user.LookupGroupId(u.Gid)
	if err != nil {
		return "", err
	}
	return g.Name, nil
}

func buildCmd(svc Service, extraEnv []string) (cmd *exec.Cmd, r manifest.Resolved, suppressPrefix bool, err error) {
	if svc.ManifestPath != "" {
		self, serr := os.Executable()
		if serr != nil {
			return nil, r, false, serr
		}
		environ := append(overrides.EnvList(mergedEnv(svc)), extraEnv...)
		mc, mr, merr := manifestCmd(svc, self, environ, nil)
		if merr != nil {
			return nil, r, false, merr
		}
		return mc, mr, true, nil
	}
	c := exec.Command(svc.Run)
	c.Dir = svc.Dir
	c.Env = append(overrides.EnvList(mergedEnv(svc)), extraEnv...)
	return c, r, false, nil
}

func launch(svc Service, extraEnv []string, stop chan struct{}, onStart func(int), startNum int, sink func(string), prefix ...string) (int, string) {
	tag := ""
	if len(prefix) > 0 {
		tag = ShortID(prefix[0])
	}
	cmd, resolved, suppress, err := buildCmd(svc, extraEnv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "supervise: %s: %v\n", svc.ID, err)
		return FatalExit, ""
	}
	cmdline := strings.Join(cmd.Args, " ")
	if svc.ManifestPath != "" && !resolved.Restart.Oneshot && !resolved.Restart.QuietStart {
		name := resolved.Name
		if name == "" {
			name = ShortID(svc.ID)
		}
		startTag := "\033[32m[STARTING]\033[0m"
		if os.Getenv("CONTAINER_COLORIZE_OUTPUT") == "FALSE" {
			startTag = "[STARTING]"
		}
		fmt.Fprintf(os.Stderr, "%s %s [%d] %s\n", time.Now().Format("2006-01-02T15:04:05"), startTag, startNum, manifest.BannerExtra(name, resolved.Version, resolved.VersionExtra))
		if lt := resolved.Log.Type; (lt == "file" || lt == "both") && strings.TrimSpace(resolved.Log.Path) != "" {
			logPrefix, _ := manifest.ResolveConsolePrefix(ShortID(svc.ID), resolved)
			if strings.TrimSpace(logPrefix) == "" {
				logPrefix = "[" + ShortID(svc.ID) + "]"
			}
			targets := make([]string, 0, 2)
			if lt == "both" {
				targets = append(targets, "console")
			}
			targets = append(targets, resolved.Log.Path)
			fmt.Fprintf(os.Stderr, "%s %s -> log: %s (%s)\n",
				time.Now().Format("2006-01-02T15:04:05"), logPrefix,
				strings.Join(targets, " + "), lt)
		}
	}
	if suppress {
		tag = ""
	}
	cmd.Stdin = nil
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if tag != "" {
		cmd.Stdout = &prefixWriter{w: os.Stdout, prefix: "[" + tag + "] "}
		cmd.Stderr = &prefixWriter{w: os.Stderr, prefix: "[" + tag + "] "}
	}
	if sink != nil {
		cmd.Stdout = &teeLines{w: cmd.Stdout, sink: sink}
		cmd.Stderr = &teeLines{w: cmd.Stderr, sink: sink}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "supervise: %s: start: %v\n", svc.ID, err)
		return 127, cmdline
	}
	if onStart != nil {
		onStart(cmd.Process.Pid)
	}
	done := make(chan int, 1)
	go func() {
		err := cmd.Wait()
		code := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				code = 127
			}
		}
		done <- code
	}()
	select {
	case code := <-done:
		return code, cmdline
	case <-stop:
		syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		select {
		case code := <-done:
			return code, cmdline
		case <-time.After(10 * time.Second):
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-done
			return 143, cmdline
		}
	}
}

func indexDashDash(argv []string) int {
	for i, a := range argv {
		if a == "--" {
			return i
		}
	}
	return -1
}

func environValue(env []string, key string) string {
	prefix := key + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return strings.TrimSpace(kv[len(prefix):])
		}
	}
	return ""
}

func splitSvcIDs(s string) []string {
	var out []string
	for _, d := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	}) {
		if d = strings.TrimSpace(d); d != "" {
			out = append(out, d)
		}
	}
	return out
}

func (r *Runner) waitAfter(h *handle) {
	if h.svc.ManifestPath == "" {
		return
	}
	data, err := os.ReadFile(h.svc.ManifestPath)
	if err != nil {
		return
	}
	f, err := manifest.Parse(data)
	if err != nil {
		return
	}
	deps := splitSvcIDs(f.After)
	for _, other := range r.svcs {
		if other.svc.ManifestPath == "" || other.svc.ID == h.svc.ID {
			continue
		}
		odata, oerr := os.ReadFile(other.svc.ManifestPath)
		if oerr != nil {
			continue
		}
		of, perr := manifest.Parse(odata)
		if perr != nil {
			continue
		}
		for _, b := range splitSvcIDs(of.Before) {
			if b == h.svc.ID {
				deps = append(deps, other.svc.ID)
			}
		}
	}
	for _, dep := range deps {
		for {
			r.mu.Lock()
			dh, ok := r.svcs[dep]
			running := ok && dh.running
			r.mu.Unlock()
			if !ok || running {
				break
			}
			select {
			case <-h.stop:
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
}
