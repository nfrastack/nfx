// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// nfra 00-container bootstrap
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/nfrastack/nfx/internal/decrypt"
	"github.com/nfrastack/nfx/internal/license"
	"github.com/nfrastack/nfx/internal/manifest"
)

func licenseGate() bool {
	ent, warns := license.LoadEntitlements()
	for _, w := range warns {
		logWarnf("[container] [license]: %s\n", w)
	}
	return ent.Advanced
}

func bootEnvVal(env map[string]string, k string) string {
	if env != nil {
		if v, ok := env[k]; ok {
			return v
		}
	}
	return os.Getenv(k)
}

func (o *orchContext) bootstrap() {
	o.bootstrapBuildEnv()
	o.bootstrapBanner()
	o.bootstrapLog()
	if orchTrue(bootEnvVal(o.bootEnv, "CONTAINER_ENABLE_PERMISSIONS")) &&
		os.Geteuid() == 0 {
		o.bootstrapUsers()
	} else if orchTrue(bootEnvVal(o.bootEnv, "CONTAINER_ENABLE_PERMISSIONS")) {
		logNoticef("[container] rootless mode: skipping user and group management\n")
	}
	o.bootstrapDecrypt(license.ProductFromEnv())
	if os.Geteuid() != 0 {
		logNoticef("[container] rootless mode: skipping timezone setup\n")
	} else {
		runTimezone(nil)
	}
	o.bootstrapHosts()
	o.bootstrapLiftoff()
}

var nfrastackLogo = []string{
	"             .o88o.                                 .                       oooo",
	"             888 `\"                               .o8                       `888",
	"ooo. .oo.   o888oo  oooo d8b  .oooo.    .oooo.o .o888oo  .oooo.    .ooooo.   888  oooo",
	"`888P\"Y88b   888    `888\"\"8P `P  )88b  d88(  \"8   888   `P  )88b  d88' `\"Y8  888 .8P'",
	" 888   888   888     888      .oP\"888  `\"Y88b.    888    .oP\"888  888        888888.",
	" 888   888   888     888     d8(  888  o.  )88b   888 . d8(  888  888   .o8  888 `88b.",
	"o888o o888o o888o   d888b    `Y888\"\"8o 8\"\"888P'   \"888\" `Y888\"\"8o `Y8bod8P' o888o o888o",
	"",
}

func (o *orchContext) bootstrapBanner() {
	fmt.Println()
	for _, l := range nfrastackLogo {
		fmt.Println(l)
	}
	if image := strings.TrimSpace(bootEnvVal(o.bootEnv, "IMAGE_NAME")); image != "" {
		line := "Image:  " + image
		if v := bootImageVersion(image, bootEnvVal(o.bootEnv, "IMAGE_REPO_URL")); v != "" {
			line += " | Version  " + v
			if sha := bootImageGitSHA(image, bootEnvVal(o.bootEnv, "IMAGE_REPO_URL")); sha != "" {
				line += " (" + sha + ")"
			}
			line += " Type 'image_changelog' for details"
		}
		fmt.Println(line)
		fmt.Println(bootstrapModeRow())
		if u := strings.TrimSpace(bootEnvVal(o.bootEnv, "IMAGE_REPO_URL")); u != "" {
			fmt.Println("Repository/Documentation: " + u)
		}
		fmt.Println("License: " + imageLicense(image))
		fmt.Println()
		fmt.Println("For support, development, updates, and feature request fulfillment, fund my work.")
		fmt.Println()
	}
}

func imageLicense(image string) string {
	dir := strings.ReplaceAll(strings.TrimPrefix(image, "nfrastack/"), "/", "_")
	raw, err := os.ReadFile("/container/build/" + dir + "/LICENSE")
	if err != nil {
		return "MIT - 2026 © Nfrastack | More info: https://www.nfrastack.com"
	}
	head := string(raw)
	if len(head) > 2000 {
		head = head[:2000]
	}
	up := strings.ToUpper(head)
	name := "Custom"
	switch {
	case strings.Contains(up, "MIT LICENSE") || strings.Contains(up, "PERMISSION IS HEREBY GRANTED"):
		name = "MIT"
	case strings.Contains(up, "APACHE LICENSE") && strings.Contains(up, "VERSION 2.0"):
		name = "Apache-2.0"
	case strings.Contains(up, "GNU GENERAL PUBLIC LICENSE") && strings.Contains(up, "VERSION 3"):
		name = "GPL-3.0"
	case strings.Contains(up, "GNU GENERAL PUBLIC LICENSE") && strings.Contains(up, "VERSION 2"):
		name = "GPL-2.0"
	case strings.Contains(up, "GNU LESSER GENERAL PUBLIC LICENSE"):
		name = "LGPL"
	case strings.Contains(up, "MOZILLA PUBLIC LICENSE"):
		name = "MPL-2.0"
	case strings.Contains(up, "BSD 3-CLAUSE") || strings.Contains(up, "BSD-3-CLAUSE"):
		name = "BSD-3-Clause"
	case strings.Contains(up, "BSD 2-CLAUSE") || strings.Contains(up, "BSD-2-CLAUSE"):
		name = "BSD-2-Clause"
	}
	copy := ""
	for _, ln := range strings.Split(head, "\n") {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(strings.ToUpper(t), "COPYRIGHT") {
			copy = " " + t
			break
		}
	}
	return name + copy + " | More info: https://www.nfrastack.com"
}

func bootstrapModeRow() string {
	mode := "rootful"
	if os.Geteuid() != 0 {
		mode = fmt.Sprintf("rootless (uid %d, degraded mode)", os.Geteuid())
	}
	variant := "standard"
	for _, marker := range []string{"/etc/nfx-hardened", "/container/build/hardened"} {
		if _, err := os.Stat(marker); err == nil {
			variant = "hardened"
			break
		}
	}
	supporter := "no"
	if _, err := os.Stat(decryptedState()); err == nil {
		supporter = "yes"
		if p := license.ProductFromEnv(); p != "" {
			supporter += " (" + p + ")"
		}
	}
	return "Mode: " + mode + "         Variant: " + variant + "             Supporter: " + supporter
}

func findChangelog(image, repoURL string) string {
	flat := strings.ReplaceAll(image, "/", "_")
	cands := []string{
		"/container/build/" + flat + "/CHANGELOG.md",
		"/container/build/docker-" + flat + "/CHANGELOG.md",
		"/container/build/nfrastack_docker-" + flat + "/CHANGELOG.md",
		"/usr/src/container/CHANGELOG.md",
	}
	if u := strings.TrimSuffix(strings.TrimSpace(repoURL), "/"); u != "" {
		if sub := strings.TrimPrefix(u, "https://github.com/"); sub != u {
			cands = append(cands, "/container/build/"+strings.ReplaceAll(sub, "/", "_")+"/CHANGELOG.md")
		}
	}
	for _, pp := range cands {
		if _, err := os.Stat(pp); err == nil {
			return pp
		}
	}
	return ""
}

func bootImageGitSHA(image, repoURL string) string {
	flat := strings.ReplaceAll(image, "/", "_")
	dirs := []string{
		"/container/build/" + flat,
		"/container/build/docker-" + flat,
		"/container/build/nfrastack_docker-" + flat,
	}
	if u := strings.TrimSuffix(strings.TrimSpace(repoURL), "/"); u != "" {
		if sub := strings.TrimPrefix(u, "https://github.com/"); sub != u {
			dirs = append(dirs, "/container/build/"+strings.ReplaceAll(sub, "/", "_"))
		}
	}
	for _, d := range dirs {
		data, err := os.ReadFile(filepath.Join(d, "build.log"))
		if err != nil {
			continue
		}
		sha := ""
		for _, ln := range strings.Split(string(data), "\n") {
			if i := strings.Index(ln, "| GIT: "); i >= 0 {
				sha = strings.TrimSpace(ln[i+len("| GIT: "):])
			}
		}
		if sha != "" {
			if len(sha) > 7 {
				sha = sha[:7]
			}
			return sha
		}
	}
	return ""
}

func bootImageVersion(image, repoURL string) string {
	if pp := findChangelog(image, repoURL); pp != "" {
		if data, err := os.ReadFile(pp); err == nil {
			if line, _, _ := strings.Cut(string(data), "\n"); line != "" {
				if f := strings.Fields(line); len(f) >= 2 {
					return f[1]
				}
			}
		}
	}
	return ""
}

func (o *orchContext) bootstrapNotice() {
}

var consoleStdout, consoleStderr *os.File

func mirrorConsoleToFile() {
	dir := strings.TrimSpace(os.Getenv("CONTAINER_LOG_FILE_PATH"))
	if dir == "" {
		dir = manifest.LogDir() + "/container"
	}
	name := strings.TrimSpace(os.Getenv("CONTAINER_LOG_FILE_NAME"))
	if name == "" {
		name = "container.log"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	fh, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	var mu sync.Mutex
	safe := writerFunc(func(b []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return fh.Write(b)
	})
	realOut, realErr := os.Stdout, os.Stderr
	consoleStdout, consoleStderr = realOut, realErr
	tee := func(dst **os.File, real *os.File) {
		r, w, err := os.Pipe()
		if err != nil {
			return
		}
		*dst = w
		go func() {
			io.Copy(io.MultiWriter(real, safe), r)
		}()
	}
	tee(&os.Stdout, realOut)
	tee(&os.Stderr, realErr)
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

func (o *orchContext) bootstrapLog() {
	dir := strings.TrimSpace(bootEnvVal(o.bootEnv, "CONTAINER_LOG_FILE_PATH"))
	name := bootEnvVal(o.bootEnv, "CONTAINER_LOG_FILE_NAME")
	if dir == "" {
		return
	}
	os.MkdirAll(dir, 0o755)
	fh, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		if os.Geteuid() != 0 {
			logNoticef("[container] rootless mode: file logging disabled (%s unwritable)\n", dir)
		} else {
			logWarnf("[container] cannot open log file: %v\n", err)
		}
		return
	}
	line := "** Container Name: " + bootEnvVal(o.bootEnv, "CONTAINER_NAME") +
		" - Commencing Logging - Image: " + bootEnvVal(o.bootEnv, "IMAGE_NAME") + "\n"
	fh.WriteString(line)
	fh.Close()
}

func envPairs(env map[string]string, prefix string) [][2]string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out [][2]string
	loprefix := strings.ToLower(prefix)
	for _, k := range keys {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		rest := strings.TrimPrefix(strings.ToLower(k+"="+env[k]), loprefix)
		name, val, _ := strings.Cut(rest, "=")
		out = append(out, [2]string{name, val})
	}
	return out
}

func dashFallback(name string) string {
	if i := strings.IndexByte(name, '_'); i >= 0 {
		return name[:i] + "-" + name[i+1:]
	}
	return name
}

func (o *orchContext) bootstrapBuildEnv() {
	for k, v := range applyBuildEnv("/container/build", o.explicit) {
		if o.bootEnv == nil {
			o.bootEnv = map[string]string{}
		}
		o.bootEnv[k] = v
	}
}

func preloadBuildEnv(explicit map[string]bool) {
	if explicit == nil {
		explicit = map[string]bool{}
	}
	applyBuildEnv("/container/build", explicit)
}

func buildEnvOrder(root string) []string {
	var out []string
	seen := map[string]bool{}
	if raw, err := os.ReadFile(filepath.Join(root, "build.log")); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			parts := strings.Split(line, "|")
			if len(parts) < 2 {
				continue
			}
			if f := strings.Fields(strings.TrimSpace(parts[1])); len(f) >= 3 && f[0] == "IMAGE:" {
				flat := strings.ReplaceAll(f[1], "/", "_")
				if !seen[flat] {
					seen[flat] = true
					out = append(out, flat)
				}
			}
		}
	}
	if img := strings.TrimSpace(os.Getenv("IMAGE_NAME")); img != "" {
		flat := strings.ReplaceAll(img, "/", "_")
		if !seen[flat] {
			out = append(out, flat)
		}
	}
	return out
}

func unquoteBuildVal(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		inner := v[1 : len(v)-1]
		return strings.ReplaceAll(inner, "'\\''", "'")
	}
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		return v[1 : len(v)-1]
	}
	return v
}

func applyBuildEnv(root string, protected map[string]bool) map[string]string {
	set := map[string]bool{}
	applied := map[string]string{}
	for _, flat := range buildEnvOrder(root) {
		dir := filepath.Join(root, flat, "env")
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		var files, subdirs []string
		for _, e := range entries {
			if e.IsDir() {
				subdirs = append(subdirs, e.Name())
			} else {
				files = append(files, e.Name())
			}
		}
		sort.Strings(files)
		sort.Strings(subdirs)
		applyEnvFiles(root, protected, dir, files, set, applied)
		for _, sd := range subdirs {
			sub := filepath.Join(dir, sd)
			ents, err := os.ReadDir(sub)
			if err != nil {
				continue
			}
			var sfiles []string
			for _, e := range ents {
				if !e.IsDir() {
					sfiles = append(sfiles, e.Name())
				}
			}
			sort.Strings(sfiles)
			applyEnvFiles(root, protected, sub, sfiles, set, applied)
		}
	}
	return applied
}

func applyEnvFiles(root string, protected map[string]bool, dir string, files []string, set map[string]bool, applied map[string]string) {
	for _, fn := range files {
		raw, err := os.ReadFile(filepath.Join(dir, fn))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = manifest.StripInlineComment(strings.TrimSpace(line))
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			i := strings.IndexByte(line, '=')
			if i < 0 {
				continue
			}
			name := strings.TrimSpace(line[:i])
			if name == "" || strings.Contains(name, "/") || protected[name] {
				continue
			}
			val := unquoteBuildVal(line[i+1:])
			os.Setenv(name, val)
			set[name] = true
			applied[name] = val
		}
	}
}

func (o *orchContext) bootstrapUsers() {
	for _, nv := range envPairs(o.bootEnv, "CONTAINER_USER_") {
		uname, uidStr := nv[0], strings.TrimSpace(nv[1])
		if !lookupUser(uname) {
			uname = dashFallback(uname)
		}
		if !lookupUser(uname) {
			logDebugf("[container] user %q does not exist - skipping uid remap\n", nv[0])
			continue
		}
		uid, err := strconv.Atoi(uidStr)
		if err != nil {
			logErrorf("[container] bad uid for user %q: %q\n", uname, nv[1])
			continue
		}
		logTracef("[container] ensuring user %q has uid %d\n", uname, uid)
		if err := remapUser(uname, uid, -1); err != nil {
			logErrorf("[container] [user]: %v\n", err)
		}
	}
	groups := mustReadGroup()
	for _, nv := range envPairs(o.bootEnv, "CONTAINER_GROUP_") {
		if strings.Contains(nv[0], "add_") {
			continue
		}
		gname, gidStr := nv[0], strings.TrimSpace(nv[1])
		if _, ok := groups[gname]; !ok {
			gname = dashFallback(gname)
		}
		if _, ok := groups[gname]; !ok {
			logDebugf("[container] group %q does not exist - skipping gid remap\n", nv[0])
			continue
		}
		logTracef("[container] ensuring group %q has gid %s\n", gname, gidStr)
		runUserGroup([]string{"--gid", gidStr, gname})
	}
	groups = mustReadGroup()
	for _, nv := range envPairs(o.bootEnv, "CONTAINER_GROUP_ADD_") {
		gname := nv[0]
		if _, ok := groups[gname]; !ok {
			gname = dashFallback(gname)
		}
		if _, ok := groups[gname]; !ok {
			continue
		}
		for _, u := range strings.Split(nv[1], ",") {
			user := strings.TrimSpace(u)
			if user == "" {
				continue
			}
			if !lookupUser(user) {
				logDebugf("[container] user %q does not exist - skipping\n", user)
				continue
			}
			logTracef("[container] adding user %q to %q\n", user, gname)
			runUserEnsure([]string{"--groups", gname, user})
		}
	}
	groups = mustReadGroup()
	for _, nv := range envPairs(o.bootEnv, "CONTAINER_GROUP_DEL_") {
		gname := nv[0]
		if _, ok := groups[gname]; !ok {
			gname = dashFallback(gname)
		}
		if _, ok := groups[gname]; !ok {
			continue
		}
		for _, u := range strings.Split(nv[1], ",") {
			user := strings.TrimSpace(u)
			if user == "" {
				continue
			}
			logTracef("[container] deleting user %q from %q\n", user, gname)
			runUserUngroup([]string{user, gname})
		}
	}
}

var ageFileDirs = []string{
	"/container/base/defaults",
	"/container/defaults",
	"/container/base/functions",
	"/container/functions",
}

func decryptedState() string {
	return filepath.Join(manifest.InitStateDir(), "decrypted")
}

func (o *orchContext) bootstrapDecrypt(product string) {
	const keyName = "NFRSTACK_ADVANCED_KEY"
	var ages, encs []string
	for _, dir := range ageFileDirs {
		filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
			if err != nil || fi.IsDir() {
				return nil
			}
			if strings.HasSuffix(p, ".age") {
				ages = append(ages, p)
			} else if strings.Contains(filepath.Base(p), ".enc") {
				encs = append(encs, p)
			}
			return nil
		})
	}
	licensed := licenseGate()
	os.Remove(decryptedState())
	if len(ages)+len(encs) == 0 {
		os.MkdirAll(manifest.InitStateDir(), 0o755)
		if licensed {
			os.WriteFile(decryptedState(), []byte{}, 0o644)
		}
	}
	for _, e := range encs {
		logErrorf("[container] advanced %s format not supported\n", filepath.Base(e))
	}
	if strings.TrimSpace(product) != "" {
		logTracef("[container] product scope: %s\n", product)
	}
	if len(ages) == 0 {
		o.bootstrapNotice()
		return
	}
	identity := bootEnvVal(o.bootEnv, keyName)
	if f := bootEnvVal(o.bootEnv, keyName+"_FILE"); f != "" {
		raw, err := os.ReadFile(f)
		if err != nil {
			logErrorf("[container] [transform_var (file)] %s_FILE set, however file %q doesn't exist\n", keyName, f)
			identity = ""
		} else {
			identity = strings.TrimRight(string(raw), "\n")
		}
	}
	if _, ok := o.bootEnv[keyName]; !ok {
		if os.Getenv(keyName) == "" && identity == "" {
			for _, a := range ages {
				logTracef("[container] advanced %s functionality not enabled\n", strippedStage(a))
			}
			o.bootstrapNotice()
			return
		}
	}
	os.Setenv(keyName, identity)
	o.bootEnv[keyName] = identity
	backend := strings.ToLower(strings.TrimSpace(bootEnvVal(o.bootEnv, "CONTAINER_DECRYPT_BACKEND")))
	useAge := backend != "" && backend != "nfx"
	if useAge {
		if _, err := exec.LookPath("age"); err != nil {
			logErrorf("[container] cannot decrypt advanced files, missing age binary\n")
			o.bootstrapNotice()
			return
		}
	}
	if !licensed {
		logErrorf("[container] license error: contact www.nfrastack.com for assistance\n")
		o.bootstrapNotice()
		return
	}
	ids, err := decrypt.ParseIdentities([]byte(identity))
	if err != nil {
		for _, a := range ages {
			logErrorf("[container] problem decoding key for advanced %s\n", strippedStage(a))
		}
		o.bootstrapNotice()
		return
	}
	for _, a := range ages {
		kind := "default"
		if strings.Contains(a, "functions") {
			kind = "function"
		}
		st, err := os.Stat(a)
		if err != nil {
			continue
		}
		mtime := st.ModTime()
		out := strings.TrimSuffix(a, ".age")
		var decErr error
		if useAge {
			decErr = decryptAgeFile(a, out, identity)
		} else {
			decErr = decrypt.DecryptFile(a, out, 0o755, ids)
		}
		if decErr != nil {
			logErrorf("[container] problem decoding key for advanced %s %s functionality\n", kind, strippedStage(a))
			os.Remove(out)
			continue
		}
		os.Chmod(out, 0o755)
		os.Chtimes(out, mtime, mtime)
		logTracef("[container] advanced %s %s functionality enabled\n", kind, strippedStage(a))
		os.Remove(a)
		os.MkdirAll(manifest.InitStateDir(), 0o755)
		os.WriteFile(decryptedState(), []byte{}, 0o644)
	}
	o.bootstrapNotice()
}

func strippedStage(p string) string {
	base := strings.TrimSuffix(filepath.Base(p), ".age")
	base = strings.TrimLeft(base, "0123456789")
	base = strings.TrimLeft(base, "-_. ")
	return base
}

func decryptAgeFile(in, out, identity string) error {
	dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(identity))
	if err != nil {
		return err
	}
	zr, err := gzip.NewReader(bytes.NewReader(dec))
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(zr)
	zr.Close()
	if err != nil {
		return err
	}
	ids, err := decrypt.ParseIdentities(raw)
	if err != nil {
		return err
	}
	return decrypt.DecryptFile(in, out, 0o755, ids)
}

var ipv4Re = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$`)

func (o *orchContext) bootstrapHosts() {
	keyRe := regexp.MustCompile(`^CONTAINER_HOST_OVERRIDE_[0-9].`)
	var keys []string
	for k := range o.bootEnv {
		if keyRe.MatchString(k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		fields := strings.Fields(o.bootEnv[k])
		if len(fields) < 2 {
			continue
		}
		ip := fields[0]
		if !ipv4Re.MatchString(ip) {
			addr, err := net.ResolveIPAddr("ip4", ip)
			if err != nil {
				logErrorf("[container] host_override %s: cannot resolve %q: %v\n", k, ip, err)
				continue
			}
			ip = addr.IP.String()
		}
		line := ip + " " + strings.Join(fields[1:], " ") + " # Added automatically by " + k + " \n"
		fh, err := os.OpenFile(sysPath("/etc/hosts"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
		if err != nil {
			logErrorf("[container] host_override %s: %v\n", k, err)
			continue
		}
		fh.WriteString(line)
		fh.Close()
	}
}

func (o *orchContext) bootstrapLiftoff() {
	os.MkdirAll(manifest.InitStateDir(), 0o755)
	os.WriteFile(filepath.Join(manifest.InitStateDir(), "00-container"), []byte("00-container initialized\n"), 0o644)
}
