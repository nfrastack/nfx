// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// implements log rotation: copytruncate + dateext.
package rotate

import (
	"bufio"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

const (
	DefaultDir   = "/container/logrotate"
	CompatDir    = "/etc/logrotate.d"
	DefaultState = "/container/state/rotate/status"
	DateSuffix   = "20060102"
)

type Global struct {
	Period      string
	Keep        int
	Compress    bool
	CompressCmd string
	CompressExt string
	IfEmpty     bool
}

type Stanza struct {
	Path        string
	Source      string
	Keep        int
	Compress    *bool
	CompressCmd *string
	CompressExt *string
	IfEmpty     *bool
	MissingOK   bool
}

func DefaultGlobal() Global {
	return Global{Period: "daily", Keep: 7, IfEmpty: false}
}

func ParseGlobal(path string) (Global, []string, error) {
	g := DefaultGlobal()
	var notices []string
	f, err := os.Open(path)
	if err != nil {
		return g, nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(stripComment(sc.Text()))
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "rotate":
			if len(fields) > 1 {
				if n, err := strconv.Atoi(fields[1]); err == nil && n >= 0 {
					g.Keep = n
				}
			}
		case "daily":
			g.Period = "daily"
		case "weekly", "monthly", "yearly":
			notices = append(notices, fmt.Sprintf("%s: period %q not implemented, acting daily", path, fields[0]))
			g.Period = "daily"
		case "compress":
			g.Compress = true
		case "nocompress":
			g.Compress = false
		case "compresscmd":
			if len(fields) > 1 {
				g.CompressCmd = strings.Join(fields[1:], " ")
			}
		case "compressext":
			if len(fields) > 1 {
				g.CompressExt = fields[1]
			}
		case "notifempty":
			g.IfEmpty = false
		case "ifempty":
			g.IfEmpty = true
		case "copytruncate", "dateext", "nomail", "missingok":
		case "include":
		default:
			notices = append(notices, fmt.Sprintf("%s: ignoring directive %q", path, fields[0]))
		}
	}
	return g, notices, sc.Err()
}

func ParseFragment(path string) ([]Stanza, []string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var stanzas []Stanza
	var notices []string
	var cur *Stanza
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(stripComment(line))
		if len(fields) == 0 {
			continue
		}
		if cur == nil {
			st := Stanza{Source: path, Keep: -1}
			if fields[len(fields)-1] == "{" {
				fields = fields[:len(fields)-1]
			}
			if len(fields) == 0 {
				continue
			}
			st.Path = strings.Join(fields, " ")
			if st.Path == "{" {
				continue
			}
			stanzas = append(stanzas, st)
			cur = &stanzas[len(stanzas)-1]
			if strings.HasSuffix(strings.TrimSpace(line), "{") {
				continue
			}
			continue
		}
		switch fields[0] {
		case "}":
			cur = nil
		case "{":
		case "missingok":
			cur.MissingOK = true
		case "notifempty":
			b := false
			cur.IfEmpty = &b
		case "ifempty":
			b := true
			cur.IfEmpty = &b
		case "compress":
			b := true
			cur.Compress = &b
		case "nocompress":
			b := false
			cur.Compress = &b
		case "compresscmd":
			if len(fields) > 1 {
				s := strings.Join(fields[1:], " ")
				cur.CompressCmd = &s
			}
		case "compressext":
			if len(fields) > 1 {
				s := fields[1]
				cur.CompressExt = &s
			}
		case "rotate":
			if len(fields) > 1 {
				if n, err := strconv.Atoi(fields[1]); err == nil && n >= 0 {
					cur.Keep = n
				}
			}
		case "copytruncate", "dateext", "daily", "su", "create", "nomail":
		default:
			notices = append(notices, fmt.Sprintf("%s: ignoring directive %q", path, fields[0]))
		}
	}
	return stanzas, notices, nil
}

func RegisterFragment(dir, name, path, parser, user, group string, keep int, compress *bool, force bool) (string, error) {
	if strings.ContainsAny(name, "/ \t") || name == "" || name == ".nfrastack" {
		return "", fmt.Errorf("bad fragment name %q", name)
	}
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("empty log path")
	}
	if (user != "" || group != "") && (user == "" || group == "") {
		return "", fmt.Errorf("su needs both user and group (got %q %q)", user, group)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	frag := filepath.Join(dir, name)
	if _, err := os.Stat(frag); err == nil && !force {
		return "", fmt.Errorf("%s exists (use --force to overwrite)", frag)
	}
	var b strings.Builder
	if parser != "" {
		fmt.Fprintf(&b, "# logship: %s\n", parser)
	}
	fmt.Fprintf(&b, "%s {\n", path)
	b.WriteString("    missingok\n")
	if keep >= 0 {
		fmt.Fprintf(&b, "    rotate %d\n", keep)
	}
	if compress != nil {
		if *compress {
			b.WriteString("    compress\n")
		} else {
			b.WriteString("    nocompress\n")
		}
	}
	if user != "" {
		fmt.Fprintf(&b, "    su %s %s\n", user, group)
	}
	b.WriteString("}\n")
	if err := os.WriteFile(frag, []byte(b.String()), 0o644); err != nil {
		return "", err
	}
	return frag, nil
}

func stripComment(s string) string {
	if i := strings.Index(s, "#"); i >= 0 {
		return s[:i]
	}
	return s
}

func (g Global) plan(st Stanza) (keep int, compress, ifEmpty bool, cmd, ext string) {
	keep, compress, ifEmpty = g.Keep, g.Compress, g.IfEmpty
	cmd, ext = g.CompressCmd, g.CompressExt
	if ext == "" {
		if isZstdCmd(cmd) {
			ext = ".zst"
		} else {
			ext = ".gz"
		}
	}
	if st.Keep >= 0 {
		keep = st.Keep
	}
	if st.Compress != nil {
		compress = *st.Compress
	}
	if st.CompressCmd != nil {
		cmd = *st.CompressCmd
	}
	if st.CompressExt != nil && *st.CompressExt != "" {
		ext = *st.CompressExt
	}
	if st.IfEmpty != nil {
		ifEmpty = *st.IfEmpty
	}
	return keep, compress, ifEmpty, cmd, ext
}

type Result struct {
	Path    string
	Rotated bool
	Reason  string
	Pruned  int
}

func Rotate(st Stanza, g Global, now time.Time, force bool, state *State) (Result, error) {
	keep, compress, ifEmpty, cmd, ext := g.plan(st)
	matches, err := filepath.Glob(st.Path)
	if err != nil || matches == nil {
		if st.MissingOK {
			return Result{Path: st.Path, Reason: "no match (missingok)"}, nil
		}
		return Result{Path: st.Path}, fmt.Errorf("no match for %q", st.Path)
	}
	var firstErr error
	res := Result{Path: st.Path}
	for _, m := range matches {
		r, err := rotateOne(m, keep, compress, ifEmpty, cmd, ext, now, force, state)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		if r.Rotated {
			res.Rotated = true
		}
		res.Pruned += r.Pruned
		if res.Reason == "" {
			res.Reason = r.Reason
		}
	}
	return res, firstErr
}

func rotateOne(path string, keep int, compress, ifEmpty bool, cmd, ext string, now time.Time, force bool, state *State) (Result, error) {
	res := Result{Path: path}
	fi, err := os.Stat(path)
	if err != nil {
		return res, err
	}
	if fi.Size() == 0 && !ifEmpty && !force {
		res.Reason = "empty (notifempty)"
		return res, nil
	}
	if state != nil && !force && state.DoneToday(path, now) {
		res.Reason = "already rotated today (use --force)"
		return res, nil
	}
	dst := fmt.Sprintf("%s-%s", path, now.Format(DateSuffix))
	if err := copyFile(path, dst, fi.Mode()); err != nil {
		return res, err
	}
	if err := os.Truncate(path, 0); err != nil {
		return res, err
	}
	res.Rotated = true
	pruned, err := prune(path, keep, compress, cmd, ext)
	res.Pruned = pruned
	if err != nil && res.Pruned == 0 {
		return res, err
	}
	if state != nil {
		state.Mark(path, now)
	}
	return res, err
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func prune(path string, keep int, compress bool, cmd, ext string) (int, error) {
	matches, _ := filepath.Glob(path + "-[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]*")
	bases := map[string]bool{}
	for _, m := range matches {
		bases[strings.TrimSuffix(m, ext)] = true
	}
	ordered := make([]string, 0, len(bases))
	for b := range bases {
		ordered = append(ordered, b)
	}
	sort.Strings(ordered)
	pruned := 0
	var firstErr error
	for len(ordered) > keep {
		victim := ordered[0]
		ordered = ordered[1:]
		if err := os.Remove(victim); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		} else {
			pruned++
		}
		if err := os.Remove(victim + ext); err == nil {
			pruned++
		}
	}
	if compress {
		for _, b := range ordered {
			if _, err := os.Stat(b + ext); err == nil {
				continue
			}
			if _, err := os.Stat(b); err != nil {
				continue
			}
			if err := compressFile(b, cmd, ext); err != nil && firstErr == nil {
				firstErr = fmt.Errorf("compress %s: %w", b, err)
			}
		}
	}
	return pruned, firstErr
}

func isZstdCmd(cmd string) bool {
	f := strings.Fields(cmd)
	if len(f) == 0 {
		return false
	}
	base := f[0]
	if i := strings.LastIndexByte(base, '/'); i >= 0 {
		base = base[i+1:]
	}
	return base == "zstd"
}

func compressFile(path, cmd, ext string) error {
	if strings.TrimSpace(cmd) == "" {
		return gzipFileExt(path, ".gz")
	}
	if isZstdCmd(cmd) {
		return zstdFileExt(path, ext)
	}
	parts := strings.Fields(cmd)
	c := exec.Command(parts[0], append(parts[1:], path)...)
	c.Stdout = nil
	c.Stderr = nil
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("compress %s: %v: %s", path, err, strings.TrimSpace(string(out)))
	}
	if _, err := os.Stat(path + ext); err != nil {
		return fmt.Errorf("compress %s: %s did not produce %s", path, parts[0], path+ext)
	}
	return nil
}

func zstdFileExt(path, ext string) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(path+ext, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fi.Mode())
	if err != nil {
		return err
	}
	w, err := zstd.NewWriter(out)
	if err != nil {
		out.Close()
		return err
	}
	_, err = io.Copy(w, in)
	cerr := w.Close()
	oerr := out.Close()
	if err != nil {
		return err
	}
	if cerr != nil {
		return cerr
	}
	if oerr != nil {
		return oerr
	}
	return os.Remove(path)
}

func gzipFile(path string) error {
	return gzipFileExt(path, ".gz")
}

func gzipFileExt(path, ext string) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(path+ext, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fi.Mode())
	if err != nil {
		return err
	}
	w := gzip.NewWriter(out)
	_, err = io.Copy(w, in)
	cerr := w.Close()
	oerr := out.Close()
	if err != nil {
		return err
	}
	if cerr != nil {
		return cerr
	}
	if oerr != nil {
		return oerr
	}
	return os.Remove(path)
}
