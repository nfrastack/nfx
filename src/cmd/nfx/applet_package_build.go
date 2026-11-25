// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// dep helpers

//go:build !nfx_runtime

package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

func buildGo(version string, keepRuntime bool, imageName string) int {
	if _, err := exec.LookPath("go"); err == nil && version == "" {
		fmt.Fprintln(os.Stderr, "package build go: already installed")
		if keepRuntime {
			keepListAdd(imageName, "go")
		}
		return 0
	}
	if version == "" {
		version = latestGoVersion()
		if version == "" {
			fmt.Fprintln(os.Stderr, "package build go: cannot detect latest version")
			return 1
		}
	} else if resolved := resolveGoVersion(version); resolved != "" {
		if resolved != version {
			fmt.Fprintf(os.Stderr, "package build go: resolved %s to %s\n", version, resolved)
		}
		version = resolved
	}
	fmt.Fprintf(os.Stderr, "package build: downloading Go %s...\n", version)
	arch := map[string]string{"amd64": "amd64", "arm64": "arm64", "x86_64": "amd64", "aarch64": "arm64"}[archName()]
	if arch == "" {
		arch = "amd64"
	}
	url := fmt.Sprintf("https://dl.google.com/go/go%s.linux-%s.tar.gz", version, arch)
	if err := downloadAndExtract(url, "/usr/src/go", true); err != nil {
		fmt.Fprintf(os.Stderr, "package build go: %v\n", err)
		return 1
	}
	for _, link := range [][2]string{{"/usr/src/go/bin/go", "/usr/local/bin/go"}, {"/usr/src/go/bin/gofmt", "/usr/local/bin/gofmt"}} {
		os.Remove(link[1])
		if err := os.Symlink(link[0], link[1]); err != nil {
			fmt.Fprintf(os.Stderr, "package build go: symlink %v\n", err)
		}
	}
	buildLogAdd("Go", version, "golang.org")
	if keepRuntime {
		keepListAdd(imageName, "go")
	}
	return 0
}

func latestGoVersion() string {
	data, err := fetchURL("https://golang.org/VERSION?m=text")
	if err != nil {
		return ""
	}
	v := strings.TrimSpace(strings.Split(string(data), "\n")[0])
	return strings.TrimPrefix(strings.TrimPrefix(v, "go"), "go")
}

func archName() string {
	out, err := exec.Command("uname", "-m").Output()
	if err != nil {
		return "amd64"
	}
	return strings.TrimSpace(string(out))
}

func downloadAndExtractXZ(url, dest string, stripOne bool) error {
	if _, err := exec.LookPath("tar"); err != nil {
		return fmt.Errorf("downloadAndExtractXZ: need tar in PATH: %v", err)
	}
	resp, err := fetchRequest(http.DefaultClient, url, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	tmp, err := os.CreateTemp("", "nfx-xz-*.tar.xz")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := io.Copy(tmp, resp.Body); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	tmp.Close()
	defer os.Remove(tmpName)
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	argv := []string{"-xf", tmpName, "-C", dest}
	if stripOne {
		argv = append(argv, "--strip-components=1")
	}
	cmd := exec.Command("tar", argv...)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("tar extract %s: %v (need xz binary for .tar.xz)", url, err)
	}
	return nil
}

func downloadAndExtract(url, dest string, stripOne bool) error {
	if strings.HasSuffix(url, ".xz") || strings.Contains(url, ".tar.xz") {
		return downloadAndExtractXZ(url, dest, stripOne)
	}
	resp, err := fetchRequest(http.DefaultClient, url, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	var reader io.Reader = resp.Body
	if strings.HasSuffix(url, ".gz") || strings.Contains(url, ".tar.gz") {
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			return err
		}
		defer gz.Close()
		reader = gz
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	tr := tar.NewReader(reader)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := hdr.Name
		if stripOne {
			if i := strings.Index(name, "/"); i >= 0 {
				name = name[i+1:]
			} else {
				continue
			}
		}
		if name == "" {
			continue
		}
		p := filepath.Join(dest, name)
		switch hdr.Typeflag {
		case tar.TypeDir:
			os.MkdirAll(p, 0o755)
		case tar.TypeReg:
			os.MkdirAll(filepath.Dir(p), 0o755)
			fh, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode))
			if err != nil {
				return err
			}
			if _, err := io.Copy(fh, tr); err != nil {
				fh.Close()
				return err
			}
			fh.Close()
		case tar.TypeSymlink, tar.TypeLink:
			os.Remove(p)
			target := hdr.Linkname
			if hdr.Typeflag == tar.TypeLink && !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(p), target)
			}
			os.Symlink(target, p)
		}
	}
	return nil
}

func buildLogAdd(name, version, source string) {
	img := strings.ReplaceAll(strings.TrimSpace(os.Getenv("IMAGE_NAME")), "/", "_")
	if img == "" {
		img = "unknown"
	}
	ts := "unknown"
	if out, err := exec.Command("date", "-u", "+%Y-%m-%d %H:%M:%S GMT").Output(); err == nil {
		ts = strings.TrimSpace(string(out))
	}
	line := fmt.Sprintf("%s | ADD: %s %s | %s\n", ts, name, version, source)
	for _, p := range []string{"/container/build/" + img + "/build.log", "/container/build/build.log"} {
		if fh, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			fh.WriteString(line)
			fh.Close()
		}
	}
}

func keepListTouch(image string) {
	img := strings.ReplaceAll(strings.TrimSpace(image), "/", "_")
	if img == "" {
		img = strings.ReplaceAll(strings.TrimSpace(os.Getenv("IMAGE_NAME")), "/", "_")
	}
	if img == "" {
		return
	}
	dir := "/run/container/build/" + img
	os.MkdirAll(dir, 0o755)
	p := dir + "/keep.list"
	if _, err := os.Stat(p); os.IsNotExist(err) {
		os.WriteFile(p, nil, 0o644)
	}
}

func keepListAdd(image, pkg string) {
	keepListTouch(image)
	img := strings.ReplaceAll(strings.TrimSpace(image), "/", "_")
	if img == "" {
		img = strings.ReplaceAll(strings.TrimSpace(os.Getenv("IMAGE_NAME")), "/", "_")
	}
	if img == "" {
		return
	}
	dir := "/run/container/build/" + img
	os.MkdirAll(dir, 0o755)
	p := dir + "/keep.list"
	data, _ := os.ReadFile(p)
	for _, l := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(l) == pkg {
			return
		}
	}
	fh, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer fh.Close()
	fmt.Fprintln(fh, pkg)
}

var goVersionRe = regexp.MustCompile(`^go([0-9.]+)`)

func runPackageBuild(mgr string, args []string) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(os.Stderr, "package build: need a language (go|node|python|rust|yq|yarn|pnpm) [version] [buildtime] [--from DIR]")
		return 2
	}
	lang, version, keep, fromPkg, fromDir := args[0], "", true, false, ""
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "buildtime":
			keep = false
		case a == "nodepkg":
			fromPkg = true
		case a == "--from":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "package build: --from requires a project directory")
				return 2
			}
			fromDir = args[i+1]
			i++
		case strings.HasPrefix(a, "--from="):
			fromDir = strings.TrimPrefix(a, "--from=")
		default:
			if strings.HasPrefix(a, "-") {
				fmt.Fprintf(os.Stderr, "package build: unknown flag %q\n", a)
				return 2
			}
			if version == "" {
				version = a
			}
		}
	}
	img := strings.ReplaceAll(strings.TrimSpace(os.Getenv("IMAGE_NAME")), "/", "_")
	keepListTouch(img)
	switch lang {
	case "go":
		return buildGo(version, keep, img)
	case "yq":
		return buildYq(version, keep, img)
	case "yarn", "pnpm":
		if version == "" && fromDir != "" {
			pinned, err := packageManagerPin(fromDir, lang)
			if err != nil {
				fmt.Fprintf(os.Stderr, "package build %s: %v\n", lang, err)
				return 1
			}
			version = pinned
			fmt.Fprintf(os.Stderr, "package build: %s pinned to %s by %s/package.json\n", lang, version, fromDir)
		}
		return buildNodePM(lang, version, keep, img)
	case "node", "nodejs":
		return buildNode(version, keep, img, fromPkg)
	case "python":
		return buildPython(version, keep, img)
	case "rust":
		return buildRust(version, keep, img)
	default:
		fmt.Fprintf(os.Stderr, "package build: unknown language %q\n", lang)
		return 2
	}
}

func buildNode(version string, keep bool, image string, fromPkg bool) int {
	if fromPkg {
		return buildNodePkg(version, keep, image)
	}
	if _, err := exec.LookPath("node"); err == nil && version == "" {
		fmt.Fprintln(os.Stderr, "package build node: already installed")
		if keep {
			keepListAdd(image, "nodejs")
		}
		return ensureCorepack()
	}
	if version == "" {
		version = latestNodeVersion()
		if version == "" {
			fmt.Fprintln(os.Stderr, "package build node: cannot detect LTS version")
			return 1
		}
	} else if resolved := resolveNodeVersion(version); resolved != "" {
		if resolved != strings.TrimPrefix(version, "v") {
			fmt.Fprintf(os.Stderr, "package build node: resolved %s to %s\n", version, resolved)
		}
		version = resolved
	}
	version = strings.TrimPrefix(version, "v")
	for _, tool := range []string{"make", "g++", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			fmt.Fprintf(os.Stderr, "package build node: need %s to compile from source\n", tool)
			return 1
		}
	}
	srcDir := "/usr/src/node-v" + version
	os.RemoveAll(srcDir)
	url := fmt.Sprintf("https://nodejs.org/dist/v%s/node-v%s.tar.gz", version, version)
	fmt.Fprintf(os.Stderr, "package build: compiling Node.js %s from source...\n", version)
	if err := downloadAndExtract(url, "/usr/src", false); err != nil {
		fmt.Fprintf(os.Stderr, "package build node: download %v\n", err)
		return 1
	}
	if _, err := os.Stat(filepath.Join(srcDir, "configure")); err != nil {
		fmt.Fprintf(os.Stderr, "package build node: unpacked tree missing configure: %v\n", err)
		return 1
	}
	if out, err := runInDir(srcDir, "./configure", "--prefix=/usr/local"); err != nil {
		fmt.Fprintf(os.Stderr, "package build node: configure %s\n%s\n", err, out)
		return 1
	}
	jobs := runtime.NumCPU()
	if jobs < 1 {
		jobs = 1
	}
	if out, err := runInDir(srcDir, "make", "-j"+strconv.Itoa(jobs)); err != nil {
		fmt.Fprintf(os.Stderr, "package build node: make %s\n%s\n", err, out)
		return 1
	}
	if out, err := runInDir(srcDir, "make", "install"); err != nil {
		fmt.Fprintf(os.Stderr, "package build node: make install %s\n%s\n", err, out)
		return 1
	}
	if rc := ensureCorepack(); rc != 0 {
		return rc
	}
	buildLogAdd("Node.js", version, "nodejs.org")
	if keep {
		keepListAdd(image, "nodejs")
	}
	return 0
}

func runInDir(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stdin = nil
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	return "", cmd.Run()
}

func ensureCorepack() int {
	if _, err := exec.LookPath("corepack"); err != nil {
		if out, err := exec.Command("npm", "install", "-g", "corepack").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "package build node: corepack install: %s\n%s\n", err, out)
			return 1
		}
	}
	if out, err := exec.Command("corepack", "enable").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "package build node: corepack enable: %s\n%s\n", err, out)
		return 1
	}
	return 0
}

func buildYq(version string, keep bool, image string) int {
	if _, err := exec.LookPath("yq"); err == nil && version == "" {
		fmt.Fprintln(os.Stderr, "package build yq: already installed")
		if keep {
			keepListAdd(image, "yq")
		}
		return 0
	}
	if version == "" {
		version = latestYqVersion()
		if version == "" {
			fmt.Fprintln(os.Stderr, "package build yq: cannot detect latest version")
			return 1
		}
	}
	arch := map[string]string{"amd64": "amd64", "arm64": "arm64", "x86_64": "amd64", "aarch64": "arm64"}[archName()]
	if arch == "" {
		arch = "amd64"
	}
	if !strings.HasPrefix(version, "v") {
		version = "v" + version
	}
	url := fmt.Sprintf("https://github.com/mikefarah/yq/releases/download/%s/yq_linux_%s", version, arch)
	fmt.Fprintf(os.Stderr, "package build: downloading YQ %s...\n", version)
	data, err := fetchURL(url)
	if err != nil {
		fmt.Fprintf(os.Stderr, "package build yq: %v\n", err)
		return 1
	}
	if len(data) == 0 || string(data[:4]) == "Not " {
		fmt.Fprintf(os.Stderr, "package build yq: bad download from %s\n", url)
		return 1
	}
	if err := os.WriteFile("/usr/local/bin/yq", data, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "package build yq: %v\n", err)
		return 1
	}
	buildLogAdd("YQ", version, "github.com/mikefarah/yq")
	if keep {
		keepListAdd(image, "yq")
	}
	return 0
}

func latestYqVersion() string {
	data, err := fetchURL("https://api.github.com/repos/mikefarah/yq/releases/latest")
	if err != nil {
		return ""
	}
	m := yqTagRe.FindStringSubmatch(string(data))
	if len(m) != 2 {
		return ""
	}
	return m[1]
}

var yqTagRe = regexp.MustCompile(`"tag_name"\s*:\s*"([^"]+)"`)

func latestNodeVersion() string {
	data, err := fetchURL("https://nodejs.org/dist/index.json")
	if err != nil {
		return ""
	}
	type rel struct {
		Version string `json:"version"`
		LTS     any    `json:"lts"`
	}
	var rels []rel
	if err := json.Unmarshal(data, &rels); err != nil {
		return ""
	}
	for _, r := range rels {
		if s, ok := r.LTS.(string); ok && s != "" && s != "false" {
			return strings.TrimPrefix(r.Version, "v")
		}
		if b, ok := r.LTS.(bool); ok && b {
			return strings.TrimPrefix(r.Version, "v")
		}
	}
	return ""
}

func compareVersions(a, b string) int {
	ap := strings.Split(a, ".")
	bp := strings.Split(b, ".")
	for i := 0; i < len(ap) && i < len(bp); i++ {
		ai, aerr := strconv.Atoi(ap[i])
		bi, berr := strconv.Atoi(bp[i])
		if aerr != nil || berr != nil {
			if ap[i] != bp[i] {
				if ap[i] < bp[i] {
					return -1
				}
				return 1
			}
			continue
		}
		if ai != bi {
			if ai < bi {
				return -1
			}
			return 1
		}
	}
	if len(ap) != len(bp) {
		if len(ap) < len(bp) {
			return -1
		}
		return 1
	}
	return 0
}

func resolvePartialVersion(partial string, candidates []string) string {
	partial = strings.TrimSpace(strings.TrimPrefix(partial, "v"))
	if partial == "" {
		best := ""
		for _, c := range candidates {
			if best == "" || compareVersions(c, best) > 0 {
				best = c
			}
		}
		return best
	}
	if regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([abrc].*)?$`).MatchString(partial) {
		return partial
	}
	prefix := partial + "."
	best := ""
	for _, c := range candidates {
		base := c
		if i := strings.IndexAny(base, "abrc"); i > 0 {
			base = base[:i]
		}
		if base == partial || strings.HasPrefix(base, prefix) {
			if best == "" || compareVersions(base, best) > 0 {
				best = base
			}
		}
	}
	return best
}

func resolveGoVersion(partial string) string {
	data, err := fetchURL("https://go.dev/dl/?mode=json")
	if err != nil {
		return ""
	}
	var rels []struct {
		Version string `json:"version"`
		Stable  bool   `json:"stable"`
	}
	if err := json.Unmarshal(data, &rels); err != nil {
		return ""
	}
	var candidates []string
	for _, r := range rels {
		v := strings.TrimPrefix(r.Version, "go")
		candidates = append(candidates, v)
	}
	return resolvePartialVersion(partial, candidates)
}

func resolveNodeVersion(partial string) string {
	data, err := fetchURL("https://nodejs.org/dist/index.json")
	if err != nil {
		return ""
	}
	type rel struct {
		Version string `json:"version"`
		LTS     any    `json:"lts"`
	}
	var rels []rel
	if err := json.Unmarshal(data, &rels); err != nil {
		return ""
	}
	if strings.TrimSpace(partial) == "" {
		for _, r := range rels {
			if s, ok := r.LTS.(string); ok && s != "" && s != "false" {
				return strings.TrimPrefix(r.Version, "v")
			}
			if b, ok := r.LTS.(bool); ok && b {
				return strings.TrimPrefix(r.Version, "v")
			}
		}
		return ""
	}
	var candidates []string
	for _, r := range rels {
		candidates = append(candidates, strings.TrimPrefix(r.Version, "v"))
	}
	return resolvePartialVersion(partial, candidates)
}

func resolvePythonVersion(partial string) string {
	data, err := fetchURL("https://www.python.org/ftp/python/")
	if err != nil {
		return ""
	}
	re := regexp.MustCompile(`href="([0-9]+\.[0-9]+\.[0-9]+)/"`)
	seen := map[string]bool{}
	var candidates []string
	for _, m := range re.FindAllStringSubmatch(string(data), -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			candidates = append(candidates, m[1])
		}
	}
	return resolvePartialVersion(partial, candidates)
}

func buildPython(version string, keep bool, image string) int {
	if _, err := exec.LookPath("python3"); err == nil && version == "" {
		fmt.Fprintln(os.Stderr, "package build python: already installed")
		if keep {
			keepListAdd(image, "python")
		}
		return 0
	}
	if version == "" {
		version = latestPythonVersion()
		if version == "" {
			fmt.Fprintln(os.Stderr, "package build python: cannot detect latest version")
			return 1
		}
	} else if resolved := resolvePythonVersion(version); resolved != "" {
		if resolved != version {
			fmt.Fprintf(os.Stderr, "package build python: resolved %s to %s\n", version, resolved)
		}
		version = resolved
	}
	base := version
	if i := strings.IndexAny(base, "abrc"); i > 0 {
		base = base[:i]
	}
	url := fmt.Sprintf("https://www.python.org/ftp/python/%s/Python-%s.tar.xz", base, version)
	tmp, err := os.MkdirTemp("", "python-build")
	if err != nil {
		return 1
	}
	defer os.RemoveAll(tmp)
	if err := downloadAndExtract(url, filepath.Join(tmp, "src"), true); err != nil {
		fmt.Fprintf(os.Stderr, "package build python: %v\n", err)
		return 1
	}
	cfg := exec.Command("./configure", "--prefix=/usr/local", "--enable-optimizations")
	cfg.Dir = filepath.Join(tmp, "src")
	if gp, err := exec.LookPath("grep"); err == nil {
		cfg.Env = append(os.Environ(), "GREP="+gp)
	}
	cfg.Stdout = os.Stdout
	cfg.Stderr = os.Stderr
	if err := cfg.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "package build python: configure: %v\n", err)
		return 1
	}
	mk := exec.Command("make", "-j4")
	mk.Dir = filepath.Join(tmp, "src")
	mk.Stdout = os.Stdout
	mk.Stderr = os.Stderr
	if err := mk.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "package build python: make: %v\n", err)
		return 1
	}
	inst := exec.Command("make", "install")
	inst.Dir = filepath.Join(tmp, "src")
	inst.Stdout = os.Stdout
	inst.Stderr = os.Stderr
	if err := inst.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "package build python: install: %v\n", err)
		return 1
	}
	buildLogAdd("Python", version, "python.org")
	if keep {
		keepListAdd(image, "python")
	}
	return 0
}

func latestPythonVersion() string {
	data, err := fetchURL("https://www.python.org/ftp/python/")
	if err != nil {
		return ""
	}
	re := regexp.MustCompile(`href="([0-9]+\.[0-9]+\.[0-9]+)/"`)
	best := ""
	for _, m := range re.FindAllStringSubmatch(string(data), -1) {
		if m[1] > best {
			best = m[1]
		}
	}
	return best
}

func buildRust(version string, keep bool, image string) int {
	if _, err := exec.LookPath("cargo"); err == nil && version == "" {
		fmt.Fprintln(os.Stderr, "package build rust: already installed")
		if keep {
			keepListAdd(image, "rust")
		}
		return 0
	}
	if version == "" || version == "stable" {
		version = "stable"
	}
	if _, err := os.Stat("/etc/alpine-release"); err == nil {
		if out, err := exec.Command("apk", "add", "--no-cache", "libgcc", "musl-dev", "gcc").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "package build rust: apk %s\n%s\n", err, out)
		}
	} else if _, err := os.Stat("/etc/debian_version"); err == nil {
		if out, err := exec.Command("apt-get", "install", "-y", "--no-install-recommends", "libgcc-s1", "build-essential").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "package build rust: apt %s\n%s\n", err, out)
		}
	}
	arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64", "x86_64": "x86_64", "aarch64": "aarch64"}[archName()]
	if arch == "" {
		arch = "x86_64"
	}
	binURL := fmt.Sprintf("https://static.rust-lang.org/rustup/dist/%s-unknown-linux-musl/rustup-init", arch)
	fmt.Fprintf(os.Stderr, "package build: downloading rustup-init (%s)...\n", version)
	bin, err := fetchURL(binURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "package build rust: %v\n", err)
		return 1
	}
	tmp, err := os.CreateTemp("", "rustup-init-*")
	if err != nil {
		return 1
	}
	tmp.Write(bin)
	tmp.Close()
	defer os.Remove(tmp.Name())
	os.Chmod(tmp.Name(), 0o755)
	cmd := exec.Command(tmp.Name(), "-y", "--no-modify-path", "--profile", "minimal", "--default-toolchain", version)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "package build rust: %v\n", err)
		return 1
	}
	out, _ := exec.Command("/root/.cargo/bin/rustc", "--version").Output()
	ver := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "rustc "))
	if ver == "" {
		ver = version
	} else {
		ver = strings.Fields(ver)[0]
	}
	if entries, err := os.ReadDir("/root/.cargo/bin"); err == nil {
		for _, e := range entries {
			name := e.Name()
			src := "/root/.cargo/bin/" + name
			dst := "/usr/local/bin/" + name
			os.Remove(dst)
			if err := os.Symlink(src, dst); err != nil {
				fmt.Fprintf(os.Stderr, "package build rust: symlink %v\n", err)
			}
		}
	}

	buildLogAdd("Rust", ver, "https://sh.rustup.rs")
	if keep {
		keepListAdd(image, "rust")
	}
	return 0
}

func buildNodePkg(version string, keep bool, image string) int {
	switch {
	case hasExec("apk"):
		if version != "" {
			fmt.Fprintf(os.Stderr, "package build node: Alpine has no NodeSource repo; installing distribution nodejs (ignoring %s)\n", version)
		}
		if out, err := exec.Command("apk", "add", "--no-cache", "nodejs", "npm").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "package build node: apk add nodejs npm: %v\n%s\n", err, out)
			return 1
		}
	case hasExec("apt-get"):
		pkgs := []string{"nodejs", "npm"}
		if version != "" {
			suite, err := setupNodeSourceApt(version)
			if err != nil {
				fmt.Fprintf(os.Stderr, "package build node: NodeSource setup failed: %v\n", err)
				return 1
			}
			fmt.Fprintf(os.Stderr, "package build node: NodeSource node_%s.x (%s)\n", nodeMajorVersion(version), suite)
			if out, err := exec.Command("apt-get", "update").CombinedOutput(); err != nil {
				fmt.Fprintf(os.Stderr, "package build node: apt-get update after nodesource: %v\n%s\n", err, out)
				return 1
			}

			pkgs = []string{"nodejs"}
		}
		if out, err := exec.Command("apt-get", append([]string{"install", "-y", "--no-install-recommends"}, pkgs...)...).CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "package build node: apt-get install %s: %v\n%s\n", strings.Join(pkgs, " "), err, out)
			return 1
		}
	default:
		fmt.Fprintln(os.Stderr, "package build node: nodepkg needs apk or apt-get")
		return 1
	}
	keepListTouch(image)
	_ = os.WriteFile("/run/container/build/"+image+"/node.from-pkg", []byte("nodejs\n"), 0o644)
	if keep {
		keepListAdd(image, "nodejs")
	}
	return ensureCorepack()
}

func packageManagerPin(dir, want string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return "", fmt.Errorf("read package.json in %s: %w", dir, err)
	}
	var doc struct {
		PackageManager json.RawMessage `json:"packageManager"`
		DevEngines     *struct {
			PackageManager json.RawMessage `json:"packageManager"`
		} `json:"devEngines"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", fmt.Errorf("parse %s/package.json: %w", dir, err)
	}
	field := doc.PackageManager
	if len(field) == 0 || string(field) == "null" {
		if doc.DevEngines != nil {
			field = doc.DevEngines.PackageManager
		}
	}
	if len(field) == 0 || string(field) == "null" {
		return "", fmt.Errorf("%s/package.json has no packageManager field", dir)
	}
	name, spec := "", ""
	var s string
	if err := json.Unmarshal(field, &s); err == nil {
		name, spec, _ = strings.Cut(s, "@")
	} else {
		var o struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		}
		if err := json.Unmarshal(field, &o); err != nil {
			return "", fmt.Errorf("unsupported packageManager field in %s/package.json", dir)
		}
		name, spec = o.Name, o.Version
	}
	if name != "" && name != want {
		return "", fmt.Errorf("packageManager pins %q, not %q", name, want)
	}
	if spec == "" {
		return "", fmt.Errorf("packageManager version missing in %s/package.json", dir)
	}
	if i := strings.IndexByte(spec, '+'); i >= 0 {
		spec = spec[:i]
	}
	spec = strings.TrimPrefix(strings.TrimSpace(spec), "v")
	if spec == "" {
		return "", fmt.Errorf("packageManager version empty in %s/package.json", dir)
	}
	return spec, nil
}

func buildNodePM(name, version string, keep bool, image string) int {
	if _, err := exec.LookPath("npm"); err != nil {
		fmt.Fprintf(os.Stderr, "package build %s: npm not found - run 'package build node' first\n", name)
		return 1
	}
	pkg := name
	if version != "" {
		pkg = name + "@" + version
	}
	for _, shim := range pmShimPaths(name) {
		_ = os.Remove(shim)
	}
	cmd := exec.Command("npm", "install", "-g", pkg)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "package build %s: npm install -g %s failed: %v\n", name, pkg, err)
		return 1
	}
	if image != "" {
		dir := "/run/container/build/" + image
		_ = os.MkdirAll(dir, 0o755)
		list := dir + "/node-pm.list"
		seen := map[string]bool{}
		if data, err := os.ReadFile(list); err == nil {
			for _, l := range strings.Split(string(data), "\n") {
				if p := strings.TrimSpace(l); p != "" {
					seen[p] = true
				}
			}
		}
		if !seen[name] {
			if fh, err := os.OpenFile(list, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
				fmt.Fprintln(fh, name)
				fh.Close()
			}
		}
	}
	if keep {
		keepListAdd(image, name)
	}
	fmt.Fprintf(os.Stderr, "package build: installed %s globally\n", pkg)
	return 0
}

func pmShimPaths(name string) []string {
	bin := "/usr/local/bin"
	switch name {
	case "yarn":
		return []string{bin + "/yarn", bin + "/yarnpkg"}
	case "pnpm":
		return []string{bin + "/pnpm", bin + "/pnpx"}
	default:
		return []string{bin + "/" + name}
	}
}

func hasExec(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}
