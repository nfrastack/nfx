// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// distro package manager overlay

//go:build !nfx_runtime

package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

func init() {
	register("package", "system packages: install, remove, repo, update, cleanup", "", runPackage)
}

func packageManager() (string, []string, error) {
	if _, err := os.Stat("/etc/alpine-release"); err == nil {
		return "apk", nil, nil
	}
	if _, err := os.Stat("/etc/debian_version"); err == nil {
		return "apt-get", nil, nil
	}
	return "", nil, fmt.Errorf("unsupported distro")
}

var packageVarRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

func expandPackageVars(mgr string, args []string) []string {
	suffix := "DEBIAN"
	if mgr == "apk" {
		suffix = "ALPINE"
	}
	var out []string
	for _, a := range args {
		if !packageVarRe.MatchString(a) {
			out = append(out, a)
			continue
		}
		if v, ok := os.LookupEnv(a + "_" + suffix); ok {
			out = append(out, strings.Fields(v)...)
			continue
		}
		if v, ok := os.LookupEnv(a); ok {
			out = append(out, strings.Fields(v)...)
			continue
		}
		out = append(out, a)
	}
	return out
}

func readKeepList(path string) map[string]bool {
	kept := map[string]bool{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return kept
	}
	for _, l := range strings.Split(string(raw), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			kept[l] = true
		}
	}
	return kept
}

func isToolchainSymlink(link, prefix string) bool {
	target, err := os.Readlink(link)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(link), target)
	}
	return target == prefix || strings.HasPrefix(target, prefix+"/")
}

func removeToolchainSymlinks(binDir string, prefixes ...string) {
	entries, err := os.ReadDir(binDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		link := filepath.Join(binDir, e.Name())
		for _, prefix := range prefixes {
			if isToolchainSymlink(link, prefix) {
				if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
					fmt.Fprintf(os.Stderr, "package cleanup: could not remove symlink %s: %v\n", link, err)
				}
				break
			}
		}
	}
}

func removeAllQuiet(paths ...string) {
	for _, p := range paths {
		os.RemoveAll(p)
	}
}

func stripCargoEnvSources(paths ...string) {
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		lines := strings.Split(string(raw), "\n")
		kept := make([]string, 0, len(lines))
		changed := false
		for _, l := range lines {
			t := strings.TrimSpace(l)
			if strings.Contains(t, ".cargo/env") &&
				(strings.HasPrefix(t, ". ") || strings.HasPrefix(t, ".\t") ||
					strings.HasPrefix(t, "source ") || strings.HasPrefix(t, "source\t")) {
				changed = true
				continue
			}
			kept = append(kept, l)
		}
		if !changed {
			continue
		}
		out := strings.Join(kept, "\n")
		if st, err := os.Stat(p); err == nil {
			_ = os.WriteFile(p, []byte(out), st.Mode().Perm())
		}
	}
}

func wipeBuildSources() {
	entries, err := os.ReadDir("/usr/src")
	if err != nil {
		return
	}
	for _, e := range entries {
		os.RemoveAll(filepath.Join("/usr/src", e.Name()))
	}
}

func pruneBuildtimeToolchains() {
	img := strings.ReplaceAll(strings.TrimSpace(os.Getenv("IMAGE_NAME")), "/", "_")
	if img == "" {
		return
	}
	kept := readKeepList("/run/container/build/" + img + "/keep.list")
	goroot := "/usr/src/go"
	if st, err := os.Stat(goroot); err == nil && st.IsDir() && !kept["go"] {
		for _, link := range []string{"/usr/local/bin/go", "/usr/local/bin/gofmt"} {
			if isToolchainSymlink(link, goroot) {
				os.Remove(link)
			}
		}
		removeAllQuiet(goroot, "/root/.cache/go-build", "/root/go/pkg")
		fmt.Fprintln(os.Stderr, "package cleanup: removed buildtime go toolchain")
	}
	if _, err := os.Stat("/root/.cargo/bin/rustc"); err == nil && !kept["rust"] {
		removeToolchainSymlinks("/usr/local/bin", "/root/.cargo", "/root/.rustup")
		removeAllQuiet("/root/.cargo", "/root/.rustup")
		stripCargoEnvSources("/root/.bashrc", "/root/.profile", "/root/.bash_profile", "/root/.zshenv")
		fmt.Fprintln(os.Stderr, "package cleanup: removed buildtime rust toolchain")
	}
	if !kept["nodejs"] {
		if _, err := os.Stat("/run/container/build/" + img + "/node.from-pkg"); err == nil {
			if pmData, err := os.ReadFile("/run/container/build/" + img + "/node-pm.list"); err == nil {
				var pms []string
				for _, l := range strings.Split(string(pmData), "\n") {
					if p := strings.TrimSpace(l); p != "" {
						pms = append(pms, p)
					}
				}
				if len(pms) > 0 {
					if _, err := exec.LookPath("npm"); err == nil {
						args := append([]string{"uninstall", "-g"}, pms...)
						if out, err := exec.Command("npm", args...).CombinedOutput(); err != nil {
							fmt.Fprintf(os.Stderr, "package cleanup: npm uninstall -g %s: %v %s\n", strings.Join(pms, " "), err, strings.TrimSpace(string(out)))
						}
					}
				}
			}
			if _, err := os.Stat("/etc/alpine-release"); err == nil {
				if out, err := exec.Command("apk", "del", "nodejs", "npm").CombinedOutput(); err != nil {
					fmt.Fprintf(os.Stderr, "package cleanup: could not remove nodejs/npm: %v %s\n", err, strings.TrimSpace(string(out)))
				}
			} else if _, err := os.Stat("/etc/debian_version"); err == nil {
				if out, err := exec.Command("apt-get", "remove", "-y", "nodejs", "npm").CombinedOutput(); err != nil {
					fmt.Fprintf(os.Stderr, "package cleanup: could not remove nodejs: %v %s\n", err, strings.TrimSpace(string(out)))
				}
			}
			if _, err := exec.LookPath("node"); err == nil {
				removeAllQuiet("/usr/bin/node", "/usr/bin/npm", "/usr/bin/npx",
					"/usr/bin/pnpm", "/usr/bin/pnpx", "/usr/bin/yarn", "/usr/bin/yarnpkg")
			}
			removeAllQuiet(
				"/usr/local/bin/yarn", "/usr/local/bin/yarnpkg",
				"/usr/local/bin/pnpm", "/usr/local/bin/pnpx",
				"/usr/local/bin/corepack",
				"/usr/local/lib/node_modules/yarn",
				"/usr/local/lib/node_modules/pnpm",
				"/usr/local/lib/node_modules/corepack",
				"/root/.cache/node/corepack",
			)
			fmt.Fprintln(os.Stderr, "package cleanup: removed buildtime node toolchain (package)")
		} else if _, err := exec.LookPath("node"); err == nil {
			removeAllQuiet("/usr/local/bin/node", "/usr/local/bin/npm", "/usr/local/bin/npx",
				"/usr/local/bin/pnpm", "/usr/local/bin/pnpx", "/usr/local/bin/yarn", "/usr/local/bin/yarnpkg",
				"/usr/local/lib/node_modules", "/usr/local/include/node",
				"/root/.npm", "/root/.cache/node", "/usr/local/share/.cache")
			fmt.Fprintln(os.Stderr, "package cleanup: removed buildtime node toolchain (source)")
		}
	}
	if !kept["yq"] {
		if _, err := os.Stat("/usr/local/bin/yq"); err == nil {
			os.Remove("/usr/local/bin/yq")
			fmt.Fprintln(os.Stderr, "package cleanup: removed buildtime yq")
		}
	}
}

func runPackage(args []string) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(os.Stderr, "package: usage: nfx package <install|remove|update|upgrade|cleanup|list|build|repo|install-deps> [...]")
		return 2
	}
	cmd, rest := args[0], args[1:]
	mgr, _, err := packageManager()
	if err != nil {
		fmt.Fprintf(os.Stderr, "package: %v\n", err)
		return 1
	}
	var argv []string
	switch cmd {
	case "install", "add":
		if len(rest) == 0 {
			fmt.Fprintln(os.Stderr, "package install: nothing to install")
			return 0
		}
		rest = expandPackageVars(mgr, rest)
		if len(rest) == 0 {
			return 0
		}
		if mgr == "apk" {
			argv = append([]string{"add", "--no-cache"}, rest...)
		} else {
			argv = append([]string{"install", "-y", "--no-install-recommends"}, rest...)
		}
	case "remove", "del":
		if len(rest) == 0 {
			fmt.Fprintln(os.Stderr, "package remove: nothing to remove")
			return 0
		}
		rest = expandPackageVars(mgr, rest)
		if len(rest) == 0 {
			return 0
		}
		if mgr == "apk" {
			argv = append([]string{"del"}, rest...)
		} else {
			argv = append([]string{"remove", "-y"}, rest...)
		}
	case "update":
		if mgr == "apk" {
			argv = []string{"update"}
		} else {
			argv = []string{"update", "-o", "APT::Update::Error-Mode=any"}
			if os.Getenv("NFX_APT_UPDATE_RETRIES") != "0" {
				return runAptUpdateWithRetry()
			}
		}
	case "upgrade":
		if mgr == "apk" {
			argv = []string{"upgrade"}
		} else {
			argv = []string{"upgrade", "-y"}
		}
	case "cleanup":
		if mgr == "apk" {
			argv = []string{"cache", "clean"}
		} else {
			argv = []string{"clean"}
			defer exec.Command("apt-get", "autoremove", "-y").Run()
		}
	case "list":
		if mgr == "apk" {
			argv = append([]string{"info", "-e"}, rest...)
		} else {
			argv = append([]string{"list", "--installed"}, rest...)
		}
	case "build":
		return runPackageBuild(mgr, rest)
	case "repo":
		return runPackageRepo(mgr, rest)
	case "install-deps":
		return runPackageInstallDeps(mgr, rest)
	default:
		fmt.Fprintf(os.Stderr, "package: unknown command %q\n", cmd)
		return 2
	}
	c := exec.Command(mgr, argv...)
	c.Stdin = os.Stdin
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	if err := c.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			if cmd != "cleanup" {
				return ee.ExitCode()
			}
			fmt.Fprintf(os.Stderr, "package cleanup: package manager cleanup exited %d (continuing)\n", ee.ExitCode())
		} else {
			fmt.Fprintf(os.Stderr, "package: %v\n", err)
			return 1
		}
	}
	if cmd == "cleanup" {
		removeManagerLog(mgr)
		pruneBuildtimeToolchains()
		wipeBuildSources()
	}
	return 0
}

func removeManagerLog(mgr string) {
	var logs []string
	if mgr == "apk" {
		logs = []string{"/var/log/apk.log"}
	}
	for _, p := range logs {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, "package: warning: cannot remove %s: %v\n", p, err)
		}
	}
}

func runPackageRepo(mgr string, args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "package repo: usage: nfx package repo <add|key|remove> ...")
		return 2
	}
	switch args[0] {
	case "add":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "package repo add: usage: nfx package repo add <name> <url> [keyfile]")
			return 2
		}
		if strings.EqualFold(args[1], "node") || strings.EqualFold(args[1], "nodejs") {
			if mgr == "apk" {
				fmt.Fprintln(os.Stderr, "package repo add node: NodeSource has no Alpine repo; use 'package build node' for distro nodejs")
				return 0
			}
			ver := ""
			if len(args) >= 3 {
				ver = args[2]
			}
			if ver == "" {
				ver = latestNodeVersion()
			}
			suite, err := setupNodeSourceApt(ver)
			if err != nil {
				fmt.Fprintf(os.Stderr, "package repo add node: %v\n", err)
				return 1
			}
			fmt.Fprintf(os.Stderr, "package repo add node: NodeSource node_%s.x (%s)\n", nodeMajorVersion(ver), suite)
			return 0
		}
		if strings.EqualFold(args[1], "postgres") || strings.EqualFold(args[1], "postgresql") {
			if mgr == "apk" {
				fmt.Fprintln(os.Stderr, "package repo add postgres: Alpine uses distribution postgresql packages")
				return 0
			}
			if err := setupPostgresApt(); err != nil {
				fmt.Fprintf(os.Stderr, "package repo add postgres: %v\n", err)
				return 1
			}
			fmt.Fprintln(os.Stderr, "package repo add postgres: configured PGDG apt repository")
			return 0
		}
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "package repo add: usage: nfx package repo add <name> <url> [keyfile]")
			return 2
		}
		name, url := args[1], args[2]
		if mgr == "apk" {
			line := url
			if len(args) > 3 {
				line = url + " #" + args[3]
			}
			fh, err := os.OpenFile("/etc/apk/repositories", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			if err != nil {
				fmt.Fprintf(os.Stderr, "package repo add: %v\n", err)
				return 1
			}
			defer fh.Close()
			fmt.Fprintln(fh, line)
			_ = name
		} else {
			path := "/etc/apt/sources.list.d/" + name + ".list"
			content := "deb " + url + "\n"
			if len(args) > 3 {
				content = "deb [signed-by=/usr/share/keyrings/" + args[3] + "] " + url + "\n"
			}
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				fmt.Fprintf(os.Stderr, "package repo add: %v\n", err)
				return 1
			}
		}
		return 0
	case "key":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "package repo key: usage: nfx package repo key <url> <name>")
			return 2
		}
		url, name := args[1], args[2]
		var dest string
		if mgr == "apk" {
			dest = "/etc/apk/keys/" + name
		} else {
			dest = "/usr/share/keyrings/" + name
		}
		if out, err := fetchURL(url); err != nil {
			fmt.Fprintf(os.Stderr, "package repo key: %v\n", err)
			return 1
		} else if err := os.WriteFile(dest, out, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "package repo key: %v\n", err)
			return 1
		}
		return 0
	case "remove":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "package repo remove: usage: nfx package repo remove <name>")
			return 2
		}
		name := args[1]
		if mgr == "apk" {
			fmt.Fprintf(os.Stderr, "package repo remove: edit /etc/apk/repositories to remove %s (apk has no per-repo remove)\n", name)
			return 1
		}
		path := "/etc/apt/sources.list.d/" + name + ".list"
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, "package repo remove: %v\n", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(os.Stderr, "package repo: unknown subcommand %q\n", args[0])
		return 2
	}
}

func fetchURL(url string) ([]byte, error) {
	resp, err := fetchRequest(http.DefaultClient, url, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

// nodeMajorVersion reduces "24", "24.x", "v24.11.0" to "24".
func nodeMajorVersion(version string) string {
	v := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if i := strings.IndexAny(v, ".-"); i >= 0 {
		v = v[:i]
	}
	return v
}

func debianCodename() string {
	b, err := os.ReadFile("/etc/os-release")
	if err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(line, "VERSION_CODENAME="); ok {
				return strings.Trim(strings.TrimSpace(v), `"'`)
			}
		}
	}
	return "nodistro"
}

func setupNodeSourceApt(version string) (string, error) {
	major := nodeMajorVersion(version)
	if major == "" {
		return "", fmt.Errorf("cannot determine Node major version from %q", version)
	}
	key, err := fetchURL("https://deb.nodesource.com/gpgkey/nodesource-repo.gpg.key")
	if err != nil {
		return "", fmt.Errorf("fetch nodesource key: %w", err)
	}
	if err := os.WriteFile("/usr/share/keyrings/nodeauto.gpg", key, 0o644); err != nil {
		return "", err
	}
	suite := debianCodename()
	release := fmt.Sprintf("https://deb.nodesource.com/node_%s.x/dists/%s/Release", major, suite)
	if _, err := fetchURL(release); err != nil {
		suite = "nodistro"
	}
	line := fmt.Sprintf("deb [signed-by=/usr/share/keyrings/nodeauto.gpg] https://deb.nodesource.com/node_%s.x %s main\n", major, suite)
	if err := os.WriteFile("/etc/apt/sources.list.d/nodejsauto.list", []byte(line), 0o644); err != nil {
		return "", err
	}
	return suite, nil
}

func setupPostgresApt() error {
	key, err := fetchURL("https://www.postgresql.org/media/keys/ACCC4CF8.asc")
	if err != nil {
		return fmt.Errorf("fetch postgres key: %w", err)
	}
	if err := os.WriteFile("/usr/share/keyrings/postgresql.gpg", key, 0o644); err != nil {
		return err
	}
	suite := debianCodename()
	line := fmt.Sprintf("deb [signed-by=/usr/share/keyrings/postgresql.gpg] https://apt.postgresql.org/pub/repos/apt %s-pgdg main\n", suite)
	return os.WriteFile("/etc/apt/sources.list.d/postgresql.list", []byte(line), 0o644)
}

func osReleaseID() string {
	b, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "ID="); ok {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}

func runDepsDistro(mgr string) (string, error) {
	if mgr == "apk" {
		return "alpine", nil
	}
	switch id := osReleaseID(); id {
	case "debian", "ubuntu":
		return "debian", nil
	case "":
		return "", fmt.Errorf("install-deps: cannot determine distro")
	default:
		return "", fmt.Errorf("install-deps: unsupported distro %q", id)
	}
}

func readRunDeps(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var pkgs []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if i := strings.Index(line, "#"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		if line != "" {
			pkgs = append(pkgs, strings.Fields(line)...)
		}
	}
	return pkgs, nil
}

func runAptUpdateWithRetry() int {
	base := []string{"update", "-o", "APT::Update::Error-Mode=any"}
	var rc int
	for attempt := 1; attempt <= 3; attempt++ {
		argv := base
		if attempt > 1 {
			fmt.Fprintf(os.Stderr, "package update: attempt %d failed, retrying with IPv4...\n", attempt-1)
			argv = append(append([]string{}, base...), "-o", "Acquire::ForceIPv4=true")
		}
		rc = runCmdQuiet("apt-get", argv)
		if rc == 0 {
			if attempt > 1 {
				fmt.Fprintf(os.Stderr, "package update: retry with IPv4 succeeded\n")
			}
			return 0
		}
		if attempt < 3 {
			fmt.Fprintf(os.Stderr, "package update: attempt %d failed, retrying in 10s...\n", attempt)
			time.Sleep(10 * time.Second)
		}
	}
	fmt.Fprintf(os.Stderr, "package update: apt-get update failed 3x; resolver diagnostics:\n")
	if b, err := os.ReadFile("/etc/resolv.conf"); err == nil {
		fmt.Fprintf(os.Stderr, "--- /etc/resolv.conf ---\n%s", b)
	} else {
		fmt.Fprintf(os.Stderr, "cannot read /etc/resolv.conf: %v\n", err)
	}
	if out, err := exec.Command("getent", "hosts", "deb.debian.org").CombinedOutput(); err == nil {
		fmt.Fprintf(os.Stderr, "getent deb.debian.org: %s", out)
	} else {
		fmt.Fprintf(os.Stderr, "getent deb.debian.org failed: %v (%s)\n", err, out)
	}
	return rc
}

func runCmdQuiet(bin string, argv []string) int {
	c := exec.Command(bin, argv...)
	c.Stdin = os.Stdin
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	if err := c.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "install-deps: %v\n", err)
		return 1
	}
	return 0
}

func runPackageInstallDeps(mgr string, args []string) int {
	dir := "/container/base/modules"
	var names []string
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "--modules-dir="); ok {
			dir = v
			continue
		}
		names = append(names, a)
	}
	if len(names) == 0 {
		fmt.Fprintln(os.Stderr, "package install-deps: usage: nfx package install-deps [--modules-dir=DIR] <module>...")
		return 2
	}
	distro, err := runDepsDistro(mgr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "package install-deps: %v\n", err)
		return 1
	}
	for _, name := range names {
		if strings.ContainsAny(name, "/.") {
			fmt.Fprintf(os.Stderr, "package install-deps: invalid module name %q\n", name)
			return 2
		}
		file := filepath.Join(dir, name, "run-deps."+distro)
		pkgs, err := readRunDeps(file)
		if err != nil {
			if os.IsNotExist(err) {
				fmt.Fprintf(os.Stderr, "package install-deps: %s: no %s (module not present or declares no %s deps)\n", name, file, distro)
			} else {
				fmt.Fprintf(os.Stderr, "package install-deps: %s: %v\n", name, err)
			}
			return 1
		}
		if len(pkgs) == 0 {
			fmt.Fprintf(os.Stderr, "package install-deps: %s: no packages declared for %s - nothing to do\n", name, distro)
			continue
		}
		fmt.Fprintf(os.Stderr, "package install-deps: %s: installing %s\n", name, strings.Join(pkgs, " "))
		if mgr == "apk" {
			if rc := runCmdQuiet("apk", append([]string{"add", "--no-cache", "-t", "." + name}, pkgs...)); rc != 0 {
				return rc
			}
			continue
		}
		if rc := runCmdQuiet("apt-get", append([]string{"install", "-y", "--no-install-recommends"}, pkgs...)); rc != 0 {
			return rc
		}
		if rc := runCmdQuiet("apt-mark", append([]string{"auto"}, pkgs...)); rc != 0 {
			fmt.Fprintf(os.Stderr, "package install-deps: warning: apt-mark auto failed (deps installed just not marked)\n")
		}
	}
	return 0
}
