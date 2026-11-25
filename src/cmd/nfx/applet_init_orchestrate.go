// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nfrastack/nfx/internal/manifest"
	"github.com/nfrastack/nfx/internal/reaper"
)

const (
	legacyInitScript  = "/etc/cont-init.d/0-container"
	legacyServicesDir = "/etc/services.d"
	newServicesDir    = "/container/run/enabled"

	baseInitDirDefault = "/container/base/init/init.d"
	siteInitDirDefault = "/container/init/init.d"
	basePreDir         = "/container/base/init/pre"
	basePostDir        = "/container/base/init/post"
	sitePreDir         = "/container/init/pre"
	sitePostDir        = "/container/init/post"

	containerDefaultsDir = "/container/defaults"
	baseDefaultsDir      = "/container/base/defaults"
)

func autoServicesDir() string {
	if v := strings.TrimSpace(os.Getenv("NFX_SERVICES_DIR")); v != "" {
		return v
	}
	if st, err := os.Stat(newServicesDir); err == nil && st.IsDir() {
		return newServicesDir
	}
	return legacyServicesDir
}

func orchServicesDir() string {
	if v := strings.TrimSpace(os.Getenv("NFX_SERVICES_DIR")); v != "" {
		return v
	}
	if err := os.MkdirAll(newServicesDir, 0o755); err == nil {
		return newServicesDir
	}
	return legacyServicesDir
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func isExecFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0
}

func orchTrue(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "yes", "1", "on":
		return true
	}
	return false
}

func stageCmdName(base string) string {
	i := 0
	for i < len(base) && base[i] >= '0' && base[i] <= '9' {
		i++
	}
	if i > 0 && i < len(base) && base[i] == '-' {
		base = base[i+1:]
	}
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' {
			return '_'
		}
		return r
	}, base)
}

func hookCmd(kind, base string) string {
	up := "CONTAINER_INIT_" + kind + "_COMMAND_" + strings.ToUpper(stageCmdName(base))
	if v := os.Getenv(up); v != "" {
		return v
	}
	lo := "CONTAINER_INIT_" + kind + "_COMMAND_" + stageCmdName(base)
	return os.Getenv(lo)
}

func hookPresent(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

func envList(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

func cloneEnv(env map[string]string) map[string]string {
	out := make(map[string]string, len(env))
	for k, v := range env {
		out[k] = v
	}
	return out
}

func execStage(display, path string, env map[string]string) int {
	cmd := exec.Command(path)
	if env != nil {
		cmd.Env = envList(env)
	}
	cmd.Stdin = nil
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	start := time.Now()
	code := 0
	if err := reaper.Run(cmd); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			logErrorf("[container] %s: %v\n", display, err)
			code = 127
		}
	}
	logTracef("[container] [run-init]: stage=%s exit=%d elapsed=%s\n",
		display, code, time.Since(start).Truncate(time.Millisecond))
	return code
}

func execHookFile(display, path string, env map[string]string) int {
	fi, err := os.Stat(path)
	if err != nil {
		logErrorf("[container] %s: hook file not found: %s\n", display, path)
		return 127
	}
	if fi.IsDir() {
		logErrorf("[container] %s: hook is a directory: %s\n", display, path)
		return 127
	}
	fh, err := os.Open(path)
	if err != nil {
		logErrorf("[container] %s: cannot read hook %s: %v\n", display, path, err)
		return 127
	}
	head := make([]byte, 256)
	n, _ := fh.Read(head)
	fh.Close()
	if n < 2 || head[0] != '#' || head[1] != '!' {
		logErrorf("[container] %s: hook has no shebang line: %s\n", display, path)
		return 127
	}
	line := strings.TrimSpace(string(head[2:n]))
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	fields := strings.Fields(line)
	if len(fields) > 0 {
		bin := fields[0]
		args := fields[1:]
		if bin == "/usr/bin/env" || bin == "env" {
			if len(args) == 0 {
				logErrorf("[container] %s: hook has empty env shebang: %s\n", display, path)
				return 127
			}
			bin = args[0]
		}
		resolved := bin
		if !strings.Contains(bin, "/") {
			var lookErr error
			resolved, lookErr = exec.LookPath(bin)
			if lookErr != nil {
				logErrorf("[container] %s: hook interpreter not on PATH: %s: %s\n", display, bin, path)
				return 127
			}
		}
		if _, err := os.Stat(resolved); err != nil {
			logErrorf("[container] %s: hook interpreter missing: %s: %s\n", display, resolved, path)
			return 127
		}
	}
	if fi.Mode()&0o111 == 0 {
		logErrorf("[container] %s: hook is not executable: %s\n", display, path)
		return 127
	}
	return execStage(display, path, env)
}

type orchContext struct {
	baseDir, siteDir string
	out              io.Writer
	bootEnv          map[string]string
	explicit         map[string]bool
}

func rootCause(err error) error {
	for err != nil {
		if u, ok := err.(interface{ Unwrap() error }); ok {
			if n := u.Unwrap(); n != nil {
				err = n
				continue
			}
		}
		m := err.Error()
		if i := strings.LastIndex(m, "failed: "); i >= 0 {
			return fmt.Errorf("%s", strings.TrimSpace(m[i+8:]))
		}
		return err
	}
	return err
}

func (o *orchContext) runOneStage(display, fullpath string) bool {
	if strings.HasSuffix(fullpath, ".nfx") {
		if envKey := manifest.InitEnableEnv(fullpath); envKey != "" {
			if v, ok := o.bootEnv[envKey]; !ok || !isTrueWordEnv(v) {
				val := v
				if !ok {
					val = "(unset)"
				}
				writeDonotstart(display, envKey, val)
				logTracef("[container] skipping disabled manifest %s (%s not true)\n", display, envKey)
				return false
			}
		}
		if _, err := manifest.RunInitFile(fullpath,
			manifest.InitOptions{Env: cloneEnv(o.bootEnv), Out: o.out}); err != nil {
			logDebugf("[container] %s: %v\n", display, err)
			logErrorf("[container] %s: %v\n", display, rootCause(err))
			return true
		}
		return false
	}
	if code := execStage(display, fullpath, cloneEnv(o.bootEnv)); code != 0 {
		logErrorf("[container] %s exited %d\n", display, code)
		return true
	}
	return false
}

func (o *orchContext) runHooked(base, fullpath, preDir, postDir string) bool {
	failed := false
	if cmd := hookCmd("PRE", base); cmd != "" {
		logDebugf("[container] executing hook from CONTAINER_INIT_PRE_COMMAND for %s\n", base)
		if code := execHookFile(base+"-pre-command", cmd, cloneEnv(o.bootEnv)); code != 0 {
			logErrorf("[container] %s pre-command exited %d\n", base, code)
			failed = true
		}
	}
	if pre := filepath.Join(preDir, base); hookPresent(pre) {
		if code := execHookFile(base+"-pre", pre, cloneEnv(o.bootEnv)); code != 0 {
			logErrorf("[container] %s-pre exited %d\n", base, code)
			failed = true
		}
	}
	if o.runOneStage(base, fullpath) {
		failed = true
	}
	if post := filepath.Join(postDir, base); hookPresent(post) {
		if code := execHookFile(base+"-post", post, cloneEnv(o.bootEnv)); code != 0 {
			logErrorf("[container] %s-post exited %d\n", base, code)
			failed = true
		}
	}
	if cmd := hookCmd("POST", base); cmd != "" {
		logDebugf("[container] executing hook from CONTAINER_INIT_POST_COMMAND for %s\n", base)
		if code := execHookFile(base+"-post-command", cmd, cloneEnv(o.bootEnv)); code != 0 {
			logErrorf("[container] %s post-command exited %d\n", base, code)
			failed = true
		}
	}
	return failed
}

func stageFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if strings.HasSuffix(e.Name(), ".advanced") {
			continue
		}
		out = append(out, filepath.Join(dir, e.Name()))
	}
	sort.Strings(out)
	return out
}

type stageNode struct {
	name     string
	display  string
	path     string
	manifest bool
	mode     string
	after    []string
	preDir   string
	postDir  string
	base     bool
	shadow   []*stageNode
}

func normStageName(base string) string {
	return strings.TrimSuffix(strings.TrimSpace(base), ".nfx")
}

func (o *orchContext) collectStages() ([]*stageNode, error) {
	byName := map[string]*stageNode{}
	var order []*stageNode
	add := func(n *stageNode) {
		if prev, dup := byName[n.name]; dup {
			prev.shadow = append(prev.shadow, n)
			return
		}
		byName[n.name] = n
		order = append(order, n)
	}
	for _, dd := range []struct {
		dir       string
		pre, post string
		base      bool
	}{
		{o.baseDir, basePreDir, basePostDir, true},
		{o.siteDir, sitePreDir, sitePostDir, false},
	} {
		for _, fullpath := range stageFiles(dd.dir) {
			base := filepath.Base(fullpath)
			if base == "zzz-container" || strings.HasPrefix(base, "zzz-container.") {
				continue
			}
			if strings.HasSuffix(base, ".nfx") {
				data, err := os.ReadFile(fullpath)
				if err != nil {
					return nil, fmt.Errorf("[container] stage %s: %v", fullpath, err)
				}
				f, err := manifest.ParseInit(data)
				if err != nil {
					return nil, fmt.Errorf("[container] stage %s: %v", fullpath, err)
				}
				if err := manifest.ValidateInit(f); err != nil {
					return nil, fmt.Errorf("[container] stage %s: %v", fullpath, err)
				}
				if err := manifest.CheckFields(f); err != nil {
					return nil, fmt.Errorf("[container] stage %s: %v", fullpath, err)
				}
				mode := strings.ToLower(strings.TrimSpace(f.Run))
				if base == "00-container.nfx" && mode != "" && mode != "first" {
					return nil, fmt.Errorf("[container] stage %s: 00-container is always first (run must be first or unset)", fullpath)
				}
				if mode == "" {
					mode = "sequential"
					if dd.base {
						mode = "parallel"
					}
				}
				var after []string
				for _, d := range f.After {
					for _, part := range strings.FieldsFunc(d, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
						if part = normStageName(part); part != "" {
							after = append(after, part)
						}
					}
				}
				add(&stageNode{name: normStageName(base), display: base, path: fullpath, manifest: true, mode: mode, after: after, preDir: dd.pre, postDir: dd.post, base: dd.base})
				continue
			}
			if !isExecFile(fullpath) {
				continue
			}
			if _, err := os.Stat(fullpath + ".nfx"); err == nil {
				logDebugf("[container] manifest wins, skipping shell %s\n", fullpath)
				continue
			}
			add(&stageNode{name: base, display: base, path: fullpath, mode: map[bool]string{true: "parallel", false: "sequential"}[dd.base], preDir: dd.pre, postDir: dd.post, base: dd.base})
		}
	}
	return order, nil
}
func validateDeps(stages []*stageNode) error {
	byName := map[string][]*stageNode{}
	for _, s := range stages {
		byName[s.name] = append(byName[s.name], s)
		for _, sh := range s.shadow {
			byName[sh.name] = append(byName[sh.name], sh)
		}
	}
	for _, s := range stages {
		for _, d := range s.after {
			cands := byName[d]
			if len(cands) == 0 {
				return fmt.Errorf("[container] stage %s waits on unknown stage %q", s.display, d)
			}
			if len(cands) > 1 {
				return fmt.Errorf("[container] stage %s waits on ambiguous stage %q (present in both init dirs)", s.display, d)
			}
			if cands[0] == s {
				return fmt.Errorf("[container] stage %s waits on itself", s.display)
			}
		}
	}
	const (
		white = 0
		grey  = 1
		black = 2
	)
	color := map[*stageNode]int{}
	index := map[string]*stageNode{}
	for _, s := range stages {
		index[s.name] = s
	}
	var visit func(s *stageNode) error
	visit = func(s *stageNode) error {
		color[s] = grey
		for _, d := range s.after {
			t := index[d]
			switch color[t] {
			case grey:
				return fmt.Errorf("[container] dependency cycle involving %s and %s", s.display, t.display)
			case white:
				if err := visit(t); err != nil {
					return err
				}
			}
		}
		color[s] = black
		return nil
	}
	for _, s := range stages {
		if color[s] == white {
			if err := visit(s); err != nil {
				return err
			}
		}
	}
	return nil
}

func (o *orchContext) runStages(parallelOK bool) bool {
	stages, err := o.collectStages()
	if err != nil {
		logErrorf("[container] %v\n", err)
		return true
	}
	if err := validateDeps(stages); err != nil {
		logErrorf("[container] %v\n", err)
		return true
	}
	done := map[string]bool{}
	failed := false
	var mu sync.Mutex
	markDone := func(names []string, fail bool) {
		mu.Lock()
		defer mu.Unlock()
		for _, n := range names {
			done[n] = true
		}
		if fail {
			failed = true
		}
	}
	runOne := func(s *stageNode) bool {
		if s.manifest {
			return o.runOneStage(s.display, s.path)
		}
		return o.runHooked(s.display, s.path, s.preDir, s.postDir)
	}
	var first []*stageNode
	var rest []*stageNode
	for _, s := range stages {
		if s.name == "00-container" || s.mode == "first" {
			first = append(first, s)
		} else {
			rest = append(rest, s)
		}
	}
	sort.Slice(first, func(i, j int) bool { return first[i].display < first[j].display })
	for _, s := range first {
		markDone([]string{s.name}, runOne(s))
	}
	runWithShadows := func(s *stageNode) bool {
		fail := runOne(s)
		for _, sh := range s.shadow {
			if runOne(sh) {
				fail = true
			}
		}
		return fail
	}
	for _, s := range stages {
		if !s.base {
			continue
		}
		for _, d := range s.after {
			for _, t := range stages {
				if t.name == d && !t.base {
					logErrorf("[container] base stage %s cannot wait on site stage %s\n", s.display, d)
					return true
				}
			}
		}
	}
	var basePool, sitePool []*stageNode
	for _, s := range stages {
		if s.base {
			basePool = append(basePool, s)
		} else {
			sitePool = append(sitePool, s)
		}
	}
	runPool := func(pool []*stageNode) bool {
		poolFailed := false
		for {
			var pending []*stageNode
			for _, s := range pool {
				if !done[s.name] {
					pending = append(pending, s)
				}
			}
			if len(pending) == 0 {
				break
			}
			var ready []*stageNode
			for _, s := range pending {
				ok := true
				for _, d := range s.after {
					depBase := false
					for _, t := range stages {
						if t.name == d && t.base {
							depBase = true
							break
						}
					}
					if !depBase && !done[d] {
						ok = false
						break
					}
				}
				if ok {
					ready = append(ready, s)
				}
			}
			if len(ready) == 0 {
				logErrorf("[container] dependency deadlock among remaining stages\n")
				return true
			}
			sort.Slice(ready, func(i, j int) bool { return ready[i].display < ready[j].display })
			var par []*stageNode
			var firstSeq *stageNode
			for _, s := range ready {
				if parallelOK && s.mode == "parallel" {
					par = append(par, s)
				} else if firstSeq == nil {
					firstSeq = s
				}
			}
			var wg sync.WaitGroup
			for _, s := range par {
				wg.Add(1)
				go func(s *stageNode) {
					defer wg.Done()
					markDone([]string{s.name}, runWithShadows(s))
				}(s)
			}
			if firstSeq != nil {
				markDone([]string{firstSeq.name}, runWithShadows(firstSeq))
			}
			wg.Wait()
		}
		return poolFailed
	}
	if runPool(basePool) {
		failed = true
	}
	if runPool(sitePool) {
		failed = true
	}
	if failed {
		logErrorf("[container] initialization failed - incomplete stages listed below\n")
	}
	return failed
}

func (o *orchContext) stateGate() int {
	if orchTrue(os.Getenv("CONTAINER_SKIP_SANITY_CHECK")) {
		return 0
	}
	if orchTrue(os.Getenv("CONTAINER_ROOTLESS")) {
		if f, err := os.OpenFile(manifest.InitStateDir()+"/.w", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644); err != nil {
			return 0
		} else {
			f.Close()
			os.Remove(manifest.InitStateDir() + "/.w")
		}
	}
	norm := func(s string) string {
		return strings.TrimSuffix(strings.TrimSuffix(s, ".nfx"), "-init")
	}
	want := map[string]bool{}
	for _, dir := range []string{o.baseDir, o.siteDir} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			n := e.Name()
			if strings.HasSuffix(n, ".enc") {
				continue
			}
			if n == ".nfrastack" {
				continue
			}
			if n == "zzz-container" || strings.HasPrefix(n, "zzz-container.") {
				continue
			}
			want[norm(n)] = true
		}
	}
	have := map[string]bool{}
	entries, err := os.ReadDir(manifest.InitStateDir())
	if err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			n := e.Name()
			if strings.HasSuffix(n, ".enc") {
				continue
			}
			if n == ".nfrastack" {
				continue
			}
			have[norm(n)] = true
		}
	}
	var missing []string
	for w := range want {
		if !have[w] {
			missing = append(missing, w)
		}
	}
	sort.Strings(missing)
	if len(missing) == 0 {
		return 0
	}
	imageString := ""
	if image := os.Getenv("IMAGE_NAME"); image != "" {
		imageString = "Image: " + image
		flat := strings.ReplaceAll(image, "/", "_")
		for _, p := range []string{
			"/container/build/" + flat + "/CHANGELOG.md",
			"/container/build/docker-" + flat + "/CHANGELOG.md",
			"/container/build/nfrastack_docker-" + flat + "/CHANGELOG.md",
			"/usr/src/container/CHANGELOG.md",
		} {
			if data, err := os.ReadFile(p); err == nil {
				if line, _, _ := strings.Cut(string(data), "\n"); line != "" {
					if f := strings.Fields(line); len(f) >= 2 {
						imageString += " | Version " + f[1] + " Type 'image_changelog' for details"
					}
				}
				break
			}
		}
		if u := os.Getenv("IMAGE_REPO_URL"); u != "" {
			imageString += "\nRepository: " + u
		}
	}
	fmt.Fprintf(o.out, `
**********************************************************************************************************************
**********************************************************************************************************************
****                                                                                                              ****
****       ERROR - Initialization incomplete                                                                      ****
****             - The following stages did not finish - services halted                                          ****
****                                                                                                              ****
**********************************************************************************************************************
**********************************************************************************************************************

            %s

**********************************************************************************************************************
**********************************************************************************************************************

       Check the README for required environment variables and volumes.

       To report a bug, include full debug logs (CONTAINER_LOG_LEVEL=TRACE).

**********************************************************************************************************************
**********************************************************************************************************************

%s
Support: https://www.nfrastack.com
`, strings.Join(missing, "\n            "), imageString)
	return 1
}

func (o *orchContext) linkServices(liveDir string) {
	if err := os.MkdirAll(liveDir, 0o755); err != nil {
		logErrorf("[container] cannot create %s (unwritable) - supervised services unavailable\n", liveDir)
		return
	}
	for _, avail := range availableRoots() {
		entries, err := os.ReadDir(avail)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		sort.Strings(names)
		for _, n := range names {
			src := filepath.Join(avail, n)
			st, err := os.Stat(src)
			if err != nil || !st.IsDir() {
				continue
			}
			stateFile := filepath.Join(manifest.InitStateDir(), n)
			if _, err := os.Stat(stateFile); err != nil {
				if _, err := os.Stat(stateFile + ".nfx"); err == nil {
					stateFile += ".nfx"
				}
			}
			if data, err := os.ReadFile(stateFile); err == nil {
				if strings.Contains(string(data), "DONOTSTART") {
					reason := ""
					for _, line := range strings.Split(string(data), "\n") {
						if strings.Contains(line, "DONOTSTART") {
							reason = strings.TrimSpace(strings.Replace(line, "DONOTSTART", "", 1))
							reason = strings.TrimSpace(reason)
							break
						}
					}
					if reason != "" {
						reason = " [" + reason + "]"
					}
					logDebugf("[container] skipping '%s' service for startup routines%s\n", n, reason)
					continue
				}
				logDebugf("[container] getting ready to start '%s' service\n", n)
			} else {
				logDebugf("[container] no initialization script found - getting ready to start '%s' service\n", n)
			}
			dst := filepath.Join(liveDir, n)
			os.Remove(dst)
			if err := os.Symlink(src, dst); err != nil {
				logErrorf("[container] cannot enable service %s: %v\n", n, err)
			}
		}
	}
}

func bootLiftoff() {
	if err := os.MkdirAll(manifest.InitStateDir(), 0o755); err != nil {
		logWarnf("[container] [liftoff]: %v\n", err)
		return
	}
	if err := os.WriteFile(filepath.Join(manifest.InitStateDir(), "zzz-container"),
		[]byte("zzz-container initialized\n"), 0o644); err != nil {
		logWarnf("[container] [liftoff]: %v\n", err)
	}
}

func runOrchestrated(baseDir, siteDir, liveDir string, out io.Writer, explicit map[string]bool) int {
	o := &orchContext{baseDir: baseDir, siteDir: siteDir, out: out, explicit: explicit}

	for _, root := range []string{"/container/available", "/container/init.d", "/container/finish"} {
		for _, sub := range []string{"available", "post", "pre"} {
			base := filepath.Join(root, sub)
			if st, err := os.Stat(base); err != nil || !st.IsDir() {
				continue
			}
			filepath.Walk(base, func(p string, fi os.FileInfo, err error) error {
				if err != nil {
					return nil
				}
				if fi.IsDir() {
					os.Chmod(p, 0o755)
					return nil
				}
				if strings.HasSuffix(p, ".nfx") {
					os.Chmod(p, fi.Mode()&^0o111)
				}
				return nil
			})
		}
	}

	if _, err := os.Stat(filepath.Join(manifest.StateDir(), "startup")); err == nil {
		trimRecord := filepath.Join(manifest.StateDir(), "nfx", "trim")
		if _, err := os.Stat(trimRecord); err == nil {
			logNoticef("[container] restarted container with trimmed filesystem - resuming initialized state\n")
		} else {
			admin := strings.TrimSpace(os.Getenv("NFX_ADMIN_BINARY"))
			if admin == "" {
				admin = "/usr/local/bin/nfx-admin"
			}
			if _, err := os.Stat(admin); err != nil {
				logWarnf("[container] admin helper %s is missing - a restart may not re-run init stages; recreate the container instead of restarting it\n", admin)
			}
			logNoticef("[container] detected container that has been restarted - cleaning '/container/state' files\n")
			os.Rename(filepath.Join(manifest.StateDir(), "startup"), "/tmp/startup")
			initStateDir := manifest.InitStateDir()
			initPreserve := "/tmp/nfx-init-state"
			os.RemoveAll(initPreserve)
			if _, err := os.Stat(initStateDir); err == nil {
				if err := os.Rename(initStateDir, initPreserve); err != nil {
					logWarnf("[container] could not preserve service init state %s: %v\n", initStateDir, err)
				}
			}
			if entries, err := os.ReadDir(manifest.StateDir()); err == nil {
				for _, e := range entries {
					os.RemoveAll(filepath.Join(manifest.StateDir(), e.Name()))
				}
			}
			if entries, err := os.ReadDir(liveDir); err == nil {
				for _, e := range entries {
					os.RemoveAll(filepath.Join(liveDir, e.Name()))
				}
			}
			if liveDir != legacyServicesDir {
				if entries, err := os.ReadDir(legacyServicesDir); err == nil {
					for _, e := range entries {
						os.RemoveAll(filepath.Join(legacyServicesDir, e.Name()))
					}
				}
			}
			os.Rename("/tmp/startup", filepath.Join(manifest.StateDir(), "startup"))
			if _, err := os.Stat(initPreserve); err == nil {
				if err := os.MkdirAll(filepath.Dir(initStateDir), 0o755); err == nil {
					if err := os.Rename(initPreserve, initStateDir); err != nil {
						logWarnf("[container] could not restore service init state %s: %v\n", initStateDir, err)
						os.RemoveAll(initPreserve)
				}
				}
			}
		}
		now := time.Now()
		line := fmt.Sprintf("%d %s\n", now.Unix(), now.Format("2006-01-02 15:04:05 MST"))
		fh, err := os.OpenFile(filepath.Join(manifest.StateDir(), "restart"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
		if err == nil {
			fh.WriteString(line)
			fh.Close()
		}
	} else {
		os.MkdirAll(manifest.StateDir(), 0o755)
		now := time.Now()
		line := fmt.Sprintf("%d %s\n", now.Unix(), now.Format("2006-01-02 15:04:05 MST"))
		fh, err := os.OpenFile(filepath.Join(manifest.StateDir(), "startup"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
		if err == nil {
			fh.WriteString(line)
			fh.Close()
		}
	}
	os.MkdirAll(manifest.InitStateDir(), 0o755)
	os.MkdirAll(filepath.Join(manifest.StateDir(), "run"), 0o755)

	if os.Geteuid() == 0 {
		if p := strings.TrimSpace(os.Getenv("CONTAINER_LOG_FILE_PATH")); p != "" {
			os.MkdirAll(p, 0o755)
		}
	}

	o.bootEnv = map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			o.bootEnv[k] = v
		}
	}

	if cmd := strings.TrimSpace(os.Getenv("CONTAINER_INIT_PRE_COMMAND")); cmd != "" {
		logDebugf("[container] executing pre init hook\n")
		execHookFile("pre-command", cmd, cloneEnv(o.bootEnv))
	}

	o.bootstrap()
	parallel := orchTrue(os.Getenv("CONTAINER_INIT_PARALLEL"))
	o.runStages(parallel)

	if code := o.stateGate(); code != 0 {
		return code
	}

	o.hardenRuntime()

	o.linkServices(liveDir)

	if cmd := strings.TrimSpace(os.Getenv("CONTAINER_INIT_POST_COMMAND")); cmd != "" {
		logDebugf("[container] executing post init hook\n")
		execHookFile("post-command", cmd, cloneEnv(o.bootEnv))
	}

	bootLiftoff()
	return 0
}

func hardenPaths(env map[string]string) []string {
	if !isTrueWordEnv(env["CONTAINER_ENABLE_HARDEN"]) {
		return nil
	}
	var out []string
	if !strings.EqualFold(strings.TrimSpace(env["CONTAINER_HARDEN_ADMIN"]), "false") {
		out = append(out, adminBinaryPath(env))
	}
	if v := strings.TrimSpace(env["CONTAINER_HARDEN_PATHS"]); v != "" {
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	if isTrueWordEnv(env["CONTAINER_HARDEN_SHELLS"]) {
		out = append(out, "/bin/sh", "/bin/bash", "/bin/ash", "/bin/dash", "/usr/bin/sh", "/usr/bin/bash")
	}
	return out
}

func adminBinaryPath(env map[string]string) string {
	if p := strings.TrimSpace(env["NFX_ADMIN_BINARY"]); p != "" {
		return p
	}
	return "/usr/local/bin/nfx-admin"
}

func (o *orchContext) hardenRuntime() {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	paths := hardenPaths(env)
	if len(paths) == 0 {
		return
	}
	removed := 0
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			logWarnf("[container] harden %s: %v\n", p, err)
			continue
		}
		logDebugf("[container] hardened: removed %s\n", p)
		removed++
	}
	if removed == 0 {
		return
	}
	dir := filepath.Join(manifest.StateDir(), "nfx")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	line := fmt.Sprintf("%d %s\n", time.Now().Unix(), strings.Join(paths, " "))
	if err := os.WriteFile(filepath.Join(dir, "harden"), []byte(line), 0o644); err != nil {
		logWarnf("[container] harden record: %v\n", err)
	}
}

func isTrueWordEnv(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "yes", "1", "on":
		return true
	}
	return false
}

func writeDonotstart(display, envKey, envVal string) {
	name := filepath.Base(display)
	if name == "" || name == "." || name == "/" {
		return
	}
	if err := os.MkdirAll(manifest.InitStateDir(), 0o755); err != nil {
		return
	}
	reason := "DONOTSTART"
	if envKey != "" {
		reason += " " + envKey + "=" + envVal
	}
	sib := strings.TrimSuffix(name, ".nfx")
	for _, n := range []string{name, sib} {
		if n == "" {
			continue
		}
		p := filepath.Join(manifest.InitStateDir(), n)
		if fh, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644); err == nil {
			fmt.Fprintln(fh, reason)
			fh.Close()
		}
	}
}
