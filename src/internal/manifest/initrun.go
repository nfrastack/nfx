// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// init runner: executes a validated InitFile.

package manifest

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"github.com/nfrastack/nfx/internal/license"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	nfxexec "github.com/nfrastack/nfx/internal/exec"
	"github.com/nfrastack/nfx/internal/reaper"
)

type InitOptions struct {
	Env      map[string]string
	Out      io.Writer
	DryRun   bool
	FailExit int
	NfxSelf  string
	Hook     bool
}

type stepState int

const (
	statePending stepState = iota
	stateOK
	stateSkipped
	stateWarned
)

type initRunner struct {
	opts         InitOptions
	path         string
	cur          map[string]string
	file         *InitFile
	files        map[string]bool
	state        map[string]stepState
	notes        map[string]string
	adv          bool
	ent          license.Entitlements
	callDepth    int
	includeDepth int
	includeDir   string
	bgPids       []int
}

func (o *InitOptions) failExit() int {
	if o.FailExit != 0 {
		return o.FailExit
	}
	return 99
}

func isRoot() bool {
	return os.Geteuid() == 0
}

func chownPath(path string, uid, gid int) error {
	if !isRoot() {
		return nil
	}
	if uid == -1 && gid == -1 {
		return nil
	}
	return os.Chown(path, uid, gid)
}

func chmodPath(path string, mode os.FileMode) error {
	mode = mode | 0o020
	if !isRoot() {
		if fi, err := os.Stat(path); err == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
				return nil
			}
		}
	}
	return os.Chmod(path, mode)
}

func chgrpRoot(path string) {
	if st, err := os.Stat(path); err == nil {
		if s, ok := st.Sys().(*syscall.Stat_t); ok && s.Gid == 0 {
			return
		}
	}
	if !isRoot() {
		if gids, err := os.Getgroups(); err == nil {
			for _, g := range gids {
				if g == 0 {
					os.Chown(path, -1, 0)
					return
				}
			}
		}
		return
	}
	os.Chown(path, -1, 0)
}

func loadStageFuncsDirs(stagePath string, licensed bool) []*InitFunc {
	seen := map[string]bool{}
	var out []*InitFunc
	addDir := func(dir string) {
		if dir == "" || seen[dir] {
			return
		}
		seen[dir] = true
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		names := make([]string, 0, len(entries))
		byName := map[string]os.DirEntry{}
		for _, e := range entries {
			if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			if strings.HasSuffix(e.Name(), ".advanced") {
				continue
			}
			if !strings.HasSuffix(e.Name(), ".nfx") {
				continue
			}
			names = append(names, e.Name())
			byName[e.Name()] = e
		}
		sort.Strings(names)
		for _, n := range names {
			e := byName[n]
			fp := filepath.Join(dir, e.Name())
			data, err := os.ReadFile(fp)
			if err != nil {
				continue
			}
			mf, err := ParseInit(data)
			if err != nil {
				continue
			}
			out = append(out, mf.Funcs...)
			if licensed {
				if advData, aerr := os.ReadFile(fp + ".advanced"); aerr == nil {
					if adv, aerr := ParseInit(advData); aerr == nil {
						out = append(out, adv.Funcs...)
					}
				}
			}
		}
	}
	d := filepath.Dir(stagePath)
	if strings.HasSuffix(d, "/init/init.d") {
		addDir(strings.TrimSuffix(d, "/init/init.d") + "/functions")
	}
	addDir("/container/functions")
	addDir("/container/base/functions")
	return out
}

func RunInitFile(path string, opts InitOptions) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("init: read %s: %v", path, err)
	}
	f, err := ParseInit(data)
	if err != nil {
		return nil, fmt.Errorf("init: %s: %v", path, err)
	}
	ent, lwarns := license.LoadEntitlements()
	for _, w := range lwarns {
		fmt.Fprintf(os.Stderr, "[container] [license]: %s\n", w)
	}
	if advData, aerr := os.ReadFile(path + ".advanced"); aerr == nil && ent.Advanced {
		if adv, aerr := ParseInit(advData); aerr == nil {
			f.Funcs = append(f.Funcs, adv.Funcs...)
		}
	}
	f.Funcs = append(f.Funcs, loadStageFuncsDirs(path, ent.Advanced)...)
	if err := ValidateInit(f); err != nil {
		return nil, fmt.Errorf("init: %s: %v", path, err)
	}
	if err := CheckFields(f); err != nil {
		return nil, fmt.Errorf("init: %s: %v", path, err)
	}
	r := &initRunner{
		opts:       opts,
		path:       path,
		cur:        EnvMap(opts.Env, nil),
		file:       f,
		files:      map[string]bool{},
		state:      map[string]stepState{},
		notes:      map[string]string{},
		includeDir: filepath.Dir(path),
	}
	r.adv = ent.Advanced
	r.ent = ent
	var snapWalk func(st *InitStep)
	snapWalk = func(st *InitStep) {
		for _, fg := range st.Files {
			p := expand(fg.Path, r.cur)
			if _, seen := r.files[p]; seen {
				continue
			}
			_, err := os.Stat(p)
			r.files[p] = err == nil
		}
		for _, b := range st.Body {
			snapWalk(b)
		}
	}
	for _, st := range f.Steps {
		snapWalk(st)
	}
	for _, fn := range f.Funcs {
		for _, bst := range fn.Body {
			snapWalk(bst)
		}
	}
	ordered := OrderInit(f.Steps)
	if opts.DryRun {
		r.printPlan(ordered)
		return r.cur, nil
	}
	for _, st := range ordered {
		if err := r.runStep(st); err != nil {
			return nil, err
		}
	}
	r.logf("debug", "init %s: done (%s)", displayInitName(f, path), summaryCounts(r, f))
	if !opts.Hook {
		r.liftoff(path)
	}
	return r.cur, nil
}

func (r *initRunner) writeStateLine(stPath, line string) {
	if cur, err := os.ReadFile(stPath); err == nil && strings.Contains(string(cur), "DONOTSTART") {
		fh, err := os.OpenFile(stPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
		if err != nil {
			r.logf("warn", "liftoff: %v", err)
			return
		}
		defer fh.Close()
		if _, err := io.WriteString(fh, line); err != nil {
			r.logf("warn", "liftoff: %v", err)
		}
		return
	}
	if err := os.WriteFile(stPath, []byte(line), 0o644); err != nil {
		r.logf("warn", "liftoff: %v", err)
	}
}

func (r *initRunner) liftoff(path string) {
	name := filepath.Base(path)
	if name == "" || name == "." || name == "/" {
		return
	}
	if err := os.MkdirAll(InitStateDir(), 0o755); err != nil {
		r.logf("warn", "liftoff: %v", err)
		return
	}
	line := name + " initialized\n"
	if r.file.Name != "" {
		line = r.file.Name + " initialized\n"
	}
	stPath := filepath.Join(InitStateDir(), name)
	r.writeStateLine(stPath, line)
	if sib := strings.TrimSuffix(name, ".nfx"); sib != name {
		r.writeStateLine(filepath.Join(InitStateDir(), sib), line)
	}
}

func displayInitName(f *InitFile, path string) string {
	if f.Name != "" {
		return f.Name
	}
	return filepath.Base(path)
}

func summaryCounts(r *initRunner, f *InitFile) string {
	ok, skip, warn := 0, 0, 0
	var count func(st *InitStep)
	count = func(st *InitStep) {
		switch r.state[st.ID] {
		case stateOK:
			ok++
		case stateSkipped:
			skip++
		case stateWarned:
			warn++
		}
		for _, b := range st.Body {
			count(b)
		}
	}
	for _, st := range f.Steps {
		count(st)
	}
	return fmt.Sprintf("%d ran, %d skipped, %d warned", ok, skip, warn)
}

func (r *initRunner) gatesHold(st *InitStep, env map[string]string) (bool, string) {
	if !matchCond(st.Gates, env) {
		return false, "gate " + describeGates(st.Gates)
	}
	if len(st.Files) > 0 {
		var reasons []string
		for _, fg := range st.Files {
			p := expand(fg.Path, env)
			exists, seen := r.files[p]
			if !seen {
				_, err := os.Stat(p)
				exists = err == nil
			}
			if exists == fg.WantExists {
				return true, ""
			}
			if fg.WantExists {
				reasons = append(reasons, "missing "+p)
			} else {
				reasons = append(reasons, "exists "+p)
			}
		}
		return false, "gate file[" + strings.Join(reasons, " OR ") + "]"
	}
	return true, ""
}

func describeGates(gates []CondVar) string {
	parts := []string{}
	for _, g := range gates {
		op := "="
		if g.Neg {
			op = "!="
		}
		parts = append(parts, g.Var+op+g.Value)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func (r *initRunner) depsReady(st *InitStep) (bool, string) {
	for _, dep := range st.After {
		switch r.state[dep] {
		case stateOK, stateWarned:
		case stateSkipped:
			return false, fmt.Sprintf("after %s skipped", dep)
		default:
			return false, fmt.Sprintf("after %s not completed", dep)
		}
	}
	return true, ""
}

func (r *initRunner) runStep(st *InitStep) error {
	if ok, reason := r.depsReady(st); !ok {
		r.state[st.ID] = stateSkipped
		r.notes[st.ID] = reason
		r.stepLine(st, "skipped (%s)", reason)
		return nil
	}
	if ok, reason := r.gatesHold(st, r.cur); !ok {
		r.state[st.ID] = stateSkipped
		r.notes[st.ID] = reason
		r.stepLine(st, "skipped %s", reason)
		return nil
	}
	r.announceKey(st)
	if err := r.execStep(st, r.cur); err != nil {
		if strings.ToLower(st.Fields["on-fail"]) == "warn" {
			r.state[st.ID] = stateWarned
			r.notes[st.ID] = err.Error()
			level := "warn"
			if st.Has["quiet"] && isTrueWord(st.Fields["quiet"]) {
				level = "debug"
			}
			r.logf(level, "step %s: optional step skipped, continuing: %v", st.ID, err)
			if level != "debug" {
				r.logf("debug", "tolerated failure detail: step=%s op=%s err=%v", st.ID, st.Fields["op"], err)
			}
			r.warnKey(st)
			return nil
		}
		r.state[st.ID] = statePending
		if msg, ok := st.Fields["error"]; ok && r.levelAllows("error") {
			r.logf("error", "step %s: %s", st.ID, expand(msg, r.cur))
		} else {
			r.logf("debug", "step %s: %v", st.ID, err)
		}
		return fmt.Errorf("step %s failed: %v", st.ID, err)
	}
	r.state[st.ID] = stateOK
	r.stepLine(st, "ok")
	r.infoKey(st)
	r.warnKey(st)
	return nil
}

func (r *initRunner) runBody(st *InitStep, env map[string]string, itemID string) error {
	if ok, reason := r.gatesHold(st, env); !ok {
		r.state[st.ID+itemID] = stateSkipped
		r.stepLine(st, "skipped %s %s", itemID, reason)
		return nil
	}
	r.announceKeyEnv(st, env)
	if err := r.execStep(st, env); err != nil {
		if strings.ToLower(st.Fields["on-fail"]) == "warn" {
			r.state[st.ID+itemID] = stateWarned
			level := "warn"
			if st.Has["quiet"] && isTrueWord(st.Fields["quiet"]) {
				level = "debug"
			}
			r.logf(level, "step %s %s: optional step skipped, continuing: %v", st.ID, itemID, err)
			if level != "debug" {
				r.logf("debug", "tolerated failure detail: step=%s item=%s op=%s err=%v", st.ID, itemID, st.Fields["op"], err)
			}
			r.warnKeyEnv(st, env)
			return nil
		}
		if msg, ok := st.Fields["error"]; ok && r.levelAllows("error") {
			r.logf("error", "step %s %s: %s", st.ID, itemID, expand(msg, env))
		} else {
			r.logf("debug", "step %s %s: %v", st.ID, itemID, err)
		}
		return fmt.Errorf("step %s [%s] failed: %v", st.ID, itemID, err)
	}
	r.state[st.ID+itemID] = stateOK
	r.infoKeyEnv(st, env)
	r.warnKeyEnv(st, env)
	return nil
}

func (r *initRunner) opTransform(st *InitStep, env map[string]string) error {
	from := strings.ToLower(strings.TrimSpace(expand(st.Fields["from"], env)))
	switch from {
	case "file":
		return r.transformFile(st, env)
	case "env":
		return r.transformEnv(st, env)
	case "populate":
		return r.transformPopulate(st, env)
	default:
		if num, ok := strings.CutPrefix(from, "tonum_"); ok {
			return r.transformTonum(st, env, num)
		}
		if from == "bool" {
			return r.transformBool(st, env)
		}
		return fmt.Errorf("transform_var from must be file|env|populate|tonum_NN|bool")
	}
}

func (r *initRunner) transformPopulate(st *InitStep, env map[string]string) error {
	var fallbacks []string
	for _, fb := range strings.Split(expand(st.Fields["fallback"], env), ",") {
		if fb = strings.TrimSpace(expand(fb, env)); fb != "" {
			fallbacks = append(fallbacks, fb)
		}
	}
	mandatory := isTrueWord(strings.TrimSpace(expand(st.Fields["mandatory"], env)))
	for _, kv := range st.Lists["set"] {
		d, rhs, ok := strings.Cut(kv, "=")
		dst := strings.TrimSpace(expand(d, env))
		if !ok || dst == "" {
			return fmt.Errorf("transform_var populate needs set = DEST=SRC[|FB,..]")
		}
		parts := strings.Split(rhs, "|")
		src := strings.TrimSpace(expand(parts[0], env))
		if src == "" {
			return fmt.Errorf("transform_var populate needs set = DEST=SRC[|FB,..]")
		}
		var cands []string
		cands = append(cands, src)
		for _, p := range parts[1:] {
			for _, fb := range strings.Split(p, ",") {
				if fb = strings.TrimSpace(expand(fb, env)); fb != "" {
					cands = append(cands, fb)
				}
			}
		}
		cands = append(cands, fallbacks...)
		settled := false
		for _, c := range cands {
			v, present := lookupEnv(env, c)
			if !present {
				continue
			}
			if strings.TrimSpace(v) == "unset" {
				env[dst] = ""
			} else {
				env[dst] = v
			}
			settled = true
			break
		}
		if !settled && mandatory {
			return fmt.Errorf("transform_var populate: need %s to set %s", src, dst)
		}
	}
	return nil
}

func (r *initRunner) transformTonum(st *InitStep, env map[string]string, num string) error {
	if strings.TrimSpace(num) == "" {
		return fmt.Errorf("transform_var tonum needs a number (tonum_01)")
	}
	for _, name := range expandVarList(csvList(expand(st.Fields["vars"], env)), env) {
		v, present := lookupEnv(env, name)
		if !present {
			continue
		}
		pre, rest, _ := strings.Cut(name, "_")
		env[pre+num+"_"+rest] = v
		delete(env, name)
		for k := range env {
			if strings.EqualFold(k, name) && k != name {
				delete(env, k)
			}
		}
	}
	return nil
}

func (r *initRunner) transformBool(st *InitStep, env map[string]string) error {
	form := strings.ToLower(strings.TrimSpace(expand(st.Fields["as"], env)))
	if form == "" {
		return fmt.Errorf("transform_var bool needs as = yesno|onoff|onezero|truefalse")
	}
	caseStr := strings.ToLower(strings.TrimSpace(expand(st.Fields["case"], env)))
	isUpper := caseStr == "upper" || caseStr == "uc" || caseStr == "uppercase"
	isLower := caseStr == "" || caseStr == "lower" || caseStr == "lc" || caseStr == "lowercase"
	if !isUpper && !isLower {
		return fmt.Errorf("transform_var bool: unknown case %q (upper|lower)", strings.TrimSpace(expand(st.Fields["case"], env)))
	}
	for _, name := range expandVarList(csvList(expand(st.Fields["vars"], env)), env) {
		v, present := lookupEnv(env, name)
		if !present {
			continue
		}
		lv := strings.ToLower(strings.TrimSpace(v))
		isTrue := lv == "true" || lv == "yes"
		isFalse := lv == "false" || lv == "no"
		if !isTrue && !isFalse {
			continue
		}
		var out string
		switch form {
		case "yesno":
			out = map[bool]string{true: "yes", false: "no"}[isTrue]
			if isUpper {
				out = map[bool]string{true: "YES", false: "NO"}[isTrue]
			}
		case "onoff":
			out = map[bool]string{true: "ON", false: "off"}[isTrue]
			if isUpper {
				out = map[bool]string{true: "ON", false: "OFF"}[isTrue]
			} else if caseStr != "" {
				out = map[bool]string{true: "on", false: "off"}[isTrue]
			}
		case "onezero":
			out = map[bool]string{true: "1", false: "0"}[isTrue]
		case "truefalse":
			out = map[bool]string{true: "TRUE", false: "FALSE"}[isTrue]
			if isLower && caseStr != "" {
				out = map[bool]string{true: "true", false: "false"}[isTrue]
			}
		default:
			return fmt.Errorf("transform_var bool: unknown form %q (yesno|onoff|onezero|truefalse)", strings.TrimSpace(expand(st.Fields["as"], env)))
		}
		env[name] = out
		for k := range env {
			if strings.EqualFold(k, name) && k != name {
				delete(env, k)
			}
		}
	}
	return nil
}

func resolveEnvTokens(s string, env map[string]string) string {
	for {
		pre, spec, rest, ok := nextEnvToken(s)
		if !ok {
			return s
		}
		var vals []string
		for _, seg := range strings.Split(spec, ":") {
			name, def := seg, ""
			if i := strings.IndexByte(seg, '='); i >= 0 {
				name, def = seg[:i], seg[i+1:]
			}
			name = strings.TrimSpace(name)
			if v, present := lookupEnv(env, name); present && strings.TrimSpace(v) != "" {
				vals = append(vals, strings.TrimSpace(v))
			} else {
				vals = append(vals, def)
			}
		}
		s = pre + strings.Join(vals, ":") + rest
	}
}

func nextEnvToken(s string) (pre, spec, rest string, ok bool) {
	if strings.HasPrefix(s, "env://") {
		return "", s[len("env://"):], "", true
	}
	if strings.HasPrefix(s, "env:") {
		return "", s[len("env:"):], "", true
	}
	i := strings.Index(s, "[env:")
	if i < 0 {
		return "", "", "", false
	}
	pre = s[:i]
	after := s[i+len("[env:"):]
	if j := strings.IndexByte(after, ']'); j >= 0 {
		return pre, after[:j], after[j+1:], true
	}
	return pre, after, "", true
}

func expandVarList(patterns []string, env map[string]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if strings.ContainsAny(p, "*?[") {
			var names []string
			for k := range env {
				ok, _ := pathMatch(p, k)
				if ok {
					names = append(names, k)
				}
			}
			sort.Strings(names)
			for _, n := range names {
				if !seen[n] {
					seen[n] = true
					out = append(out, n)
				}
			}
			continue
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func (r *initRunner) transformEnv(st *InitStep, env map[string]string) error {
	for _, name := range expandVarList(csvList(expand(st.Fields["vars"], env)), env) {
		if v, ok := lookupEnv(env, name); ok {
			env[name] = resolveEnvTokens(v, env)
		}
	}
	return nil
}

func (r *initRunner) transformFile(st *InitStep, env map[string]string) error {
	raw := expand(st.Fields["vars"], env)
	for _, name := range strings.Split(raw, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if fv, ok := lookupEnv(env, name+"_FILE"); ok && strings.TrimSpace(fv) != "" {
			data, err := os.ReadFile(strings.TrimSpace(fv))
			if err != nil {
				return fmt.Errorf("transform_var: %s_FILE points at unreadable file %q", name, strings.TrimSpace(fv))
			}
			env[name] = strings.TrimRight(string(data), "\r\n")
			continue
		}
		if data, err := os.ReadFile(filepath.Join("/run/secrets", name)); err == nil {
			env[name] = strings.TrimRight(string(data), "\r\n")
		}
	}
	return nil
}

func csvList(s string) []string {
	var out []string
	for _, w := range strings.Split(s, ",") {
		if w = strings.TrimSpace(w); w != "" {
			out = append(out, w)
		}
	}
	return out
}

func (r *initRunner) runNfx(ctx context.Context, args ...string) error {
	return r.runNfxEnv(ctx, r.cur, args...)
}

func (r *initRunner) runNfxEnv(ctx context.Context, env map[string]string, args ...string) error {
	cmd := exec.CommandContext(ctx, r.nfxSelf(), args...)
	cmd.Stdin = nil
	lw := &lineWriter{w: r.opts.Out, tag: r.outputTag(nil, nil)}
	cmd.Stdout = lw
	cmd.Stderr = lw
	base := os.Environ()
	merged := map[string]string{}
	for _, kv := range base {
		if k, v, ok := strings.Cut(kv, "="); ok {
			merged[k] = v
		}
	}
	for k, v := range r.cur {
		if _, ok := env[k]; !ok {
			merged[k] = v
		}
	}
	for k, v := range env {
		merged[k] = v
	}
	cmd.Env = cmd.Env[:0]
	for k, v := range merged {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	err := reaper.Run(cmd)
	lw.Flush()
	return err
}

func (r *initRunner) opRenderTemplate(st *InitStep, env map[string]string) error {
	src := strings.TrimSpace(expand(st.Fields["src"], env))
	dst := strings.TrimSpace(expand(st.Fields["dest"], env))
	if src == "" || dst == "" {
		return fmt.Errorf("render_template needs src and dest")
	}
	argv := []string{"parse", "render"}
	if st.Has["newline"] && isTrueWord(strings.TrimSpace(expand(st.Fields["newline"], env))) {
		argv = append(argv, "--newline")
	}
	if st.Has["mode"] {
		argv = append(argv, "--mode", strings.TrimSpace(expand(st.Fields["mode"], env)))
	}
	argv = append(argv, src, dst)
	if st.Has["vars"] {
		argv = append(argv, csvList(expand(st.Fields["vars"], env))...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := r.runNfxEnv(ctx, env, argv...); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return fmt.Errorf("render_template %s -> %s failed: exit %d", src, dst, ee.ExitCode())
		}
		return fmt.Errorf("render_template %s -> %s failed: %v", src, dst, err)
	}
	return nil
}

func (r *initRunner) opUpdateTemplate(st *InitStep, env map[string]string) error {
	rawFiles := strings.TrimSpace(expand(st.Fields["files"], env))
	if rawFiles == "" {
		return fmt.Errorf("update_template needs files")
	}
	argv := []string{"parse", "update"}
	if st.Has["newline"] && isTrueWord(strings.TrimSpace(expand(st.Fields["newline"], env))) {
		argv = append(argv, "--newline")
	}
	for _, f := range csvList(rawFiles) {
		argv = append(argv, strings.TrimSpace(expand(f, env)))
	}
	argv = append(argv, "--")
	argv = append(argv, csvList(expand(st.Fields["vars"], env))...)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := r.runNfxEnv(ctx, env, argv...); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return fmt.Errorf("update_template failed: exit %d", ee.ExitCode())
		}
		return fmt.Errorf("update_template failed: %v", err)
	}
	return nil
}

func (r *initRunner) opTranslate(st *InitStep, env map[string]string) error {
	paths := []string{}
	if st.Has["translate"] {
		paths = append(paths, expand(st.Fields["translate"], env))
	}
	if st.Has["file"] {
		paths = append(paths, expand(st.Fields["file"], env))
	}
	for _, p := range paths {
		data, err := os.ReadFile(strings.TrimSpace(p))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			m := translateLine.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			src, def, dst := m[1], strings.TrimSpace(m[2]), m[3]
			val, present := lookupEnv(env, src)
			if !present {
				val = expand(def, env)
			}
			if _, exists := lookupEnv(env, dst); exists {
				continue
			}
			env[dst] = val
			if present {
				delete(env, src)
				for k := range env {
					if strings.EqualFold(k, src) && k != src {
						delete(env, k)
					}
				}
			}
		}
	}
	return nil
}

func (r *initRunner) opSymlink(st *InitStep, env map[string]string) error {
	src := strings.TrimSpace(expand(st.Fields["src"], env))
	dst := strings.TrimSpace(expand(st.Fields["dest"], env))
	if src == "" || dst == "" {
		return fmt.Errorf("symlink needs src and dest")
	}
	if dir := filepath.Dir(dst); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(dst); err == nil {
		if err := os.Remove(dst); err != nil {
			return err
		}
	}
	if fi, err := os.Stat(dst); err == nil && fi.IsDir() {
		dst = filepath.Join(dst, filepath.Base(src))
		if _, err := os.Lstat(dst); err == nil {
			if err := os.Remove(dst); err != nil {
				return err
			}
		}
	}
	return os.Symlink(src, dst)
}

func (r *initRunner) opRemove(st *InitStep, env map[string]string) error {
	raw := strings.TrimSpace(expand(st.Fields["path"], env))
	if raw == "" {
		return fmt.Errorf("remove needs path")
	}
	recursive := st.Has["recursive"] && isTrueWord(strings.TrimSpace(expand(st.Fields["recursive"], env)))
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		fi, err := os.Lstat(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		if fi.IsDir() {
			if !recursive {
				return fmt.Errorf("remove %q is a directory (need recursive = true)", p)
			}
			if err := os.RemoveAll(p); err != nil {
				return err
			}
			continue
		}
		if err := os.Remove(p); err != nil {
			return err
		}
	}
	return nil
}

func (r *initRunner) opHtpasswd(st *InitStep, env map[string]string) error {
	path := strings.TrimSpace(expand(st.Fields["file"], env))
	user := strings.TrimSpace(expand(st.Fields["user"], env))
	pass := expand(st.Fields["pass"], env)
	if path == "" || user == "" {
		return fmt.Errorf("htpasswd needs file and user")
	}
	if strings.ContainsAny(user, ":\n") {
		return fmt.Errorf("htpasswd: bad user %q", user)
	}
	var entry string
	if st.Has["plain"] && isTrueWord(strings.TrimSpace(expand(st.Fields["plain"], env))) {
		entry = user + ":" + strings.TrimRight(pass, "\n")
	} else {
		sum := md5.Sum([]byte("nfx-init:" + user))
		salt := hex.EncodeToString(sum[:])[:8]
		entry = user + ":" + apr1(pass, salt)
	}
	var kept []string
	if raw, err := os.ReadFile(path); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if line == "" || strings.HasPrefix(line, user+":") {
				continue
			}
			kept = append(kept, line)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("htpasswd: %v", err)
	}
	kept = append(kept, entry)
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	return os.WriteFile(path, []byte(strings.Join(kept, "\n")+"\n"), 0644)
}

func apr1(password, salt string) string {
	const magic = "$apr1$"
	if i := strings.IndexByte(salt, '$'); i >= 0 {
		salt = salt[:i]
	}
	if len(salt) > 8 {
		salt = salt[:8]
	}
	ctx := md5.New()
	ctx.Write([]byte(password + magic + salt))
	fb := md5.New()
	fb.Write([]byte(password + salt + password))
	final := fb.Sum(nil)
	for pl := len(password); pl > 0; {
		if pl > 16 {
			ctx.Write(final[:16])
			pl -= 16
		} else {
			ctx.Write(final[:pl])
			break
		}
	}
	for i := len(password); i != 0; i >>= 1 {
		if i&1 != 0 {
			ctx.Write([]byte{0})
		} else {
			ctx.Write([]byte{password[0]})
		}
	}
	result := ctx.Sum(nil)
	for i := 0; i < 1000; i++ {
		n := md5.New()
		if i&1 != 0 {
			n.Write([]byte(password))
		} else {
			n.Write(result)
		}
		if i%3 != 0 {
			n.Write([]byte(salt))
		}
		if i%7 != 0 {
			n.Write([]byte(password))
		}
		if i&1 != 0 {
			n.Write(result)
		} else {
			n.Write([]byte(password))
		}
		result = n.Sum(nil)
	}
	var out []byte
	out = append(out, magic...)
	out = append(out, salt...)
	out = append(out, '$')
	to64 := func(v uint32, n int) string {
		const itoa64 = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
		var sb strings.Builder
		for i := 0; i < n; i++ {
			sb.WriteByte(itoa64[v&0x3f])
			v >>= 6
		}
		return sb.String()
	}
	out = append(out, to64(uint32(result[0])<<16|uint32(result[6])<<8|uint32(result[12]), 4)...)
	out = append(out, to64(uint32(result[1])<<16|uint32(result[7])<<8|uint32(result[13]), 4)...)
	out = append(out, to64(uint32(result[2])<<16|uint32(result[8])<<8|uint32(result[14]), 4)...)
	out = append(out, to64(uint32(result[3])<<16|uint32(result[9])<<8|uint32(result[15]), 4)...)
	out = append(out, to64(uint32(result[4])<<16|uint32(result[10])<<8|uint32(result[5]), 4)...)
	out = append(out, to64(uint32(result[11]), 2)...)
	return string(out)
}

func (r *initRunner) opEnsureLines(st *InitStep, env map[string]string) error {
	path := strings.TrimSpace(expand(st.Fields["file"], env))
	if path == "" {
		return fmt.Errorf("ensure-lines needs file")
	}
	if len(st.Lists["text"]) == 0 {
		return fmt.Errorf("ensure-lines needs text")
	}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	content := string(data)
	var adds []string
	for i, t := range st.Lists["text"] {
		line := expand(t, env)
		match := line
		if i < len(st.Lists["match"]) {
			match = expand(st.Lists["match"][i], env)
		}
		if match == "" || strings.Contains(content, match) {
			continue
		}
		adds = append(adds, line)
	}
	if len(adds) == 0 {
		return nil
	}
	fh, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer fh.Close()
	for _, line := range adds {
		if _, err := io.WriteString(fh, line+"\n"); err != nil {
			return err
		}
	}
	return nil
}

func ownerOrAs(st *InitStep, env map[string]string) string {
	if v := strings.TrimSpace(expand(st.Fields["as"], env)); v != "" {
		return v
	}
	return strings.TrimSpace(expand(st.Fields["owner"], env))
}

func (r *initRunner) opTouch(st *InitStep, env map[string]string) error {
	path := strings.TrimSpace(expand(st.Fields["file"], env))
	if path == "" {
		return fmt.Errorf("touch needs file")
	}
	fh, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	fh.Close()
	now := time.Now()
	if err := os.Chtimes(path, now, now); err != nil {
		return err
	}
	if as := ownerOrAs(st, env); as != "" {
		id, err := nfxexec.ResolveOutputUser(as, "")
		if err != nil {
			return err
		}
		if id != nil && (id.UID != -1 || id.GID != -1) {
			if err := chownPath(path, id.UID, id.GID); err != nil {
				return err
			}
			chgrpRoot(path)
		}
	}
	if st.Has["mode"] {
		m, err := strconv.ParseUint(strings.TrimSpace(expand(st.Fields["mode"], env)), 8, 32)
		if err != nil {
			return fmt.Errorf("touch: bad mode %q", st.Fields["mode"])
		}
		if err := chmodPath(path, os.FileMode(m)); err != nil {
			return err
		}
	}
	return nil
}

func (r *initRunner) opIniSet(st *InitStep, env map[string]string) error {
	path := expand(st.Fields["file"], env)
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("ini_set: file is required")
	}
	section := expand(st.Fields["section"], env)
	key := expand(st.Fields["key"], env)
	if strings.TrimSpace(key) == "" {
		return fmt.Errorf("ini_set: key is required")
	}
	value := expand(st.Fields["value"], env)
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	lines := []string{}
	if err == nil {
		lines = strings.Split(string(data), "\n")
	}
	secHeader := "[" + section + "]"
	inSec := section == ""
	foundSec := section == ""
	foundKey := false
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			inSec = (t == secHeader)
			if t == secHeader {
				foundSec = true
			}
			continue
		}
		if inSec && !foundKey {
			kv := strings.SplitN(t, "=", 2)
			if len(kv) == 2 && strings.TrimSpace(kv[0]) == key {
				lines[i] = key + " = " + value
				foundKey = true
			}
		}
		_ = i
	}
	if !foundSec && section != "" {
		if len(lines) > 0 && lines[len(lines)-1] != "" {
			lines = append(lines, "")
		}
		lines = append(lines, secHeader)
	}
	if !foundKey {
		ins := key + " = " + value
		if section == "" {
			lines = append([]string{ins}, lines...)
		} else {
			idx := -1
			for i, ln := range lines {
				if strings.TrimSpace(ln) == secHeader {
					idx = i
				} else if idx >= 0 && strings.HasPrefix(strings.TrimSpace(ln), "[") {
					break
				} else if idx >= 0 {
					idx = i
				}
			}
			if idx < 0 {
				lines = append(lines, ins)
			} else {
				lines = append(lines[:idx+1], append([]string{ins}, lines[idx+1:]...)...)
			}
		}
	}
	out := strings.Join(lines, "\n")
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	if err == nil {
		if cur, _ := os.ReadFile(path); string(cur) == out {
			return nil
		}
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(path, []byte(out), 0o644)
}

func (r *initRunner) opIniUnset(st *InitStep, env map[string]string) error {
	path := strings.TrimSpace(expand(st.Fields["file"], env))
	if path == "" {
		return fmt.Errorf("ini_unset: file is required")
	}
	section := strings.TrimSpace(expand(st.Fields["section"], env))
	key := strings.TrimSpace(expand(st.Fields["key"], env))
	if key == "" {
		if k := strings.TrimSpace(expand(st.Fields["path"], env)); k != "" {
			if idx := strings.LastIndex(k, "."); idx >= 0 {
				section, key = k[:idx], k[idx+1:]
			} else {
				key = k
			}
		}
	}
	if key == "" {
		return fmt.Errorf("ini_unset: key (or path) is required")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	secHeader := ""
	if section != "" {
		secHeader = "[" + section + "]"
	}
	lines := strings.Split(string(data), "\n")
	inSec := section == ""
	changed := false
	out := lines[:0]
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			inSec = (section == "" || t == secHeader)
			out = append(out, ln)
			continue
		}
		if inSec {
			if kv := strings.SplitN(t, "=", 2); len(kv) == 2 && strings.TrimSpace(kv[0]) == key {
				changed = true
				continue
			}
		}
		out = append(out, ln)
	}
	if !changed {
		return nil
	}
	return os.WriteFile(path, []byte(strings.Join(out, "\n")), 0o644)
}

func (r *initRunner) opInstall(st *InitStep, env map[string]string) error {
	src := strings.TrimSpace(expand(st.Fields["src"], env))
	dst := strings.TrimSpace(expand(st.Fields["dest"], env))
	if src == "" || dst == "" {
		return fmt.Errorf("install needs src, dest")
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("install: %v", err)
	}
	mode := os.FileMode(0644)
	if st.Has["mode"] {
		m, err := strconv.ParseUint(strings.TrimSpace(expand(st.Fields["mode"], env)), 8, 32)
		if err != nil {
			return fmt.Errorf("install: bad mode %q", st.Fields["mode"])
		}
		mode = os.FileMode(m)
	}
	if dir := filepath.Dir(dst); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	if err := writeFileAtomicManifest(dst, raw, mode); err != nil {
		return fmt.Errorf("install: %v", err)
	}
	if as := ownerOrAs(st, env); as != "" {
		id, err := nfxexec.ResolveOutputUser(as, "")
		if err != nil {
			return err
		}
		if id != nil && (id.UID != -1 || id.GID != -1) {
			if err := chownPath(dst, id.UID, id.GID); err != nil {
				return err
			}
			chgrpRoot(dst)
		}
	}
	return nil
}

func writeFileAtomicManifest(dst string, raw []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".nfx-install-*")
	if err != nil {
		return err
	}
	tname := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(tname)
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		os.Remove(tname)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tname)
		return err
	}
	return os.Rename(tname, dst)
}

func hasOverlayContent(path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return false
	}
	if !fi.IsDir() {
		return true
	}
	found := false
	_ = filepath.Walk(path, func(p string, info os.FileInfo, err error) error {
		if err != nil || p == path || info == nil || info.IsDir() {
			return nil
		}
		found = true
		return filepath.SkipAll
	})
	return found
}

func hasRunnableScripts(dir string) bool {
	if dir == "" {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		fi, err := e.Info()
		if err == nil && fi.Mode()&0o111 != 0 {
			return true
		}
	}
	return false
}

func (r *initRunner) opCopy(st *InitStep, env map[string]string) error {
	src := strings.TrimSpace(expand(st.Fields["src"], env))
	dst := strings.TrimSpace(expand(st.Fields["dest"], env))
	if !r.ent.Allows(license.FeatureCustomFiles) {
		if hasOverlayContent(src) {
			r.logf("warn", "custom_files skipped: feature %s not granted", license.FeatureCustomFiles)
		} else {
			r.logf("debug", "custom_files: nothing to overlay from %s", src)
		}
		return nil
	}
	if src == "" || dst == "" {
		return fmt.Errorf("custom_files needs src, dest")
	}
	if err := copyTree(src, dst); err != nil {
		return fmt.Errorf("custom_files: %v", err)
	}
	if as := ownerOrAs(st, env); as != "" {
		id, err := nfxexec.ResolveOutputUser(as, "")
		if err != nil {
			return err
		}
		if id != nil && (id.UID != -1 || id.GID != -1) {
			if err := chownTree(dst, id.UID, id.GID); err != nil {
				return err
			}
		}
	}
	return nil
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dst, 0755)
		}
		out := filepath.Join(dst, rel)
		if fi.IsDir() {
			return os.MkdirAll(out, fi.Mode().Perm())
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			os.Remove(out)
			return os.Symlink(target, out)
		}
		if !fi.Mode().IsRegular() {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(out), 0755); err != nil {
			return err
		}
		return os.WriteFile(out, raw, fi.Mode().Perm())
	})
}

func chownTree(root string, uid, gid int) error {
	return filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		uid, gid := uid, gid
		if uid < 0 || gid < 0 {
			cur, err := os.Stat(p)
			if err != nil {
				return err
			}
			if st, ok := cur.Sys().(*syscall.Stat_t); ok {
				if uid < 0 {
					uid = int(st.Uid)
				}
				if gid < 0 {
					gid = int(st.Gid)
				}
			}
		}
		return chownPath(p, uid, gid)
	})
}

func (r *initRunner) opRunScripts(st *InitStep, env map[string]string) error {
	dir := strings.TrimSpace(expand(st.Fields["dir"], env))
	if !r.ent.Allows(license.FeatureCustomScripts) {
		if hasRunnableScripts(dir) {
			r.logf("warn", "custom_scripts skipped: feature %s not granted", license.FeatureCustomScripts)
		} else {
			r.logf("debug", "custom_scripts: nothing to run in %s", dir)
		}
		return nil
	}
	if dir == "" {
		return fmt.Errorf("custom_scripts needs dir")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("custom_scripts: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, n := range names {
		full := filepath.Join(dir, n)
		fi, err := os.Stat(full)
		if err != nil || fi.IsDir() || fi.Mode()&0o111 == 0 {
			continue
		}
		head := make([]byte, 2)
		fh, err := os.Open(full)
		if err != nil {
			return fmt.Errorf("custom_scripts: %v", err)
		}
		m, _ := fh.Read(head)
		fh.Close()
		if m < 2 || head[0] != '#' || head[1] != '!' {
			return fmt.Errorf("custom_scripts: %s has no shebang line", full)
		}
		cmd := exec.Command(full)
		cmd.Stdin = nil
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := reaper.Run(cmd); err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				return fmt.Errorf("custom_scripts: %s exited %d", full, ee.ExitCode())
			}
			return fmt.Errorf("custom_scripts: %s: %v", full, err)
		}
	}
	return nil
}

func (r *initRunner) opWait(st *InitStep, env map[string]string) error {
	kind := strings.ToLower(strings.TrimSpace(expand(st.Fields["type"], env)))
	if kind == "" {
		return fmt.Errorf("wait needs type = tcp|http|file|dir|socket|mysql|pgsql")
	}
	var args []string
	for _, f := range []string{"timeout", "interval", "retries"} {
		if st.Has[f] {
			args = append(args, "--"+f, strings.TrimSpace(expand(st.Fields[f], env)))
		}
	}
	get := func(k string) string { return strings.TrimSpace(expand(st.Fields[k], env)) }
	switch kind {
	case "tcp":
		if get("host") == "" || get("port") == "" {
			return fmt.Errorf("wait tcp needs host + port")
		}
		args = append(args, "tcp", get("host"), get("port"))
	case "http", "https":
		if get("url") == "" {
			return fmt.Errorf("wait http needs url")
		}
		args = append(args, kind, get("url"))
	case "file", "dir", "socket", "unix":
		if get("path") == "" {
			return fmt.Errorf("wait %s needs path", kind)
		}
		args = append(args, kind, get("path"))
	case "mysql":
		for _, k := range []string{"host", "port"} {
			if get(k) == "" {
				return fmt.Errorf("wait mysql needs host + port")
			}
		}
		args = append(args, "mysql", get("host"), get("port"))
		if get("user") != "" {
			args = append(args, get("user"))
			if get("pass") != "" {
				args = append(args, get("pass"))
			}
		}
	case "pgsql", "postgres":
		for _, k := range []string{"host", "port"} {
			if get(k) == "" {
				return fmt.Errorf("wait pgsql needs host + port")
			}
		}
		args = append(args, "pgsql", get("host"), get("port"))
		if get("user") != "" {
			args = append(args, get("user"))
		}
	default:
		return fmt.Errorf("wait: unknown type %q", kind)
	}
	args = append([]string{"wait"}, args...)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := r.runNfxEnv(ctx, env, args...); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return fmt.Errorf("wait %s not ready: exit %d", kind, ee.ExitCode())
		}
		return fmt.Errorf("wait %s: %v", kind, err)
	}
	return nil
}

func (r *initRunner) opServiceStop(st *InitStep, env map[string]string) error {
	name := strings.TrimSpace(expand(st.Fields["name"], env))
	if name == "" {
		name = filepath.Base(r.path)
	}
	if name == "" || name == "." || name == "/" {
		return fmt.Errorf("service_stop needs a stage name")
	}
	if err := os.MkdirAll(InitStateDir(), 0o755); err != nil {
		return err
	}
	write := func(n string) error {
		fh, err := os.OpenFile(filepath.Join(InitStateDir(), n), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		defer fh.Close()
		if _, err := io.WriteString(fh, "DONOTSTART added by "+n+"\n"); err != nil {
			return err
		}
		return nil
	}
	if err := write(name); err != nil {
		return err
	}
	if sib := strings.TrimSuffix(name, ".nfx"); sib != name {
		if err := write(sib); err != nil {
			return err
		}
	}
	r.logf("debug", "service %s disabled, will not start", name)
	return nil
}

func (r *initRunner) execStep(st *InitStep, env map[string]string) error {
	op := strings.ToLower(st.Op)
	if st.Op == altLoopOp {
		op = "loop"
	}
	if !initExecOps[op] && st.Op != altLoopOp {
		return fmt.Errorf("op %q not yet implemented (wait for a later pilot)", st.Op)
	}
	switch op {
	case "create_folder":
		return r.opMkdir(st, env)
	case "exec":
		return r.opExec(st, env)
	case "stop":
		return r.opStopBackground(st, env)
	case "calc":
		return r.opCalc(st, env)
	case "require", "sanity_var":
		return r.opRequire(st, env)
	case "env":
		return r.opEnv(st, env)
	case "write_file":
		return r.opWrite(st, env)
	case "message":
		return r.opMessage(st, env)
	case "user":
		return r.opUserEnsure(st, env)
	case "transform_var", "transform":
		return r.opTransform(st, env)
	case "render_template":
		return r.opRenderTemplate(st, env)
	case "update_template":
		return r.opUpdateTemplate(st, env)
	case "translate":
		return r.opTranslate(st, env)
	case "symlink", "ln":
		return r.opSymlink(st, env)
	case "install":
		return r.opInstall(st, env)
	case "custom_files":
		return r.opCopy(st, env)
	case "custom_scripts":
		return r.opRunScripts(st, env)
	case "remove", "rm":
		return r.opRemove(st, env)
	case "ensure-lines":
		return r.opEnsureLines(st, env)
	case "touch":
		return r.opTouch(st, env)
	case "ini", "ini_set":
		return r.opIniSet(st, env)
	case "ini_unset", "ini-unset", "ini_del", "ini-del":
		return r.opIniUnset(st, env)
	case "json", "json_set":
		return r.opJSONSet(st, env)
	case "json_unset", "json-unset", "json_del", "json-del":
		return r.opJSONUnset(st, env)
	case "json_get":
		return r.opGet(st, env)
	case "yaml", "yaml_set", "yml", "yml_set":
		return r.opYAMLSet(st, env)
	case "yaml_unset", "yaml-unset", "yaml_del", "yaml-del", "yml_unset", "yml-unset":
		return r.opYAMLUnset(st, env)
	case "toml", "toml_set":
		return r.opTOMLSet(st, env)
	case "toml_unset", "toml-unset", "toml_del", "toml-del":
		return r.opTOMLUnset(st, env)
	case "xml", "xml_set":
		return r.opXMLSet(st, env)
	case "xml_unset", "xml-unset", "xml_del", "xml-del":
		return r.opXMLUnset(st, env)
	case "htpasswd":
		return r.opHtpasswd(st, env)
	case "service_stop":
		return r.opServiceStop(st, env)
	case "call":
		return r.opCall(st, env)
	case "include":
		return r.opInclude(st, env)
	case "wait":
		return r.opWait(st, env)
	case "wait_for_port":
		if !st.Has["type"] {
			st.Fields["type"] = "tcp"
		}
		return r.opWait(st, env)
	case "random":
		return r.opRandom(st, env)
	case "wait_for_socket":
		if !st.Has["type"] {
			st.Fields["type"] = "socket"
		}
		return r.opWait(st, env)
	case "loop":
		return r.opLoop(st, env)
	default:
		return fmt.Errorf("op %q not yet implemented (wait for a later pilot)", st.Op)
	}
}

func (r *initRunner) opMkdir(st *InitStep, env map[string]string) error {
	raw := expand(st.Fields["path"], env)
	owner := strings.TrimSpace(expand(st.Fields["owner"], env))
	modeStr := strings.TrimSpace(expand(st.Fields["mode"], env))
	var uid, gid = -1, -1
	if owner != "" {
		id, err := nfxexec.ResolveOutputUser(owner, "")
		if err != nil {
			return err
		}
		if id != nil {
			uid, gid = id.UID, id.GID
		}
	}
	mode := os.FileMode(0755)
	if modeStr != "" {
		n, err := strconv.ParseUint(modeStr, 8, 32)
		if err != nil {
			return fmt.Errorf("bad mode %q", modeStr)
		}
		mode = os.FileMode(n)
	}
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if err := os.MkdirAll(p, mode); err != nil {
			return err
		}
		if uid != -1 || gid != -1 {
			if err := chownPath(p, uid, gid); err != nil {
				return err
			}
		}
		chgrpRoot(p)
		if modeStr != "" {
			if err := chmodPath(p, mode); err != nil {
				return err
			}
		} else {
			chmodPath(p, mode)
		}
	}
	return nil
}

func quietOverrideActive(env map[string]string) bool {
	for _, key := range []string{"CONTAINER_SHOW_OUTPUT", "SHOW_OUTPUT", "DEBUG_MODE"} {
		if isTrueWord(logEnv(env, key)) {
			return true
		}
	}
	switch strings.ToLower(strings.TrimSpace(logEnv(env, "CONTAINER_LOG_LEVEL"))) {
	case "debug", "trace":
		return true
	}
	return false
}

func (r *initRunner) opExec(st *InitStep, env map[string]string) error {
	argv := SplitArgs(expand(st.Fields["command"], env))
	if len(argv) == 0 {
		return fmt.Errorf("empty command")
	}
	timeout := 60 * time.Second
	if st.Has["timeout"] {
		d, err := ParseInitTimeout(expand(st.Fields["timeout"], env))
		if err != nil {
			return err
		}
		if d > 0 {
			timeout = d
		}
	}
	isBg := st.Has["background"] && isTrueWord(strings.TrimSpace(expand(st.Fields["background"], env)))
	ctx := context.Background()
	cancel := func() {}
	if timeout > 0 && !isBg {
		ctx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	dir := strings.TrimSpace(expand(st.Fields["dir"], env))
	if dir == "" {
		dir = strings.TrimSpace(r.file.Dir)
	}
	if dir == "" {
		dir = "/"
	}
	cmd.Dir = dir
	cmd.Stdin = nil
	if sf := strings.TrimSpace(expand(st.Fields["stdin"], env)); sf != "" {
		fh, err := os.Open(sf)
		if err != nil {
			return fmt.Errorf("exec stdin: %v", err)
		}
		defer fh.Close()
		cmd.Stdin = fh
		r.logf("debug", "%s: exec stdin opened %s", st.ID, sf)
	}
	var lw *lineWriter
	var dw *debugLines
	var qw *lineWriter
	var qb bytes.Buffer
	var capBuf bytes.Buffer
	forceShow := quietOverrideActive(env)
	quietWanted := st.Has["quiet"] && isTrueWord(strings.TrimSpace(expand(st.Fields["quiet"], env)))
	captureVar := strings.TrimSpace(expand(st.Fields["capture"], env))
	if captureVar != "" {
		cmd.Stdout = &capBuf
		if st.Has["capture-stderr"] && isTrueWord(strings.TrimSpace(expand(st.Fields["capture-stderr"], env))) {
			cmd.Stderr = &capBuf
		} else {
			lw = &lineWriter{w: r.opts.Out, tag: r.outputTag(st, env)}
			cmd.Stderr = lw
		}
	} else if quietWanted && !forceShow {
		if isBg {
			dw = &debugLines{r: r}
			cmd.Stdout = dw
			cmd.Stderr = dw
		} else {
			qw = &lineWriter{w: &qb, tag: r.outputTag(st, env)}
			cmd.Stdout = qw
			cmd.Stderr = qw
		}
	} else {
		lw = &lineWriter{w: r.opts.Out, tag: r.outputTag(st, env)}
		cmd.Stdout = lw
		cmd.Stderr = lw
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	mergedExec := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			mergedExec[k] = v
		}
	}
	for k, v := range env {
		mergedExec[k] = v
	}
	for k, v := range mergedExec {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	spec := strings.TrimSpace(expand(st.Fields["run-as"], env))
	if spec == "" {
		spec = strings.TrimSpace(expand(st.Fields["as"], env))
	}
	if spec != "" {
		if !isRoot() {
			r.logf("note", "%s: running as uid %d (run-as %q skipped, unprivileged)", st.ID, os.Geteuid(), spec)
		} else {
			id, err := nfxexec.ResolveRunUser(spec)
			if err != nil {
				return err
			}
			if id != nil {
				cmd.SysProcAttr.Credential = &syscall.Credential{
					Uid:         uint32(id.UID),
					Gid:         uint32(id.GID),
					NoSetGroups: true,
				}
			}
		}
	}
	if isBg {
		if err := cmd.Start(); err != nil {
			if lw != nil {
				lw.Flush()
			}
			if dw != nil {
				dw.Flush()
			}
			return fmt.Errorf("background start: %v", err)
		}
		pid := 0
		if cmd.Process != nil {
			pid = cmd.Process.Pid
		}
		go func() {
			err := reaper.Wait(cmd)
			if lw != nil {
				lw.Flush()
			}
			if dw != nil {
				dw.Flush()
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "[container] background process %d exited: %v\n", pid, err)
			} else {
				r.logf("debug", "background process %d exited", pid)
			}
		}()
		r.bgPids = append(r.bgPids, pid)
		r.logf("debug", "started background process %d", pid)
		return nil
	}
	if err := reaper.Run(cmd); err != nil {
		if lw != nil {
			lw.Flush()
		}
		if dw != nil {
			dw.Flush()
		}
		if qw != nil {
			qw.Flush()
			if qb.Len() > 0 {
				fmt.Fprintf(r.opts.Out, "%s %s[quiet step failed; showing buffered output; set CONTAINER_SHOW_OUTPUT=TRUE to stream live]\n", stampNow(), r.outputTag(st, env))
				io.WriteString(r.opts.Out, qb.String())
			}
		}
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("timeout after %s", timeout)
		}
		if ee, ok := err.(*exec.ExitError); ok {
			return fmt.Errorf("exit %d", ee.ExitCode())
		}
		return err
	}
	if lw != nil {
		lw.Flush()
	}
	if dw != nil {
		dw.Flush()
	}
	if qw != nil {
		qw.Flush()
	}
	if captureVar != "" {
		out := strings.TrimSpace(capBuf.String())
		if take := strings.ToLower(strings.TrimSpace(expand(st.Fields["capture-take"], env))); take != "" {
			lines := strings.Split(out, "\n")
			var kept []string
			for _, l := range lines {
				if strings.TrimSpace(l) != "" {
					kept = append(kept, l)
				}
			}
			if len(kept) > 0 {
				if take == "first" {
					out = strings.TrimSpace(kept[0])
				} else {
					out = strings.TrimSpace(kept[len(kept)-1])
				}
			}
		}
		env[captureVar] = out
	}
	return nil
}

func (r *initRunner) opRandom(st *InitStep, env map[string]string) error {
	name := strings.TrimSpace(expand(st.Fields["var"], env))
	if name == "" {
		return fmt.Errorf("random needs var")
	}
	kind := strings.ToLower(strings.TrimSpace(expand(st.Fields["kind"], env)))
	n := 32
	if st.Has["length"] {
		v, err := strconv.Atoi(strings.TrimSpace(expand(st.Fields["length"], env)))
		if err != nil || v <= 0 || v > 4096 {
			return fmt.Errorf("random length must be 1..4096")
		}
		n = v
	}
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return err
	}
	switch kind {
	case "", "hex":
		env[name] = hex.EncodeToString(buf)
	case "uuid":
		b := buf
		if len(b) < 16 {
			b = make([]byte, 16)
			rand.Read(b)
		}
		b[6] = (b[6] & 0x0f) | 0x40
		b[8] = (b[8] & 0x3f) | 0x80
		env[name] = fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
	default:
		return fmt.Errorf("random kind %q (want hex|uuid)", kind)
	}
	return nil
}

func (r *initRunner) opRequire(st *InitStep, env map[string]string) error {
	v, _ := lookupEnv(env, strings.TrimSpace(expand(st.Fields["var"], env)))
	if strings.TrimSpace(v) != "" {
		return nil
	}
	return fmt.Errorf("%s", expand(st.Fields["message"], env))
}

func (r *initRunner) opEnv(st *InitStep, env map[string]string) error {
	for _, kv := range st.Lists["set"] {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return fmt.Errorf("bad set %q (want K=V)", kv)
		}
		env[strings.TrimSpace(k)] = expand(strings.TrimSpace(v), env)
	}
	for _, f := range csvList(expand(st.Fields["file"], env)) {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			return fmt.Errorf("env file %s: %v", f, err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			k = strings.TrimSpace(k)
			if !ok || !validName(k) {
				continue
			}
			v = strings.TrimSpace(v)
			if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
				v = v[1 : len(v)-1]
			}
			if cur, present := lookupEnv(env, k); present && strings.TrimSpace(cur) != "" {
				continue
			}
			env[k] = v
		}
	}
	return nil
}

func (r *initRunner) opCalc(st *InitStep, env map[string]string) error {
	for _, kv := range st.Lists["set"] {
		k, v, ok := strings.Cut(kv, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return fmt.Errorf("bad calc %q (want set = VAR=EXPR)", kv)
		}
		n, err := calcEval(expand(strings.TrimSpace(v), env))
		if err != nil {
			return fmt.Errorf("calc %q: %v", strings.TrimSpace(v), err)
		}
		env[k] = strconv.FormatInt(n, 10)
	}
	return nil
}

func calcEval(s string) (int64, error) {
	p := &calcParser{s: s}
	n, err := p.expr()
	if err != nil {
		return 0, err
	}
	p.skip()
	if p.i != len(p.s) {
		return 0, fmt.Errorf("unexpected %q", p.s[p.i:])
	}
	return n, nil
}

type calcParser struct {
	s string
	i int
}

func (p *calcParser) skip() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t') {
		p.i++
	}
}

func (p *calcParser) expr() (int64, error) {
	l, err := p.term()
	if err != nil {
		return 0, err
	}
	for {
		p.skip()
		if p.i >= len(p.s) || (p.s[p.i] != '+' && p.s[p.i] != '-') {
			break
		}
		op := p.s[p.i]
		p.i++
		rv, err := p.term()
		if err != nil {
			return 0, err
		}
		if op == '+' {
			l += rv
		} else {
			l -= rv
		}
	}
	return l, nil
}

func (p *calcParser) term() (int64, error) {
	l, err := p.factor()
	if err != nil {
		return 0, err
	}
	for {
		p.skip()
		if p.i >= len(p.s) || (p.s[p.i] != '*' && p.s[p.i] != '/' && p.s[p.i] != '%') {
			break
		}
		op := p.s[p.i]
		p.i++
		rv, err := p.factor()
		if err != nil {
			return 0, err
		}
		switch op {
		case '*':
			l *= rv
		case '/':
			if rv == 0 {
				return 0, fmt.Errorf("division by zero")
			}
			l /= rv
		case '%':
			if rv == 0 {
				return 0, fmt.Errorf("modulo by zero")
			}
			l %= rv
		}
	}
	return l, nil
}

func (p *calcParser) factor() (int64, error) {
	p.skip()
	if p.i >= len(p.s) {
		return 0, fmt.Errorf("empty expression")
	}
	if p.s[p.i] == '(' {
		p.i++
		n, err := p.expr()
		if err != nil {
			return 0, err
		}
		p.skip()
		if p.i >= len(p.s) || p.s[p.i] != ')' {
			return 0, fmt.Errorf("missing closing paren")
		}
		p.i++
		return n, nil
	}
	if p.s[p.i] == '-' || p.s[p.i] == '+' {
		neg := p.s[p.i] == '-'
		p.i++
		n, err := p.factor()
		if err != nil {
			return 0, err
		}
		if neg {
			return -n, nil
		}
		return n, nil
	}
	start := p.i
	for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
		p.i++
	}
	if start == p.i {
		return 0, fmt.Errorf("expected number at %q", p.s[p.i:])
	}
	n, err := strconv.ParseInt(p.s[start:p.i], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("bad number %q", p.s[start:p.i])
	}
	return n, nil
}

func (r *initRunner) opWrite(st *InitStep, env map[string]string) error {
	path := expand(st.Fields["file"], env)
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("empty file")
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	appendMode := false
	if st.Has["append"] {
		appendMode = isTrueWord(strings.TrimSpace(expand(st.Fields["append"], env)))
	}
	var lines []string
	for _, t := range st.Lists["text"] {
		lines = append(lines, expand(t, env))
	}
	if !appendMode {
		want := ""
		if len(lines) > 0 {
			want = strings.Join(lines, "\n") + "\n"
		}
		if cur, err := os.ReadFile(path); err == nil && string(cur) == want {
			r.logf("debug", "write_file %s: unchanged, skipping", path)
			return nil
		}
	}
	flag := os.O_WRONLY | os.O_CREATE
	if appendMode {
		flag |= os.O_APPEND
	} else {
		flag |= os.O_TRUNC
	}
	mode := os.FileMode(0o644)
	if st.Has["mode"] {
		if m, err := parseFileMode(expand(st.Fields["mode"], env)); err == nil {
			mode = m
		} else {
			return fmt.Errorf("bad mode %q", st.Fields["mode"])
		}
	}
	fh, err := os.OpenFile(path, flag, mode)
	if err != nil {
		return err
	}
	defer fh.Close()
	for _, line := range lines {
		if _, err := io.WriteString(fh, line+"\n"); err != nil {
			return err
		}
	}
	if as := ownerOrAs(st, env); as != "" {
		id, err := nfxexec.ResolveOutputUser(as, "")
		if err != nil {
			return err
		}
		if id != nil && (id.UID != -1 || id.GID != -1) {
			if err := chownPath(path, id.UID, id.GID); err != nil {
				return err
			}
			chgrpRoot(path)
		}
	}
	return nil
}

func (r *initRunner) opMessage(st *InitStep, env map[string]string) error {
	level := "info"
	if st.Has["level"] {
		level = strings.ToLower(strings.TrimSpace(expand(st.Fields["level"], env)))
	}
	switch level {
	case "debug", "info", "notice", "warn", "error":
	default:
		return fmt.Errorf("bad level %q (want debug|info|notice|warn|error)", st.Fields["level"])
	}
	var lines []string
	for _, t := range st.Lists["text"] {
		lines = append(lines, expand(t, env))
	}
	if len(lines) == 0 && st.Has["message"] {
		lines = append(lines, expand(st.Fields["message"], env))
	}
	outTag := r.outputTag(st, env)
	for _, line := range lines {
		r.logfTag(outTag, level, "%s", line)
	}
	return nil
}

func (r *initRunner) nfxSelf() string {
	if r.opts.NfxSelf != "" {
		return r.opts.NfxSelf
	}
	self, err := os.Executable()
	if err != nil {
		return "nfx"
	}
	if base := filepath.Base(self); base != "nfx" && base != "nfx.exe" {
		if p, err := exec.LookPath("nfx"); err == nil {
			return p
		}
	}
	return self
}

func (r *initRunner) opUserEnsure(st *InitStep, env map[string]string) error {
	get := func(k string) string {
		return strings.TrimSpace(expand(st.Fields[k], env))
	}
	name := get("user")
	if name == "" {
		return fmt.Errorf("user_ensure needs user")
	}
	if !isRoot() {
		r.logf("note", "%s: skipping user %q setup (unprivileged)", st.ID, name)
		return nil
	}
	argv := []string{"user", "add"}
	for _, f := range []string{"uid", "gid", "group", "groups", "home", "shell"} {
		if v := get(f); v != "" {
			argv = append(argv, "--"+f, v)
		}
	}
	if st.Has["system"] && isTrueWord(get("system")) {
		argv = append(argv, "--system")
	}
	if st.Has["no-home"] && isTrueWord(get("no-home")) {
		argv = append(argv, "--no-home")
	}
	argv = append(argv, name)
	timeout := 60 * time.Second
	if st.Has["timeout"] {
		if d, err := ParseInitTimeout(expand(st.Fields["timeout"], env)); err == nil && d > 0 {
			timeout = d
		}
	}
	ctx := context.Background()
	cancel := func() {}
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	cmd := exec.CommandContext(ctx, r.nfxSelf(), argv...)
	cmd.Stdin = nil
	lw := &lineWriter{w: r.opts.Out, tag: r.outputTag(st, env)}
	cmd.Stdout = lw
	cmd.Stderr = lw
	if err := reaper.Run(cmd); err != nil {
		lw.Flush()
		if ee, ok := err.(*exec.ExitError); ok {
			return fmt.Errorf("user add %s failed: exit %d", name, ee.ExitCode())
		}
		return fmt.Errorf("user add %s failed: %v", name, err)
	}
	lw.Flush()
	return nil
}

const maxCallDepth = 32

func (r *initRunner) funcByName(name string) *InitFunc {
	want := strings.ToLower(strings.TrimSpace(name))
	for _, fn := range r.file.Funcs {
		if strings.ToLower(fn.Name) == want {
			return fn
		}
	}
	return nil
}

func (r *initRunner) opCall(st *InitStep, env map[string]string) error {
	name := strings.TrimSpace(st.Fields["func"])
	if name == "" {
		return fmt.Errorf("call needs func=...")
	}
	fn := r.funcByName(name)
	if fn == nil {
		return nil
	}
	if r.callDepth >= maxCallDepth {
		return fmt.Errorf("call depth exceeded (func cycle?)")
	}
	child := make(map[string]string, len(env)+len(fn.Params))
	for k, v := range env {
		child[k] = v
	}
	for _, set := range st.Lists["set"] {
		k, v, _ := strings.Cut(set, "=")
		k = strings.TrimSpace(k)
		child[k] = expand(strings.TrimSpace(v), env)
	}
	r.callDepth++
	defer func() { r.callDepth-- }()
	for _, b := range fn.Body {
		if err := r.runBody(b, child, ""); err != nil {
			return err
		}
	}
	for k, v := range child {
		env[k] = v
	}
	if adv := r.funcByName(name + "_advanced"); adv != nil {
		achild := make(map[string]string, len(env)+len(adv.Params))
		for k, v := range env {
			achild[k] = v
		}
		for _, set := range st.Lists["set"] {
			k, v, _ := strings.Cut(set, "=")
			k = strings.TrimSpace(k)
			achild[k] = expand(strings.TrimSpace(v), env)
		}
		r.callDepth++
		defer func() { r.callDepth-- }()
		for _, b := range adv.Body {
			if err := r.runBody(b, achild, ""); err != nil {
				return err
			}
		}
		for k, v := range achild {
			env[k] = v
		}
	}
	return nil
}

func (r *initRunner) opInclude(st *InitStep, env map[string]string) error {
	raw := strings.TrimSpace(expand(st.Fields["file"], env))
	if raw == "" {
		return fmt.Errorf("include needs file=...")
	}
	path := raw
	if !filepath.IsAbs(path) {
		path = filepath.Join(r.includeDir, path)
	}
	if r.includeDepth >= maxCallDepth {
		return fmt.Errorf("include depth exceeded (file cycle?)")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("include %s: %v", path, err)
	}
	mf, err := ParseInit(data)
	if err != nil {
		return fmt.Errorf("include %s: %v", path, err)
	}
	if err := ValidateInit(mf); err != nil {
		return fmt.Errorf("include %s: %v", path, err)
	}
	if err := CheckFields(mf); err != nil {
		return fmt.Errorf("include %s: %v", path, err)
	}
	if len(mf.Funcs) > 0 {
		r.file.Funcs = append(r.file.Funcs, mf.Funcs...)
	}
	var snapWalk func(s *InitStep)
	snapWalk = func(s *InitStep) {
		for _, fg := range s.Files {
			p := expand(fg.Path, r.cur)
			if _, seen := r.files[p]; seen {
				continue
			}
			_, err := os.Stat(p)
			r.files[p] = err == nil
		}
		for _, b := range s.Body {
			snapWalk(b)
		}
	}
	for _, s := range mf.Steps {
		snapWalk(s)
	}
	r.includeDepth++
	defer func() { r.includeDepth-- }()
	prevDir := r.includeDir
	r.includeDir = filepath.Dir(path)
	defer func() { r.includeDir = prevDir }()
	for _, s := range OrderInit(mf.Steps) {
		if err := r.runStep(s); err != nil {
			return fmt.Errorf("include %s: %v", path, err)
		}
	}
	return nil
}

func (r *initRunner) opLoop(st *InitStep, env map[string]string) error {
	items := EnumerateLoop(st.Loop, env)
	loprefix := strings.ToLower(strings.TrimSpace(st.Loop.From))
	isExplicit := strings.HasPrefix(loprefix, "list:") || strings.HasPrefix(loprefix, "scan:")
	isConfigLoad := strings.HasPrefix(loprefix, "files:") || strings.HasPrefix(loprefix, "dirs:")
	if !isExplicit && !isConfigLoad && !st.Loop.Alt && !r.ent.Allows(license.FeatureLoopUnlimited) && len(items) > 3 {
		label := func(it LoopItem) string {
			if strings.HasPrefix(strings.ToLower(st.Loop.From), "env-prefix:") && st.Loop.Key != "" {
				return loopPrefix(st.Loop) + "_" + it.Index + "_" + st.Loop.Key
			}
			return it.Index
		}
		var kept, dropped []string
		for _, it := range items[:3] {
			kept = append(kept, label(it))
		}
		for _, it := range items[3:] {
			dropped = append(dropped, label(it))
		}
		r.logf("warn", "Up to 3 items are applied per start without Supporter mode (%d configured). Applied: %s. Skipped: %s. This limit is removed in Supporter mode.", len(items), strings.Join(kept, ", "), strings.Join(dropped, ", "))
		items = items[:3]
	}
	for _, item := range items {
		ov := OverlayLoop(env, st.Loop.Item, item)
		itemFailed := false
		for _, b := range st.Body {
			if err := r.runBody(b, ov, item.Index); err != nil {
				if strings.ToLower(st.Fields["on-item-fail"]) == "skip" {
					r.logf("warn", "loop %s: skipping item %s after %s failed: %v", st.ID, item.Index, b.ID, err)
					itemFailed = true
					break
				}
				return err
			}
		}
		if itemFailed {
			continue
		}
		ns := strings.ToUpper(st.Loop.Item)
		for k, v := range ov {
			if k == ns || strings.HasPrefix(k, ns+".") || k == "ITEM" || strings.HasPrefix(k, "ITEM.") {
				continue
			}
			env[k] = v
		}
	}
	return nil
}

func loopPrefix(spec *LoopSpec) string {
	lower := strings.ToLower(spec.From)
	if strings.HasPrefix(lower, "env-prefix:") {
		return strings.TrimSuffix(strings.TrimSpace(spec.From[len("env-prefix:"):]), "_")
	}
	return "loop"
}

func levelRank(level string) int {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "trace":
		return 0
	case "debug":
		return 1
	case "info":
		return 2
	case "notice":
		return 3
	case "warn":
		return 4
	case "error":
		return 5
	}
	return 2
}

func (r *initRunner) threshold() int {
	if v, ok := lookupEnv(r.cur, "CONTAINER_LOG_LEVEL"); ok && strings.TrimSpace(v) != "" {
		return levelRank(v)
	}
	return levelRank("info")
}

func (r *initRunner) levelAllows(level string) bool {
	return levelRank(level) >= r.threshold()
}

func shortStageID(id string) string {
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

func normalizeOutputTag(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if !strings.HasPrefix(p, "[") {
		p = "[" + p
	}
	if !strings.HasSuffix(p, "]") {
		p += "]"
	}
	return p + " "
}

func (r *initRunner) outputTag(st *InitStep, env map[string]string) string {
	if st != nil {
		if raw, ok := st.Fields["prefix"]; ok {
			if p := normalizeOutputTag(expand(raw, env)); p != "" {
				return p
			}
		}
	}
	if r.file != nil {
		if p := normalizeOutputTag(expand(r.file.Prefix, r.cur)); p != "" {
			return p
		}
	}
	id := "container"
	if r.path != "" {
		if base := strings.TrimSuffix(filepath.Base(r.path), ".nfx"); base != "" {
			if s := shortStageID(base); s != "" {
				id = s
			}
		}
	}
	return "[" + id + "] "
}

func stampNow() string {
	return time.Now().Format("2006-01-02T15:04:05")
}

func (r *initRunner) logfTag(outTag, level, format string, args ...interface{}) {
	if !r.levelAllows(level) {
		return
	}
	if r.opts.Out == nil {
		return
	}
	tag := "[INFO]"
	color := "\033[32m"
	switch level {
	case "error":
		tag, color = "[ERROR]", "\033[31m"
	case "warn":
		tag, color = "[WARN]", "\033[33m"
	case "notice":
		tag, color = "[NOTICE]", "\033[33m"
	case "debug":
		tag, color = "[DEBUG]", "\033[35m"
	case "trace":
		tag, color = "[TRACE]", "\033[36m"
	}
	if os.Getenv("CONTAINER_COLORIZE_OUTPUT") != "FALSE" {
		tag = color + tag + "\033[0m"
	}
	fmt.Fprintf(r.opts.Out, "%s %s %s%s\n", stampNow(), tag, outTag, fmt.Sprintf(format, args...))
}

func (r *initRunner) logf(level, format string, args ...interface{}) {
	r.logfTag(r.outputTag(nil, r.cur), level, format, args...)
}

type lineWriter struct {
	w   io.Writer
	tag string
	buf []byte
}

type debugLines struct {
	r   *initRunner
	buf []byte
}

func (d *debugLines) Write(b []byte) (int, error) {
	d.buf = append(d.buf, b...)
	for {
		i := -1
		for j, c := range d.buf {
			if c == '\n' {
				i = j
				break
			}
		}
		if i < 0 {
			break
		}
		d.r.logf("debug", "%s", string(d.buf[:i]))
		d.buf = append([]byte{}, d.buf[i+1:]...)
	}
	return len(b), nil
}

func (d *debugLines) Flush() {
	if len(d.buf) > 0 {
		d.r.logf("debug", "%s", string(d.buf))
		d.buf = nil
	}
}

func (l *lineWriter) Write(b []byte) (int, error) {
	if l.w == nil {
		return len(b), nil
	}
	l.buf = append(l.buf, b...)
	for {
		i := -1
		for j, c := range l.buf {
			if c == '\n' {
				i = j
				break
			}
		}
		if i < 0 {
			break
		}
		line := append([]byte{}, l.buf[:i]...)
		l.buf = append([]byte{}, l.buf[i+1:]...)
		fmt.Fprintf(l.w, "%s %s%s\n", stampNow(), l.tag, line)
	}
	return len(b), nil
}

func (l *lineWriter) Flush() {
	if l.w == nil {
		l.buf = nil
		return
	}
	if len(l.buf) > 0 {
		fmt.Fprintf(l.w, "%s %s%s\n", stampNow(), l.tag, l.buf)
		l.buf = nil
	}
}

func (r *initRunner) stepLine(st *InitStep, format string, args ...interface{}) {
	if st.Has["quiet"] && isTrueWord(st.Fields["quiet"]) {
		return
	}
	if !r.levelAllows("trace") {
		return
	}
	r.logf("trace", "step %s: %s", st.ID, fmt.Sprintf(format, args...))
}

func (r *initRunner) announceKey(st *InitStep) { r.announceKeyEnv(st, r.cur) }

func (r *initRunner) announceKeyEnv(st *InitStep, env map[string]string) {
	if st.Has["announce"] {
		r.logf("info", "%s", expand(st.Fields["announce"], env))
	}
}

func (r *initRunner) infoKey(st *InitStep) { r.infoKeyEnv(st, r.cur) }

func (r *initRunner) infoKeyEnv(st *InitStep, env map[string]string) {
	if st.Has["info"] {
		r.logf("info", "%s", expand(st.Fields["info"], env))
	}
}

func (r *initRunner) warnKey(st *InitStep) { r.warnKeyEnv(st, r.cur) }

func (r *initRunner) warnKeyEnv(st *InitStep, env map[string]string) {
	if st.Has["warn"] {
		r.logf("warn", "%s", expand(st.Fields["warn"], env))
	}
}

func (r *initRunner) printPlan(ordered []*InitStep) {
	out := r.opts.Out
	if out == nil {
		return
	}
	fmt.Fprintf(out, "init %s: plan (%d steps)\n", displayInitName(r.file, ""), len(ordered))
	for _, st := range ordered {
		op := st.Op
		if op == "" {
			op = "?"
		}
		var extra []string
		for _, g := range st.Gates {
			op := "="
			if g.Neg {
				op = "!="
			}
			extra = append(extra, "if:"+g.Var+op+g.Value)
		}
		for _, fg := range st.Files {
			want := "missing"
			if fg.WantExists {
				want = "exists"
			}
			extra = append(extra, "if:file:"+fg.Path+"="+want)
		}
		for _, dep := range st.After {
			extra = append(extra, "after:"+dep)
		}
		if st.Loop != nil {
			extra = append(extra, "loop:"+st.Loop.From)
		}
		fmt.Fprintf(out, "  %-28s op=%-12s %s\n", st.ID, op, strings.Join(extra, " "))
		var bodies func(st *InitStep, depth int)
		bodies = func(st *InitStep, depth int) {
			for _, b := range st.Body {
				fmt.Fprintf(out, "  %s%-24s op=%s\n", strings.Repeat("  ", depth), b.ID, b.Op)
				bodies(b, depth+1)
			}
		}
		bodies(st, 1)
	}
}

func (r *initRunner) opStopBackground(st *InitStep, env map[string]string) error {
	target := strings.TrimSpace(expand(st.Fields["target"], env))
	if target != "" && target != "background" {
		return fmt.Errorf("stop: unsupported target %q (only background)", target)
	}
	timeout := 10 * time.Second
	if t := strings.TrimSpace(expand(st.Fields["timeout"], env)); t != "" {
		if d, err := time.ParseDuration(t); err == nil && d > 0 {
			timeout = d
		}
	}
	for _, pid := range r.bgPids {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	deadline := time.Now().Add(timeout)
	for _, pid := range r.bgPids {
		for time.Now().Before(deadline) {
			if !processAlive(pid) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if processAlive(pid) {
			r.logf("warn", "background process %d did not exit, killing", pid)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	r.bgPids = nil
	return nil
}

func processAlive(pid int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	fields := strings.Fields(string(data))
	return len(fields) < 3 || fields[2] != "Z"
}
