// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package exec

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nfrastack/nfx/internal/linesel"
	"github.com/nfrastack/nfx/internal/overrides"
	"github.com/nfrastack/nfx/internal/rstamp"
	"github.com/nfrastack/nfx/internal/strftime"
)

type Identity struct {
	UID int
	GID int
}

type Options struct {
	Incremental      bool
	SinceStart       bool
	Relative         bool
	ISO8601          bool
	RFC3339          bool
	Format           string
	FormatSet        bool
	Prefix           string
	StripPrefix      string
	Bare             bool
	FilePrefix       string
	FilePrefixSet    bool
	FileFormat       string
	FileFormatSet    bool
	StripANSIConsole bool
	StripANSIFile    bool
	Output           string
	Truncate         bool
	Mode             os.FileMode
	ModeSet          bool
	Run              *Identity
	RunSpec          string
	OutputOwner      *Identity
	Quiet            bool
	LinesHead        string
	LinesTail        int
	StripPrefixEcho  string
	Loc              *time.Location
	Timeout          time.Duration
	TimeoutGrace     time.Duration
	OutputHook       func(stream, line string)
	ExitHook         func(code int)
	ServiceID        string
	LogType          string
}

type sink struct {
	mu        sync.Mutex
	consoleOn bool
	fileOn    bool
	f         *os.File
	fmu       sync.Mutex
	opts      Options
	curType   string
	openErr   bool
}

func routingFor(t string) (console, file bool) {
	switch t {
	case "file":
		return false, true
	case "both":
		return true, true
	case "console":
		return true, false
	case "none":
		return false, false
	}
	return true, false
}

func (s *sink) state() (bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.consoleOn, s.fileOn
}

func (s *sink) write(b []byte) error {
	s.fmu.Lock()
	defer s.fmu.Unlock()
	if s.f == nil {
		return nil
	}
	_, err := s.f.Write(b)
	return err
}

func (s *sink) apply(t string) {
	consoleOn, fileOn := routingFor(t)
	s.mu.Lock()
	if t == s.curType {
		s.mu.Unlock()
		return
	}
	s.curType = t
	s.consoleOn = consoleOn
	s.fileOn = fileOn
	path := s.opts.Output
	s.mu.Unlock()
	s.fmu.Lock()
	needFile := fileOn && s.f == nil && path != ""
	s.fmu.Unlock()
	if fileOn && path == "" {
		fmt.Fprintf(os.Stderr, "exec: log type %s needs a log path, staying on console\n", t)
		s.mu.Lock()
		s.consoleOn = true
		s.fileOn = false
		s.mu.Unlock()
		return
	}
	if needFile {
		f, err := openOutput(s.opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "exec: cannot open log %s: %v (continuing without file sink)\n", path, err)
			s.mu.Lock()
			s.fileOn = false
			s.mu.Unlock()
			return
		}
		s.fmu.Lock()
		s.f = f
		s.fmu.Unlock()
	}
}

func (s *sink) watch(stop <-chan struct{}, initial string) {
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			eff := initial
			if v, ok := overrides.LogType(s.opts.ServiceID); ok {
				eff = v
			}
			s.apply(eff)
		}
	}
}

func ResolveLocation(tz string, utc bool) (*time.Location, error) {
	if tz != "" {
		loc, err := time.LoadLocation(tz)
		if err != nil {
			return nil, fmt.Errorf("unknown timezone %q (is tzdata installed?)", tz)
		}
		return loc, nil
	}
	if env := os.Getenv("TZ"); env != "" {
		loc, err := time.LoadLocation(env)
		if err != nil {
			return nil, fmt.Errorf("unknown timezone %q in $TZ (is tzdata installed?)", env)
		}
		return loc, nil
	}
	if env := os.Getenv("TIMEZONE"); env != "" {
		loc, err := time.LoadLocation(env)
		if err != nil {
			return nil, fmt.Errorf("unknown timezone %q (is tzdata installed?)", env)
		}
		return loc, nil
	}
	if utc {
		return time.UTC, nil
	}
	return time.Local, nil
}

func ResolveRunUser(spec string) (*Identity, error) {
	if spec == "" {
		return nil, nil
	}
	u, g, hasGroup := splitUserGroup(spec)
	if u == "" {
		return nil, fmt.Errorf("bad --run-user %q (want USER[:GROUP])", spec)
	}
	return lookupIdentity(u, g, hasGroup, "--run-user", true)
}

func ResolveOutputUser(userSpec, groupOverride string) (*Identity, error) {
	if userSpec == "" && groupOverride == "" {
		return nil, nil
	}
	u, g, hasGroup := splitUserGroup(userSpec)
	if userSpec != "" && u == "" {
		return nil, fmt.Errorf("bad --output-user %q (want USER[:GROUP])", userSpec)
	}
	if hasGroup && groupOverride != "" {
		return nil, fmt.Errorf("--output-user group %q conflicts with --output-group %q", g, groupOverride)
	}
	effGroup, effHasGroup := g, hasGroup
	if groupOverride != "" {
		effGroup, effHasGroup = groupOverride, true
	}
	return lookupIdentity(u, effGroup, effHasGroup, "--output-user/--output-group", false)
}

func splitUserGroup(spec string) (user, group string, hasGroup bool) {
	u, g, found := strings.Cut(spec, ":")
	return u, g, found
}

func lookupIdentity(userPart, groupPart string, hasGroup bool, flag string, requireUser bool) (*Identity, error) {
	var uid, gid = -1, -1
	if userPart != "" {
		if n, err := strconv.Atoi(userPart); err == nil {
			uid, gid = n, n
			if groupPart == "" {
				if u, lerr := user.LookupId(userPart); lerr == nil {
					if g, cerr := strconv.Atoi(u.Gid); cerr == nil {
						gid = g
					}
				}
			}
		} else {
			u, err := user.Lookup(userPart)
			if err != nil {
				return nil, fmt.Errorf("unknown user %q (%s)", userPart, flag)
			}
			uid, _ = strconv.Atoi(u.Uid)
			gid, _ = strconv.Atoi(u.Gid)
		}
	} else if requireUser {
		return nil, fmt.Errorf("bad %s (want USER[:GROUP])", flag)
	}
	if hasGroup && groupPart != "" {
		if n, err := strconv.Atoi(groupPart); err == nil {
			gid = n
		} else {
			g, err := user.LookupGroup(groupPart)
			if err != nil {
				return nil, fmt.Errorf("unknown group %q (%s)", groupPart, flag)
			}
			gid, _ = strconv.Atoi(g.Gid)
		}
	}
	if uid == -1 && gid == -1 {
		return nil, fmt.Errorf("bad %s (want USER[:GROUP])", flag)
	}
	return &Identity{UID: uid, GID: gid}, nil
}

type stamper struct {
	mu    sync.Mutex
	opts  Options
	start time.Time
	prev  time.Time
	rw    rstamp.Rewriter
}

func newStamper(opts Options) *stamper {
	now := time.Now()
	return &stamper{opts: opts, start: now, prev: now}
}

func (s *stamper) now() time.Time {
	return time.Now().In(s.opts.Loc)
}

func (s *stamper) stampLocked() string {
	now := s.now()
	var out string
	switch {
	case s.opts.ISO8601, s.opts.RFC3339:
		out = now.Format(time.RFC3339Nano)
	case s.opts.Incremental:
		out = strftime.FormatDuration(now.Sub(s.prev), s.opts.Format)
	case s.opts.SinceStart:
		out = strftime.FormatDuration(now.Sub(s.start), s.opts.Format)
	default:
		out = strftime.Format(now, s.opts.Format)
	}
	s.prev = now
	return out
}

func (s *stamper) rewriteLocked(line []byte) string {
	now := s.now()
	loc := s.opts.Loc
	switch {
	case s.opts.ISO8601, s.opts.RFC3339:
		return string(s.rw.RewriteLine(loc, now, line, func(_, _, cur time.Time) string {
			return cur.Format(time.RFC3339Nano)
		}))
	case s.opts.Incremental:
		return string(s.rw.RewriteLine(loc, now, line, func(_, prev, cur time.Time) string {
			return strftime.FormatDuration(cur.Sub(prev), s.opts.Format)
		}))
	case s.opts.SinceStart:
		return string(s.rw.RewriteLine(loc, now, line, func(first, _, cur time.Time) string {
			return strftime.FormatDuration(cur.Sub(first), s.opts.Format)
		}))
	case s.opts.FormatSet:
		return string(s.rw.RewriteLine(loc, now, line, func(_, _, cur time.Time) string {
			return strftime.Format(cur, s.opts.Format)
		}))
	default:
		return string(s.rw.RewriteLine(loc, now, line, func(_, _, cur time.Time) string {
			return rstamp.Ago(now.Sub(cur))
		}))
	}
}

func Run(opts Options, cmdArgs []string) int {
	var stripRe *regexp.Regexp
	if opts.StripPrefix != "" {
		re, err := regexp.Compile(opts.StripPrefix)
		if err != nil {
			fmt.Fprintf(os.Stderr, "exec: bad --strip-prefix %q: %v\n", opts.StripPrefix, err)
			return 2
		}
		stripRe = re
	}
	var stripEchoRe *regexp.Regexp
	if opts.StripPrefixEcho != "" {
		re, err := regexp.Compile(opts.StripPrefixEcho)
		if err != nil {
			fmt.Fprintf(os.Stderr, "exec: bad --strip-prefix-echo %q: %v\n", opts.StripPrefixEcho, err)
			return 2
		}
		stripEchoRe = re
	}
	st := newStamper(opts)

	sk := &sink{opts: opts, curType: opts.LogType}
	if opts.LogType != "" {
		sk.consoleOn, sk.fileOn = routingFor(opts.LogType)
		if sk.fileOn && opts.Output == "" {
			fmt.Fprintf(os.Stderr, "exec: log type %s needs --output, staying on console\n", opts.LogType)
			sk.consoleOn, sk.fileOn = true, false
		}
	} else {
		sk.consoleOn = !opts.Quiet
		sk.fileOn = opts.Output != ""
	}
	if sk.fileOn && opts.Output != "" {
		f, err := openOutput(opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "exec: %v\n", err)
			return 1
		}
		sk.f = f
		defer f.Close()
	}
	stopWatch := make(chan struct{})
	if opts.ServiceID != "" && opts.LogType != "" {
		go sk.watch(stopWatch, opts.LogType)
	}
	defer close(stopWatch)

	prefix := ""
	if opts.Prefix != "" {
		prefix = opts.Prefix + " "
	}
	filePrefix := prefix
	if opts.FilePrefixSet {
		filePrefix = ""
		if opts.FilePrefix != "" {
			filePrefix = opts.FilePrefix + " "
		}
	}
	fileSt := st
	if opts.FileFormatSet {
		fopts := opts
		fopts.Format = opts.FileFormat
		fopts.FormatSet = opts.FileFormat != ""
		fopts.Bare = opts.FileFormat == ""
		fileSt = newStamper(fopts)
	}

	cmd := exec.Command(cmdArgs[0], cmdArgs[1:]...)
	cmd.Stdin = os.Stdin
	attr := &syscall.SysProcAttr{}
	isolated := stdinPiped()
	attr.Setpgid = isolated
	if opts.Run != nil && os.Geteuid() == 0 {
		attr.Credential = &syscall.Credential{
			Uid:         uint32(opts.Run.UID),
			Gid:         uint32(opts.Run.GID),
			NoSetGroups: true,
		}
	}
	cmd.SysProcAttr = attr
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		fmt.Fprintf(os.Stderr, "exec: %v\n", err)
		return 1
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		fmt.Fprintf(os.Stderr, "exec: %v\n", err)
		return 1
	}
	if err := cmd.Start(); err != nil {
		if opts.Run != nil && os.IsPermission(err) {
			fmt.Fprintf(os.Stderr, "exec: cannot switch to --run-user %q (need privilege)\n", opts.RunSpec)
			return 1
		}
		fmt.Fprintf(os.Stderr, "exec: %v\n", err)
		return 1
	}
	forwardSignals(cmd, isolated)

	var timedOut atomic.Bool
	if opts.Timeout > 0 {
		grace := opts.TimeoutGrace
		if grace <= 0 {
			grace = 5 * time.Second
		}
		time.AfterFunc(opts.Timeout, func() {
			if cmd.ProcessState != nil {
				return
			}
			if isolated {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			} else {
				_ = cmd.Process.Signal(syscall.SIGTERM)
			}
			timedOut.Store(true)
			time.AfterFunc(grace, func() {
				if cmd.ProcessState != nil {
					return
				}
				if isolated {
					_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				} else {
					_ = cmd.Process.Signal(syscall.SIGKILL)
				}
			})
		})
	}
	echo, echoErr := newEchoBuffer(opts.LinesHead, opts.LinesTail)
	if echoErr != nil {
		fmt.Fprintf(os.Stderr, "exec: %v\n", echoErr)
		return 2
	}
	var wg sync.WaitGroup
	wg.Add(2)
	var stdoutErr, stderrErr error
	go func() {
		defer wg.Done()
		stdoutErr = copyStamped(st, fileSt, stripRe, stripEchoRe, stdoutPipe, os.Stdout, sk, prefix, filePrefix, opts.StripANSIConsole, opts.StripANSIFile, "stdout", opts.OutputHook, echo)
	}()
	go func() {
		defer wg.Done()
		stderrErr = copyStamped(st, fileSt, stripRe, stripEchoRe, stderrPipe, os.Stderr, sk, prefix, filePrefix, opts.StripANSIConsole, opts.StripANSIFile, "stderr", opts.OutputHook, echo)
	}()
	wg.Wait()
	if echo != nil {
		echo.flushTail()
	}

	exit := 0
	if err := cmd.Wait(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exit = ee.ExitCode()
		} else {
			fmt.Fprintf(os.Stderr, "exec: %v\n", err)
			return 1
		}
	}
	if timedOut.Load() && exit != 0 {
		fmt.Fprintf(os.Stderr, "exec: timed out after %s\n", opts.Timeout)
		exit = 124
	}
	if opts.ExitHook != nil {
		opts.ExitHook(exit)
	}
	if stdoutErr != nil {
		fmt.Fprintf(os.Stderr, "exec: stdout: %v\n", stdoutErr)
	}
	if stderrErr != nil {
		fmt.Fprintf(os.Stderr, "exec: stderr: %v\n", stderrErr)
	}
	if exit == 0 && (stdoutErr != nil || stderrErr != nil) {
		return 1
	}
	return exit
}

var ansiFileRe = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")

func stripIf(on bool, re *regexp.Regexp, b []byte) []byte {
	if on && re != nil {
		return re.ReplaceAll(b, nil)
	}
	return b
}

type echoLine struct {
	idx int64
	b   []byte
	w   io.Writer
}

type echoBuffer struct {
	mu        sync.Mutex
	head      linesel.Selector
	tailLimit int
	seen      int
	nextIdx   int64
	headIdx   map[int64]struct{}
	ring      []echoLine
}

func newEchoBuffer(headSpec string, tail int) (*echoBuffer, error) {
	sel, err := linesel.Parse(headSpec)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(headSpec) == "" && tail <= 0 {
		return nil, nil
	}
	return &echoBuffer{head: sel, tailLimit: tail, headIdx: map[int64]struct{}{}}, nil
}

const echoTimestampFormat = "2006-01-02.15:04:05"

func echoEnvelope(prefix string, msg []byte) []byte {
	out := make([]byte, 0, len(echoTimestampFormat)+1+len(prefix)+len(msg)+1)
	out = append(out, time.Now().Format(echoTimestampFormat)...)
	out = append(out, ' ')
	out = append(out, prefix...)
	out = append(out, msg...)
	out = append(out, '\n')
	return out
}

func (e *echoBuffer) emit(line []byte, w io.Writer) {
	e.mu.Lock()
	idx := e.nextIdx
	e.nextIdx++
	e.seen++
	showHead := e.head != nil && e.head(e.seen)
	if showHead {
		e.headIdx[idx] = struct{}{}
	}
	if e.tailLimit > 0 {
		cp := append([]byte(nil), line...)
		e.ring = append(e.ring, echoLine{idx: idx, b: cp, w: w})
		if len(e.ring) > e.tailLimit {
			e.ring = e.ring[len(e.ring)-e.tailLimit:]
		}
	}
	e.mu.Unlock()
	if showHead {
		_, _ = w.Write(line)
	}
}

func (e *echoBuffer) flushTail() {
	e.mu.Lock()
	out := make([]echoLine, 0, len(e.ring))
	for _, l := range e.ring {
		if _, printedAsHead := e.headIdx[l.idx]; printedAsHead {
			continue
		}
		out = append(out, l)
	}
	e.mu.Unlock()
	for _, l := range out {
		_, _ = l.w.Write(l.b)
	}
}

func copyStamped(st, fileSt *stamper, stripRe, stripEchoRe *regexp.Regexp, src io.Reader, console io.Writer, sk *sink, prefix, filePrefix string, stripANSIConsole, stripANSIFile bool, stream string, hook func(string, string), echo *echoBuffer) error {
	br := bufio.NewReaderSize(src, 64*1024)
	var buf, fbuf []byte
	var firstErr error
	fail := func(err error) {
		if firstErr == nil {
			firstErr = err
		}
	}
	consoleOK := true
	for {
		chunk, err := br.ReadBytes('\n')
		if len(chunk) > 0 {
			line := chunk
			if chunk[len(chunk)-1] == '\n' {
				line = chunk[:len(chunk)-1]
			}
			hookLine := line
			if stripRe != nil {
				hookLine = stripRe.ReplaceAll(hookLine, nil)
			}
			if hook != nil {
				hook(stream, string(hookLine))
			}
			consoleLine := line
			fileLine := line
			if stripANSIConsole {
				consoleLine = stripIf(true, ansiFileRe, consoleLine)
			}
			if stripANSIFile {
				fileLine = stripIf(true, ansiFileRe, fileLine)
			}
			if stripRe != nil {
				consoleLine = stripRe.ReplaceAll(consoleLine, nil)
				fileLine = stripRe.ReplaceAll(fileLine, nil)
			}
			st.mu.Lock()
			var ts, rel string
			if st.opts.Relative {
				rel = st.rewriteLocked(consoleLine)
			} else {
				ts = st.stampLocked()
			}
			st.mu.Unlock()
			buf = buf[:0]
			switch {
			case st.opts.Relative:
				buf = append(buf, prefix...)
				buf = append(buf, rel...)
			case st.opts.Bare:
				buf = append(buf, prefix...)
				buf = append(buf, consoleLine...)
			default:
				buf = append(buf, ts...)
				buf = append(buf, ' ')
				buf = append(buf, prefix...)
				buf = append(buf, consoleLine...)
			}
			buf = append(buf, '\n')
			fout := buf
			if fileSt != st || filePrefix != prefix || stripANSIConsole != stripANSIFile || stripRe != nil {
				fts, frel := ts, rel
				if fileSt != st {
					fileSt.mu.Lock()
					if fileSt.opts.Relative {
						frel = fileSt.rewriteLocked(fileLine)
					} else {
						fts = fileSt.stampLocked()
					}
					fileSt.mu.Unlock()
				}
				fbuf = fbuf[:0]
				switch {
				case fileSt.opts.Relative:
					fbuf = append(fbuf, filePrefix...)
					fbuf = append(fbuf, frel...)
				case fileSt.opts.Bare:
					fbuf = append(fbuf, filePrefix...)
					fbuf = append(fbuf, fileLine...)
				default:
					fbuf = append(fbuf, fts...)
					fbuf = append(fbuf, ' ')
					fbuf = append(fbuf, filePrefix...)
					fbuf = append(fbuf, fileLine...)
				}
				fbuf = append(fbuf, '\n')
				fout = fbuf
			}
			consoleOn, fileOn := sk.state()
			switch {
			case consoleOn && consoleOK:
				if _, werr := console.Write(buf); werr != nil {
					fail(werr)
					consoleOK = false
				}
			case !consoleOn && echo != nil:
				echoMsg := line
				if stripANSIConsole {
					echoMsg = stripIf(true, ansiFileRe, echoMsg)
				}
				if stripEchoRe != nil {
					echoMsg = stripEchoRe.ReplaceAll(echoMsg, nil)
				}
				echo.emit(echoEnvelope(prefix, echoMsg), console)
			}
			if fileOn {
				if werr := sk.write(fout); werr != nil {
					fail(werr)
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				return firstErr
			}
			fail(err)
			return firstErr
		}
	}
}

func openOutput(opts Options) (*os.File, error) {
	flags := os.O_CREATE | os.O_WRONLY
	if opts.Truncate {
		flags |= os.O_TRUNC
	} else {
		flags |= os.O_APPEND
	}
	id := opts.OutputOwner
	if id == nil {
		id = opts.Run
	}
	f, err := os.OpenFile(opts.Output, flags, 0644)
	if err != nil {
		return nil, err
	}
	if id != nil {
		if err := f.Chown(id.UID, id.GID); err != nil {
			if os.Geteuid() == 0 {
				f.Close()
				return nil, err
			}
			fmt.Fprintf(os.Stderr, "exec: warning: cannot chown output %s: %v (running unprivileged, continuing as current user)\n", opts.Output, err)
		}
	}
	if opts.ModeSet {
		if err := f.Chmod(opts.Mode); err != nil {
			if os.Geteuid() == 0 {
				f.Close()
				return nil, err
			}
			fmt.Fprintf(os.Stderr, "exec: warning: cannot chmod output %s: %v (running unprivileged, continuing)\n", opts.Output, err)
		}
	}
	return f, nil
}

func forwardSignals(cmd *exec.Cmd, group bool) {
	ch := make(chan os.Signal, 8)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGWINCH)
	go func() {
		for sig := range ch {
			if cmd.Process == nil {
				continue
			}
			if group {
				if s, ok := sig.(syscall.Signal); ok {
					_ = syscall.Kill(-cmd.Process.Pid, s)
					continue
				}
			}
			_ = cmd.Process.Signal(sig)
		}
	}()
}

func stdinPiped() bool {
	st, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return st.Mode()&os.ModeCharDevice == 0
}
