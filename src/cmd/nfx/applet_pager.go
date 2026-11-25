// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nfrastack/nfx/internal/termui"
)

func init() {
	register("pager", "read a file interactively (paging, search, follow)", "", runPagerApplet)
}

type pagerOpts struct {
	Follow     bool
	Numbers    bool
	IgnoreCase bool
	TailLines  int
	NoColor    bool
}

func pagerFlags(fs *flag.FlagSet, o *pagerOpts) {
	fs.BoolVar(&o.Follow, "follow", false, "start at the end and follow growth (less -F)")
	fs.BoolVar(&o.Follow, "F", false, "alias for --follow")
	fs.BoolVar(&o.Numbers, "numbers", false, "show line numbers")
	fs.BoolVar(&o.Numbers, "N", false, "alias for --numbers")
	fs.BoolVar(&o.IgnoreCase, "ignore-case", false, "case-insensitive search")
	fs.BoolVar(&o.IgnoreCase, "i", false, "alias for --ignore-case")
	fs.IntVar(&o.TailLines, "lines", 0, "start showing the last N lines")
	fs.IntVar(&o.TailLines, "n", 0, "alias for --lines")
	fs.BoolVar(&o.NoColor, "no-color", false, "disable colours")
}

func runPagerApplet(args []string) int {
	fs := flag.NewFlagSet("pager", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var o pagerOpts
	pagerFlags(fs, &o)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "pager: usage: nfx pager [--follow] [--numbers] [--ignore-case] [--lines N] FILE")
		return 2
	}
	return runPagerFile(fs.Arg(0), o)
}

func runPagerFile(path string, o pagerOpts) int {
	src, err := openFileLineSource(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pager: %v\n", err)
		return 1
	}
	defer src.Close()
	m := newPagerModel(src, o)
	if !termui.IsTTY(os.Stdout) || !termui.IsTTY(os.Stdin) {
		return m.dump(os.Stdout)
	}
	return runPagerUI(m, o)
}

type lineSource interface {
	Len() int
	Line(i int) string
	Refresh() bool
	Path() string
	Close()
}

type fileLineSource struct {
	path    string
	f       *os.File
	offsets []int64
	size    int64
	ino     uint64
}

func openFileLineSource(path string) (*fileLineSource, error) {
	s := &fileLineSource{path: path}
	if err := s.rebuild(); err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return nil, err
	}
	return s, nil
}

func (s *fileLineSource) Path() string { return s.path }
func (s *fileLineSource) Len() int     { return len(s.offsets) }
func (s *fileLineSource) Close() {
	if s.f != nil {
		s.f.Close()
	}
}

func (s *fileLineSource) reopen() error {
	if s.f != nil {
		s.f.Close()
		s.f = nil
	}
	f, err := os.Open(s.path)
	if err != nil {
		return err
	}
	s.f = f
	return nil
}

func (s *fileLineSource) rebuild() error {
	if err := s.reopen(); err != nil {
		return err
	}
	st, err := s.f.Stat()
	if err != nil {
		return err
	}
	s.ino = inodeOf(st)
	s.size = st.Size()
	s.offsets = s.offsets[:0]
	if s.size > 0 {
		s.offsets = append(s.offsets, 0)
	}
	buf := make([]byte, 64*1024)
	var pos int64
	for {
		n, rerr := s.f.ReadAt(buf, pos)
		for i := 0; i < n; i++ {
			if buf[i] == '\n' && pos+int64(i)+1 < s.size {
				s.offsets = append(s.offsets, pos+int64(i)+1)
			}
		}
		pos += int64(n)
		if rerr != nil {
			break
		}
	}
	return nil
}

func (s *fileLineSource) Refresh() bool {
	st, err := os.Stat(s.path)
	if err != nil {
		return false
	}
	ino := inodeOf(st)
	if s.f == nil {
		if err := s.rebuild(); err != nil {
			return false
		}
		return true
	}
	if ino != s.ino || st.Size() < s.size {
		if err := s.rebuild(); err != nil {
			return false
		}
		return true
	}
	if st.Size() == s.size {
		return false
	}
	buf := make([]byte, 64*1024)
	pos := s.size
	for pos < st.Size() {
		n, _ := s.f.ReadAt(buf, pos)
		if n == 0 {
			break
		}
		for i := 0; i < n; i++ {
			if buf[i] == '\n' && pos+int64(i)+1 < st.Size() {
				s.offsets = append(s.offsets, pos+int64(i)+1)
			}
		}
		pos += int64(n)
	}
	if len(s.offsets) == 0 && st.Size() > 0 {
		s.offsets = append(s.offsets, 0)
	}
	s.size = st.Size()
	return true
}

func (s *fileLineSource) Line(i int) string {
	if i < 0 || i >= len(s.offsets) || s.f == nil {
		return ""
	}
	start := s.offsets[i]
	end := s.size
	if i+1 < len(s.offsets) {
		end = s.offsets[i+1]
	}
	n := end - start
	const maxLine = 64 * 1024
	if n > maxLine {
		n = maxLine
	}
	buf := make([]byte, n)
	m, _ := s.f.ReadAt(buf, start)
	return strings.TrimRight(string(buf[:m]), "\r\n")
}

type pagerModel struct {
	src         lineSource
	top         int
	width       int
	height      int
	wrap        bool
	numbers     bool
	follow      bool
	ignoreCase  bool
	searchMode  int
	searchInput string
	searchTerm  string
	searchDir   int
	status      string
	noColor     bool
}

func newPagerModel(src lineSource, o pagerOpts) *pagerModel {
	m := &pagerModel{src: src, width: 80, height: 24, wrap: true, numbers: o.Numbers, follow: o.Follow, ignoreCase: o.IgnoreCase, noColor: o.NoColor || os.Getenv("NO_COLOR") != "", searchDir: 1}
	if o.TailLines > 0 {
		m.top = src.Len() - o.TailLines
		if m.top < 0 {
			m.top = 0
		}
	}
	if o.Follow {
		m.bottom()
	}
	return m
}

func (m *pagerModel) pageSize() int {
	p := m.height - 2
	if p < 1 {
		p = 1
	}
	return p
}

func (m *pagerModel) clampTop() {
	maxTop := m.src.Len() - m.pageSize()
	if maxTop < 0 {
		maxTop = 0
	}
	if m.top > maxTop {
		m.top = maxTop
	}
	if m.top < 0 {
		m.top = 0
	}
}

func (m *pagerModel) bottom() {
	m.top = m.src.Len() - m.pageSize()
	if m.top < 0 {
		m.top = 0
	}
}

func (m *pagerModel) setStatus(s string) { m.status = s }

func (m *pagerModel) handleKey(k termui.Key) bool {
	if m.searchMode != 0 {
		return m.searchKey(k)
	}
	switch k.Type {
	case termui.KeyCtrlC, termui.KeyEOF, termui.KeyEsc:
		return true
	case termui.KeyUp:
		m.top--
	case termui.KeyDown:
		m.top++
	case termui.KeyPgUp:
		m.top -= m.pageSize()
	case termui.KeyPgDn:
		m.top += m.pageSize()
	case termui.KeyCtrlU:
		m.top -= m.pageSize() / 2
	case termui.KeyCtrlD:
		m.top += m.pageSize() / 2
	case termui.KeyEnter:
		m.top += m.pageSize()
	case termui.KeyRune:
		switch k.Rune {
		case 'q':
			return true
		case 'j':
			m.top++
			m.follow = false
		case 'k':
			m.top--
		case ' ':
			m.top += m.pageSize()
			m.follow = false
		case 'b':
			m.top -= m.pageSize()
		case 'g':
			m.top = 0
		case 'G':
			m.bottom()
		case 'F', 'f':
			m.follow = !m.follow
			if m.follow {
				m.bottom()
				m.setStatus("following")
			} else {
				m.setStatus("follow off")
			}
		case 'w':
			m.wrap = !m.wrap
		case 'r':
			if m.src.Refresh() && m.follow {
				m.bottom()
			}
		case '/':
			m.searchMode = 1
			m.searchInput = ""
		case '?':
			m.searchMode = -1
			m.searchInput = ""
		case 'n':
			m.doSearch(m.searchDir)
		case 'N':
			m.doSearch(-m.searchDir)
		}
	}
	if k.Type == termui.KeyUp || k.Type == termui.KeyPgUp {
		m.follow = false
	}
	m.clampTop()
	return false
}

func (m *pagerModel) searchKey(k termui.Key) bool {
	switch k.Type {
	case termui.KeyCtrlC, termui.KeyEsc, termui.KeyEOF:
		if k.Type == termui.KeyEsc {
			m.searchMode = 0
			return false
		}
		return true
	case termui.KeyEnter:
		dir := m.searchMode
		m.searchMode = 0
		m.searchTerm = m.searchInput
		m.searchDir = dir
		if m.searchInput != "" {
			m.doSearch(dir)
		}
	case termui.KeyBackspace:
		if len(m.searchInput) > 0 {
			r := []rune(m.searchInput)
			m.searchInput = string(r[:len(r)-1])
		}
	case termui.KeyRune:
		m.searchInput += string(k.Rune)
	}
	return false
}

func (m *pagerModel) hasMatch(line string) bool {
	if m.searchTerm == "" {
		return false
	}
	if m.ignoreCase {
		return strings.Contains(strings.ToLower(line), strings.ToLower(m.searchTerm))
	}
	return strings.Contains(line, m.searchTerm)
}

func (m *pagerModel) doSearch(dir int) {
	if m.searchTerm == "" {
		m.setStatus("no search term (/ to search)")
		return
	}
	m.searchDir = dir
	n := m.src.Len()
	if n == 0 {
		m.setStatus("not found: " + m.searchTerm)
		return
	}
	if dir > 0 {
		for i := m.top + 1; i < n; i++ {
			if m.hasMatch(m.src.Line(i)) {
				m.top = i
				m.follow = false
				m.setStatus("")
				return
			}
		}
		for i := 0; i <= m.top; i++ {
			if m.hasMatch(m.src.Line(i)) {
				m.top = i
				m.follow = false
				m.setStatus("wrapped")
				return
			}
		}
	} else {
		for i := m.top - 1; i >= 0; i-- {
			if m.hasMatch(m.src.Line(i)) {
				m.top = i
				m.follow = false
				m.setStatus("")
				return
			}
		}
		for i := n - 1; i >= m.top; i-- {
			if m.hasMatch(m.src.Line(i)) {
				m.top = i
				m.follow = false
				m.setStatus("wrapped")
				return
			}
		}
	}
	m.setStatus("not found: " + m.searchTerm)
}

func (m *pagerModel) highlight(text string) string {
	if m.noColor || m.searchTerm == "" {
		return text
	}
	hay, needle := text, m.searchTerm
	if m.ignoreCase {
		hay = strings.ToLower(text)
		needle = strings.ToLower(needle)
	}
	var b strings.Builder
	pos := 0
	for {
		i := strings.Index(hay[pos:], needle)
		if i < 0 {
			b.WriteString(text[pos:])
			break
		}
		b.WriteString(text[pos : pos+i])
		b.WriteString("\033[7m")
		b.WriteString(text[pos+i : pos+i+len(m.searchTerm)])
		b.WriteString("\033[0m")
		pos += i + len(m.searchTerm)
	}
	return b.String()
}

func wrapRunes(s string, width int) []string {
	if width <= 0 {
		return []string{s}
	}
	if termui.RuneWidth(s) <= width {
		return []string{s}
	}
	var out []string
	var cur strings.Builder
	w := 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			j := i + 1
			if j < len(s) && s[j] == '[' {
				j++
				for j < len(s) && !(s[j] >= '@' && s[j] <= '~') {
					j++
				}
				if j < len(s) {
					j++
				}
				cur.WriteString(s[i:j])
				i = j
				continue
			}
		}
		_, size := decodeRuneAt(s[i:])
		if w >= width {
			out = append(out, cur.String())
			cur.Reset()
			w = 0
		}
		cur.WriteString(s[i : i+size])
		w++
		i += size
	}
	out = append(out, cur.String())
	return out
}

func decodeRuneAt(s string) (rune, int) {
	for _, r := range s {
		return r, len(string(r))
	}
	return 0, 1
}

func (m *pagerModel) renderLines() []termui.Line {
	m.clampTop()
	w := m.width
	rows := m.pageSize()
	var out []termui.Line
	avail := rows
	for i := m.top; i < m.src.Len() && len(out) < avail; i++ {
		text := m.highlight(m.src.Line(i))
		prefix := ""
		if m.numbers {
			prefix = fmt.Sprintf("%6d ", i+1)
		}
		contentW := w - termui.RuneWidth(prefix)
		if contentW < 1 {
			contentW = 1
		}
		var pieces []string
		if m.wrap {
			pieces = wrapRunes(text, contentW)
		} else {
			pieces = []string{termui.Clip(text, contentW)}
		}
		for j, p := range pieces {
			full := p
			if j == 0 {
				full = prefix + p
			} else {
				full = strings.Repeat(" ", termui.RuneWidth(prefix)) + p
			}
			if len(out) >= avail {
				break
			}
			out = append(out, termui.Line{Text: full})
		}
	}
	for len(out) < rows {
		out = append(out, termui.Line{})
	}
	out = append(out, termui.Line{Text: m.statusLine(), Style: termui.Accent})
	return out
}

func (m *pagerModel) statusLine() string {
	if m.searchMode != 0 {
		p := "/"
		if m.searchMode < 0 {
			p = "?"
		}
		return p + m.searchInput
	}
	total := m.src.Len()
	end := m.top + m.pageSize()
	if end > total {
		end = total
	}
	pct := 100
	if total > 0 {
		pct = (m.top * 100) / total
	}
	s := fmt.Sprintf("%s  lines %d-%d of %d (%d%%)", m.src.Path(), m.top+1, end, total, pct)
	if m.follow {
		s += "  [following]"
	}
	if m.searchTerm != "" {
		s += "  search: " + m.searchTerm
	}
	if m.status != "" {
		s += "  " + m.status
	}
	s += "  q quit  / search  F follow"
	return s
}

func (m *pagerModel) dump(w io.Writer) int {
	for i := 0; i < m.src.Len(); i++ {
		fmt.Fprintln(w, m.src.Line(i))
	}
	return 0
}

func runPagerUI(m *pagerModel, o pagerOpts) int {
	w, h := termui.Size(os.Stdout.Fd())
	m.width, m.height = w, h
	restore, err := termui.MakeRaw(os.Stdin.Fd())
	if err != nil {
		fmt.Fprintf(os.Stderr, "pager: %v\n", err)
		return 1
	}
	termui.EnterAlt(os.Stdout)
	defer func() {
		termui.ExitAlt(os.Stdout)
		restore()
	}()

	keys := make(chan termui.Key, 16)
	go func() {
		r := bufio.NewReader(os.Stdin)
		for {
			k := termui.ReadKey(r)
			keys <- k
			if k.Type == termui.KeyEOF {
				return
			}
		}
	}()
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigs)
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	render := func() {
		nw, nh := termui.Size(os.Stdout.Fd())
		m.width, m.height = nw, nh
		termui.Render(os.Stdout, nw, nh, m.noColor, m.renderLines())
	}
	render()
	for {
		select {
		case <-winch:
			render()
		case <-sigs:
			return 0
		case <-ticker.C:
			if m.src.Refresh() {
				if m.follow {
					m.bottom()
				}
				m.clampTop()
				render()
			}
		case k := <-keys:
			if k.Type == termui.KeyEOF {
				return 0
			}
			if m.handleKey(k) {
				return 0
			}
			render()
		}
	}
}
