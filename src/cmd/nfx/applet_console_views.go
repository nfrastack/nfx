// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/nfrastack/nfx/internal/manifest"
	"github.com/nfrastack/nfx/internal/overrides"
	"github.com/nfrastack/nfx/internal/schedule"
	"github.com/nfrastack/nfx/internal/supervise"
	"github.com/nfrastack/nfx/internal/support"
	"github.com/nfrastack/nfx/internal/termui"
)

const (
	viewDetails = iota
	viewServices
	viewLogs
	viewSchedule
	viewSettings
	viewSupport
)

var consoleViews = []string{"Details", "Services", "Logs", "Schedule", "Log settings", "Support"}

var logLevels = []string{"error", "warn", "notice", "info", "debug", "trace"}

type svcRow struct {
	ID          string
	State       string
	PID         string
	Last        string
	LogPath     string
	LogType     string
	HasOverride bool
}

type logSource struct {
	Name string
	Path string
}

type settingKind int

const (
	setContainer settingKind = iota
	setServiceLevel
	setServiceLogType
	setReset
)

type settingRow struct {
	Kind    settingKind
	Label   string
	Value   string
	SvcID   string
	VarName string
	Values  []string
	LogPath string
}

type consoleData interface {
	details() []string
	services() []svcRow
	schedule() []string
	logSources() []logSource
	settings() []settingRow
}

type consoleModel struct {
	data      consoleData
	noColor   bool
	width     int
	height    int
	view      int
	cursor    int
	status    string
	statusErr bool

	logIdx    int
	logLines  []string
	logFollow bool
	logScroll int // lines scrolled up from the bottom

	restartSvc func(id string) string
	upSvc      func(id string) string
	downSvc    func(id string) string
	reloadSvc  func(id string) string
	makeBundle func() string
}

func newConsoleModel(data consoleData, noColor bool) *consoleModel {
	m := &consoleModel{data: data, noColor: noColor, width: 80, height: 24, logFollow: true}
	m.restartSvc = func(id string) string {
		return captureSvcCall(func() int { return svcRestart(autoServicesDir(), superviseStateDir(), id) }, id+" restarted")
	}
	m.upSvc = func(id string) string {
		return captureSvcCall(func() int { return svcUp(autoServicesDir(), superviseStateDir(), id) }, id+" up")
	}
	m.downSvc = func(id string) string {
		return captureSvcCall(func() int { return svcDown(autoServicesDir(), superviseStateDir(), id) }, id+" down")
	}
	m.reloadSvc = func(id string) string {
		return captureSvcCall(func() int { return svcReload(autoServicesDir(), superviseStateDir(), id) }, id+" reloaded")
	}
	m.makeBundle = func() string {
		out, code := captureStdout(func() int { return writeSupportBundle("", false) })
		if code != 0 {
			return "error: support bundle failed"
		}
		return "support bundle written: " + firstLineOf(out)
	}
	return m
}

func superviseStateDir() string { return "/container/state/supervise" }

func captureStdout(fn func() int) (string, int) {
	var buf bytes.Buffer
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		return "", fn()
	}
	os.Stdout = w
	done := make(chan struct{})
	go func() {
		buf.ReadFrom(r)
		close(done)
	}()
	code := fn()
	w.Close()
	os.Stdout = old
	<-done
	r.Close()
	return buf.String(), code
}

func captureSvcCall(fn func() int, okMsg string) string {
	out, code := captureStdout(fn)
	if code != 0 {
		msg := strings.TrimSpace(out)
		if msg == "" {
			return "error: action failed (exit " + fmt.Sprint(code) + ")"
		}
		return "error: " + firstLineOf(msg)
	}
	return okMsg
}

func firstLineOf(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, "\n"); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

func (m *consoleModel) setStatus(s string) {
	m.status = s
	m.statusErr = strings.HasPrefix(s, "error:")
}

func (m *consoleModel) cursorMax() int {
	switch m.view {
	case viewServices:
		return len(m.data.services())
	case viewSettings:
		return len(m.data.settings())
	case viewLogs:
		return len(m.data.logSources())
	}
	return 0
}

func (m *consoleModel) clampCursor() {
	max := m.cursorMax()
	if max == 0 {
		m.cursor = 0
		return
	}
	if m.cursor >= max {
		m.cursor = max - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
}

func (m *consoleModel) handleKey(k termui.Key) bool {
	switch k.Type {
	case termui.KeyCtrlC, termui.KeyEOF:
		return true
	case termui.KeyEsc:
		return true
	case termui.KeyRune:
		switch k.Rune {
		case 'q':
			return true
		case 'j':
			m.cursor++
		case 'k':
			m.cursor--
		case '1', '2', '3', '4', '5', '6':
			m.view = int(k.Rune - '1')
			m.cursor = 0
			if m.view == viewLogs {
				m.logIdx = m.cursor
				m.loadLogs()
			}
			m.clampCursor()
			return false
		case 'f':
			if m.view == viewLogs {
				m.logFollow = !m.logFollow
				if m.logFollow {
					m.logScroll = 0
					m.loadLogs()
				}
			}
		case 'g':
			if m.view == viewLogs {
				m.logScroll = 1 << 30
			}
		case 'G':
			if m.view == viewLogs {
				m.logScroll = 0
			}
		case 'r':
			m.viewAction('r')
		case 'u':
			if m.view == viewServices {
				m.viewAction('u')
			}
		case 'd':
			if m.view == viewServices {
				m.viewAction('d')
			}
		case 'e':
			if m.view == viewServices {
				m.viewAction('e')
			}
		case 'l':
			m.cycleSetting(1)
		case 'h':
			m.cycleSetting(-1)
		}
	case termui.KeyUp:
		m.cursor--
	case termui.KeyDown:
		m.cursor++
	case termui.KeyLeft:
		if m.view == viewLogs {
			m.logIdx--
			if m.logIdx < 0 {
				m.logIdx = len(m.data.logSources()) - 1
			}
			m.cursor = m.logIdx
			m.loadLogs()
		} else {
			m.cycleSetting(-1)
		}
	case termui.KeyRight:
		if m.view == viewLogs {
			m.logIdx++
			if m.logIdx >= len(m.data.logSources()) {
				m.logIdx = 0
			}
			m.cursor = m.logIdx
			m.loadLogs()
		} else {
			m.cycleSetting(1)
		}
	case termui.KeyTab:
		m.view = (m.view + 1) % len(consoleViews)
		m.cursor = 0
		if m.view == viewLogs {
			m.loadLogs()
		}
	case termui.KeyPgUp:
		if m.view == viewLogs {
			m.logScroll += 20
		} else {
			m.cursor -= 10
		}
	case termui.KeyPgDn:
		if m.view == viewLogs {
			m.logScroll -= 20
			if m.logScroll < 0 {
				m.logScroll = 0
			}
		} else {
			m.cursor += 10
		}
	case termui.KeyEnter:
		switch m.view {
		case viewServices:
			m.viewAction('r')
		case viewSettings:
			m.cycleSetting(1)
		case viewSupport:
			m.setStatus(m.makeBundle())
		case viewLogs:
			m.logFollow = !m.logFollow
		}
	}
	m.clampCursor()
	if m.view == viewLogs {
		n := len(m.data.logSources())
		if n > 0 && (m.cursor < 0 || m.cursor >= n) {
			m.cursor = m.logIdx
		}
	}
	return false
}

func (m *consoleModel) viewAction(a rune) {
	switch m.view {
	case viewServices:
		svcs := m.data.services()
		if len(svcs) == 0 || m.cursor >= len(svcs) {
			return
		}
		id := svcs[m.cursor].ID
		switch a {
		case 'r':
			m.setStatus(m.restartSvc(id))
		case 'u':
			m.setStatus(m.upSvc(id))
		case 'd':
			m.setStatus(m.downSvc(id))
		case 'e':
			m.setStatus(m.reloadSvc(id))
		}
	case viewSettings:
		if a == 'r' {
			rows := m.data.settings()
			if m.cursor < len(rows) && rows[m.cursor].SvcID != "" {
				m.setStatus(m.restartSvc(rows[m.cursor].SvcID))
			}
		}
	}
}

func cycleValue(values []string, cur string, dir int) string {
	if len(values) == 0 {
		return cur
	}
	idx := -1
	for i, v := range values {
		if v == cur {
			idx = i
			break
		}
	}
	idx += dir
	if idx < 0 {
		idx = len(values) - 1
	}
	if idx >= len(values) {
		idx = 0
	}
	return values[idx]
}

func (m *consoleModel) cycleSetting(dir int) {
	if m.view != viewSettings {
		return
	}
	rows := m.data.settings()
	if m.cursor >= len(rows) {
		return
	}
	row := rows[m.cursor]
	switch row.Kind {
	case setReset:
		if err := overrides.ResetAll(); err != nil {
			m.setStatus("error: reset overrides: " + err.Error())
			return
		}
		m.setStatus("overrides cleared")
	case setContainer:
		v := cycleValue(row.Values, row.Value, dir)
		if err := overrides.SetGlobal(row.VarName, v); err != nil {
			m.setStatus("error: " + err.Error())
			return
		}
		m.setStatus(row.VarName + "=" + v + " (applied to PID 1 now, services on next launch)")
	case setServiceLevel:
		v := cycleValue(row.Values, row.Value, dir)
		if err := overrides.SetService(row.SvcID, row.VarName, v); err != nil {
			m.setStatus("error: " + err.Error())
			return
		}
		m.setStatus(row.SvcID + " " + row.VarName + "=" + v + " - restarting")
		m.setStatus(m.restartSvc(row.SvcID))
	case setServiceLogType:
		v := cycleValue(row.Values, row.Value, dir)
		if (v == "file" || v == "both") && row.LogPath == "" {
			m.setStatus("error: " + row.SvcID + " manifest has no log path; type " + v + " needs one")
			return
		}
		if err := overrides.SetLogType(row.SvcID, v); err != nil {
			m.setStatus("error: " + err.Error())
			return
		}
		m.setStatus(row.SvcID + " log type=" + v + " (live, no restart)")
	}
}

func (m *consoleModel) loadLogs() {
	srcs := m.data.logSources()
	if len(srcs) == 0 {
		m.logLines = nil
		return
	}
	if m.logIdx < 0 || m.logIdx >= len(srcs) {
		m.logIdx = 0
	}
	src := srcs[m.logIdx]
	if src.Path == "" {
		m.logLines = []string{"(no log file for " + src.Name + ")"}
		return
	}
	text, ok := support.Tail(src.Path, support.MaxFileBytes)
	if !ok {
		m.logLines = []string{"(cannot read " + src.Path + ")"}
		return
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > 500 {
		lines = lines[len(lines)-500:]
	}
	m.logLines = lines
}

func (m *consoleModel) headerLine() string {
	ci := collectContainerInfo()
	left := "nfx console"
	if ci.Image != "" {
		left += " - " + ci.Image
	}
	right := ci.Hostname
	if ci.ContainerName != "" && ci.ContainerName != ci.Hostname {
		right += " (" + ci.ContainerName + ")"
	}
	right += " | TZ " + ci.Timezone
	if ci.Uptime != "" {
		right += " | up " + ci.Uptime
	}
	return left + "  |  " + right
}

func (m *consoleModel) renderLines() []termui.Line {
	w, h := m.width, m.height
	if w <= 0 {
		w = 80
	}
	if h <= 0 {
		h = 24
	}
	var content []termui.Line
	switch m.view {
	case viewDetails:
		content = plainLines(m.data.details())
	case viewServices:
		content = m.serviceLines()
	case viewLogs:
		content = m.logLinesView(h - 5)
	case viewSchedule:
		content = plainLines(m.data.schedule())
	case viewSettings:
		content = m.settingsLines()
	case viewSupport:
		content = m.supportLines()
	}
	lines := []termui.Line{{Text: m.headerLine(), Style: termui.Header}}
	// menu
	var menu strings.Builder
	for i, name := range consoleViews {
		if i == m.view {
			menu.WriteString("[")
			menu.WriteString(name)
			menu.WriteString("]")
		} else {
			menu.WriteString(" ")
			menu.WriteString(name)
			menu.WriteString(" ")
		}
		if i < len(consoleViews)-1 {
			menu.WriteString("  ")
		}
	}
	lines = append(lines, termui.Line{Text: menu.String(), Style: termui.Accent})
	lines = append(lines, termui.Line{Text: strings.Repeat("-", min(w, 80)), Style: termui.Dim})
	avail := h - 5
	if avail < 1 {
		avail = 1
	}
	for i, l := range content {
		if i >= avail {
			break
		}
		lines = append(lines, l)
	}
	for len(lines) < h-2 {
		lines = append(lines, termui.Line{})
	}
	statusStyle := termui.Plain
	if m.statusErr {
		statusStyle = termui.ErrorStyle
	} else if m.status != "" {
		statusStyle = termui.Accent
	}
	st := m.status
	if st == "" {
		st = " "
	}
	lines = append(lines, termui.Line{Text: st, Style: statusStyle})
	lines = append(lines, termui.Line{Text: m.footerHint(), Style: termui.Dim})
	return lines
}

func (m *consoleModel) footerHint() string {
	switch m.view {
	case viewServices:
		return "up/k down | r restart | u up | d down | e reload | tab view | q quit"
	case viewLogs:
		f := "off"
		if m.logFollow {
			f = "on"
		}
		return "left/right source | f follow (" + f + ") | pgup/pgdn scroll | g/G top/bottom | tab view | q quit"
	case viewSettings:
		return "up/k down | enter/left/right change | r restart service | tab view | q quit"
	case viewSupport:
		return "enter build bundle | tab view | q quit"
	default:
		return "tab/1-6 switch view | up/k scroll | q quit"
	}
}

func plainLines(ss []string) []termui.Line {
	out := make([]termui.Line, 0, len(ss))
	for _, s := range ss {
		out = append(out, termui.Line{Text: s})
	}
	return out
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (m *consoleModel) serviceLines() []termui.Line {
	svcs := m.data.services()
	if len(svcs) == 0 {
		return plainLines([]string{"no services discovered in " + autoServicesDir()})
	}
	out := []termui.Line{{Text: fmt.Sprintf("%-24s %-6s %-10s %-40s %s", "SERVICE", "STATE", "PID", "LAST", "LOG"), Style: termui.Dim}}
	for i, s := range svcs {
		line := fmt.Sprintf("%-24s %-6s %-10s %-40s %s", s.ID, s.State, s.PID, s.Last, s.LogType+" "+s.LogPath)
		if s.HasOverride {
			// note override in log column already; keep line short
		}
		style := termui.Plain
		if i == m.cursor {
			style = termui.Selected
			line = "> " + line
		} else {
			line = "  " + line
		}
		_ = style
		st := termui.Plain
		if i == m.cursor {
			st = termui.Selected
		}
		out = append(out, termui.Line{Text: line, Style: st})
	}
	return out
}

func (m *consoleModel) logLinesView(avail int) []termui.Line {
	srcs := m.data.logSources()
	var out []termui.Line
	if len(srcs) > 0 {
		var names []string
		for i, s := range srcs {
			if i == m.logIdx {
				names = append(names, "["+s.Name+"]")
			} else {
				names = append(names, s.Name)
			}
		}
		out = append(out, termui.Line{Text: strings.Join(names, "  "), Style: termui.Accent})
	}
	if len(m.logLines) == 0 {
		m.loadLogs()
	}
	lines := m.logLines
	end := len(lines) - m.logScroll
	if end < 0 {
		end = 0
	}
	start := end - avail + 1
	if start < 0 {
		start = 0
	}
	if start > len(lines) {
		start = len(lines)
	}
	if end > len(lines) {
		end = len(lines)
	}
	for _, l := range lines[start:end] {
		out = append(out, termui.Line{Text: l})
	}
	return out
}

func (m *consoleModel) settingsLines() []termui.Line {
	rows := m.data.settings()
	if len(rows) == 0 {
		return plainLines([]string{"no log settings available"})
	}
	var out []termui.Line
	for i, r := range rows {
		text := fmt.Sprintf("  %-52s %s", r.Label, r.Value)
		st := termui.Plain
		if i == m.cursor {
			text = "> " + strings.TrimSpace(text)
			st = termui.Selected
		}
		out = append(out, termui.Line{Text: text, Style: st})
	}
	return out
}

func (m *consoleModel) supportLines() []termui.Line {
	ci := collectContainerInfo()
	host, _ := os.Hostname()
	out := []termui.Line{
		{Text: "Build a redacted support bundle for a GitHub issue or private send."},
		{Text: ""},
		{Text: "Includes: container details (timezone, hostname, CONTAINER_ENABLE_* flags),"},
		{Text: "          service manifests, init stages, schedule jobs, state outcomes,"},
		{Text: "          active overrides, and log tails."},
		{Text: "Redacted: secret env values, credentials, emails, IPs, tokens, PEM keys."},
		{Text: ""},
		{Text: "Default output: " + support.DefaultOutPath(host, time.Now())},
		{Text: "Image: " + ci.Image + "  nfx: " + ci.NFXVersion},
		{Text: ""},
		{Text: "Press Enter to build the bundle."},
	}
	return out
}

// --- real data provider ---

type realConsoleData struct{}

func (realConsoleData) details() []string {
	ci := collectContainerInfo()
	out := append([]string{}, ci.lines()...)
	out = append(out, "")
	out = append(out, "Init stages:")
	initDir := manifest.InitStateDir()
	if entries, err := os.ReadDir(initDir); err == nil {
		names := []string{}
		for _, e := range entries {
			if !e.IsDir() {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, n := range names {
			out = append(out, fmt.Sprintf("  %-28s %s", n, firstLine(filepath.Join(initDir, n))))
		}
		if len(names) == 0 {
			out = append(out, "  (no init state)")
		}
	} else {
		out = append(out, "  (no init state)")
	}
	out = append(out, "")
	svcs := realConsoleData{}.services()
	out = append(out, fmt.Sprintf("Services: %d   Schedule jobs: %d", len(svcs), len(scheduleJobs())))
	out = append(out, "")
	out = append(out, "Overrides in effect:")
	ov := overrideSummary()
	if ov == "" {
		out = append(out, "  (none)")
	} else {
		out = append(out, ov)
	}
	return out
}

func overrideSummary() string {
	var lines []string
	for k, v := range overrides.LoadGlobal() {
		lines = append(lines, fmt.Sprintf("  global %s=%s", k, v))
	}
	if svcs, err := supervise.Discover(autoServicesDir()); err == nil {
		for _, s := range svcs {
			for k, v := range overrides.LoadService(s.ID) {
				lines = append(lines, fmt.Sprintf("  %s %s=%s", s.ID, k, v))
			}
			if lt, ok := overrides.LogType(s.ID); ok {
				lines = append(lines, fmt.Sprintf("  %s log-type=%s", s.ID, lt))
			}
		}
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func scheduleJobs() []schedule.Job {
	jobs, _, err := schedule.LoadDir(supportSchedDir())
	if err != nil {
		return nil
	}
	return jobs
}

func (realConsoleData) services() []svcRow {
	svcs, err := supervise.Discover(autoServicesDir())
	if err != nil {
		return nil
	}
	out, _ := schedule.LoadState(superviseStateDir())
	logPaths := resolvedServiceLogs()
	var rows []svcRow
	for _, s := range svcs {
		state := "up"
		if s.Down() {
			state = "down"
		}
		pid := "-"
		if p, alive := livePid(childPidFile(superviseStateDir(), s.ID)); alive {
			pid = fmt.Sprint(p)
		}
		last := "-"
		if o, ok := out[s.ID]; ok {
			last = fmt.Sprintf("exit=%d runs=%d last=%s", o.LastExit, o.Runs, o.LastRun.Format(time.RFC3339))
		}
		lt := ""
		if s.ManifestPath != "" {
			lt = "(manifest)"
		}
		if v, ok := overrides.LogType(s.ID); ok {
			lt = "type=" + v
		}
		hasOv := len(overrides.LoadService(s.ID)) > 0
		if _, ok := overrides.LogType(s.ID); ok {
			hasOv = true
		}
		if hasOv && lt == "(manifest)" {
			lt = "override"
		}
		rows = append(rows, svcRow{ID: s.ID, State: state, PID: pid, Last: last, LogPath: logPaths[s.ID], LogType: lt, HasOverride: hasOv})
	}
	return rows
}

func (realConsoleData) schedule() []string {
	jobs := scheduleJobs()
	if len(jobs) == 0 {
		return []string{"no scheduled jobs"}
	}
	out, _ := schedule.LoadState(schedule.DefaultStateDir)
	var lines []string
	for _, j := range jobs {
		line := fmt.Sprintf("%-24s %-16s %s", j.ID, j.Spec, j.Command)
		if o, ok := out[j.ID]; ok {
			line += fmt.Sprintf("   last=%s exit=%d runs=%d", o.LastRun.Format(time.RFC3339), o.LastExit, o.Runs)
		}
		lines = append(lines, line)
	}
	return lines
}

func (realConsoleData) logSources() []logSource {
	srcs := []logSource{{Name: "container", Path: consoleLogPath()}}
	paths := resolvedServiceLogs()
	ids := make([]string, 0, len(paths))
	for id := range paths {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		p := paths[id]
		name := id
		if p == "" {
			name = id + " (no log file)"
		}
		srcs = append(srcs, logSource{Name: name, Path: p})
	}
	// services without manifest logs also appear (legacy)
	if svcs, err := supervise.Discover(autoServicesDir()); err == nil {
		seen := map[string]bool{"container": true}
		for _, id := range ids {
			seen[id] = true
		}
		for _, s := range svcs {
			if !seen[s.ID] {
				srcs = append(srcs, logSource{Name: s.ID + " (no log file)"})
			}
		}
	}
	return srcs
}

var levelKeyRe = regexp.MustCompile(`(?i)(log|level|verbosity|debug)`)

func (realConsoleData) settings() []settingRow {
	var rows []settingRow
	rows = append(rows, settingRow{Kind: setContainer, Label: "Container console level (CONTAINER_LOG_LEVEL)", VarName: "CONTAINER_LOG_LEVEL", Value: effectiveGlobal("CONTAINER_LOG_LEVEL", os.Getenv("CONTAINER_LOG_LEVEL")), Values: logLevels})
	rows = append(rows, settingRow{Kind: setContainer, Label: "Container file level (CONTAINER_LOG_FILE_LEVEL)", VarName: "CONTAINER_LOG_FILE_LEVEL", Value: effectiveGlobal("CONTAINER_LOG_FILE_LEVEL", os.Getenv("CONTAINER_LOG_FILE_LEVEL")), Values: logLevels})

	svcs, _ := supervise.Discover(autoServicesDir())
	logPaths := resolvedServiceLogs()
	for _, svc := range svcs {
		if svc.ManifestPath == "" {
			continue
		}
		keys := []string{"NFX_LOG_LEVEL"}
		if data, err := os.ReadFile(svc.ManifestPath); err == nil {
			if f, err := manifest.Parse(data); err == nil {
				for _, p := range f.Env {
					if levelKeyRe.MatchString(p.Key) {
						keys = append(keys, p.Key)
					}
				}
			}
		}
		seen := map[string]bool{}
		for _, k := range keys {
			if seen[k] {
				continue
			}
			seen[k] = true
			val := overrides.LoadService(svc.ID)[k]
			if val == "" {
				val = "(manifest)"
				// show effective-ish: use manifest env expansion is
				// complex; display current override or marker
				if v := os.Getenv(k); v != "" {
					val = v
				}
			}
			rows = append(rows, settingRow{Kind: setServiceLevel, Label: svc.ID + " log level (" + k + ")", SvcID: svc.ID, VarName: k, Value: val, Values: logLevels, LogPath: logPaths[svc.ID]})
		}
		// log type
		lt := manifestLogType(svc.ManifestPath)
		if v, ok := overrides.LogType(svc.ID); ok {
			lt = v
		}
		rows = append(rows, settingRow{Kind: setServiceLogType, Label: svc.ID + " log type", SvcID: svc.ID, VarName: "log-type", Value: lt, Values: append([]string{}, overrides.LogTypes...), LogPath: logPaths[svc.ID]})
	}
	rows = append(rows, settingRow{Kind: setReset, Label: "Reset all overrides", Value: ""})
	return rows
}

func effectiveGlobal(name, envVal string) string {
	if v := overrides.LoadGlobal()[name]; v != "" {
		return v
	}
	if envVal != "" {
		return envVal
	}
	return "notice"
}

func manifestLogType(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	f, err := manifest.Parse(data)
	if err != nil {
		return ""
	}
	for k, v := range f.Log {
		if k == "type" {
			// may contain ${}; resolve best-effort with env
			base := map[string]string{}
			for _, kv := range os.Environ() {
				if kk, vv, ok := strings.Cut(kv, "="); ok {
					base[kk] = vv
				}
			}
			r, err := manifest.Resolve(f, base)
			if err == nil {
				return r.Log.Type
			}
			if overrides.ValidateLogType(strings.ToLower(v)) {
				return strings.ToLower(v)
			}
			return v
		}
	}
	return ""
}
