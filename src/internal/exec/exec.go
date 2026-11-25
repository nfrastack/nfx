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

	"github.com/nfrastack/nfx/internal/rstamp"
	"github.com/nfrastack/nfx/internal/strftime"
)

type Identity struct {
	UID int
	GID int
}

type Options struct {
	Incremental bool
	SinceStart  bool
	Relative    bool
	ISO8601     bool
	RFC3339     bool
	Format      string
	FormatSet   bool
	Prefix      string
	StripPrefix string
	Bare        bool
	FilePrefix    string
	FilePrefixSet bool
	FileFormat    string
	FileFormatSet bool
	Output      string
	Truncate    bool
	Mode        os.FileMode
	ModeSet     bool
	Run         *Identity
	RunSpec     string
	OutputOwner *Identity
	Quiet       bool
	Loc         *time.Location
	Timeout      time.Duration
	TimeoutGrace time.Duration
	OutputHook func(stream, line string)
	ExitHook   func(code int)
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
	st := newStamper(opts)

	var f *os.File
	if opts.Output != "" {
		var err error
		f, err = openOutput(opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "exec: %v\n", err)
			return 1
		}
		defer f.Close()
	}
	var fmu sync.Mutex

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
	var wg sync.WaitGroup
	wg.Add(2)
	var stdoutErr, stderrErr error
	go func() {
		defer wg.Done()
		stdoutErr = copyStamped(st, fileSt, stripRe, stdoutPipe, os.Stdout, f, &fmu, prefix, filePrefix, opts.Quiet, "stdout", opts.OutputHook)
	}()
	go func() {
		defer wg.Done()
		stderrErr = copyStamped(st, fileSt, stripRe, stderrPipe, os.Stderr, f, &fmu, prefix, filePrefix, opts.Quiet, "stderr", opts.OutputHook)
	}()
	wg.Wait()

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

func copyStamped(st, fileSt *stamper, stripRe *regexp.Regexp, src io.Reader, console io.Writer, f *os.File, fmu *sync.Mutex, prefix, filePrefix string, quiet bool, stream string, hook func(string, string)) error {
	br := bufio.NewReaderSize(src, 64*1024)
	var buf, fbuf []byte
	var firstErr error
	fail := func(err error) {
		if firstErr == nil {
			firstErr = err
		}
	}
	consoleOK, fileOK := true, f != nil
	for {
		chunk, err := br.ReadBytes('\n')
		if len(chunk) > 0 {
			line := chunk
			if chunk[len(chunk)-1] == '\n' {
				line = chunk[:len(chunk)-1]
			}
			if stripRe != nil {
				line = stripRe.ReplaceAll(line, nil)
			}
			if hook != nil {
				hook(stream, string(line))
			}
			st.mu.Lock()
			var ts, rel string
			if st.opts.Relative {
				rel = st.rewriteLocked(line)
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
				buf = append(buf, line...)
			default:
				buf = append(buf, ts...)
				buf = append(buf, ' ')
				buf = append(buf, prefix...)
				buf = append(buf, line...)
			}
			buf = append(buf, '\n')
			fout := buf
			if fileSt != st || filePrefix != prefix {
				fts, frel := ts, rel
				if fileSt != st {
					fileSt.mu.Lock()
					if fileSt.opts.Relative {
						frel = fileSt.rewriteLocked(line)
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
					fbuf = append(fbuf, line...)
				default:
					fbuf = append(fbuf, fts...)
					fbuf = append(fbuf, ' ')
					fbuf = append(fbuf, filePrefix...)
					fbuf = append(fbuf, line...)
				}
				fbuf = append(fbuf, '\n')
				fout = fbuf
			}
			if fileSt != st || filePrefix != prefix {
				fout = fbuf
			}
			if !quiet && consoleOK {
				if _, werr := console.Write(buf); werr != nil {
					fail(werr)
					consoleOK = false
				}
			}
			if fileOK {
				fmu.Lock()
				_, werr := f.Write(fout)
				fmu.Unlock()
				if werr != nil {
					fail(werr)
					fileOK = false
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
