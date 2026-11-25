// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// shallow scm cloner
// syntax: nfx build repo clone <url> [ref] [dest]

//go:build !nfx_runtime

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/storage/memory"
)

func runRepo(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "repo: clone")
		return 2
	}
	switch args[0] {
	case "clone":
		return runRepoClone(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "repo: unknown subcommand %q\n", args[0])
		return 2
	}
}

var repoNameClean = regexp.MustCompile(`[^a-zA-Z0-9_]`)

func repoNameFromURL(rawurl string) string {
	u := strings.ToLower(rawurl)
	u = strings.TrimSuffix(u, ".git")
	u = strings.ReplaceAll(u, "-", "_")
	parts := strings.Split(strings.Trim(u, "/"), "/")
	name := parts[len(parts)-1]
	return repoNameClean.ReplaceAllString(name, "")
}

func repoDefaultDest(rawurl string) string {
	return filepath.Join("/usr/src", repoNameFromURL(rawurl))
}

func isFullSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func repoLogClone(ref, kind, short, url string) {
	image := os.Getenv("IMAGE_NAME")
	if image == "" {
		return
	}
	ts := time.Now().Format("2006-01-02 15:04:05 MST")
	name := ref
	if name == "" {
		name = "HEAD"
	}
	refDesc := name
	if kind != "" {
		refDesc = fmt.Sprintf("%s [%s]", name, kind)
	}
	if short != "" && short != ref && !strings.HasPrefix(ref, short) {
		refDesc += " @ " + short
	}
	line := fmt.Sprintf("%s | CLONE: %s | %s\n", ts, refDesc, url)
	safe := strings.ReplaceAll(image, "/", "_")
	for _, p := range []string{filepath.Join("/container/build", safe, "build.log"), "/container/build/build.log"} {
		f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
		if err != nil {
			continue
		}
		fmt.Fprint(f, line)
		f.Close()
	}
}

func runRepoClone(args []string) int {
	fs := flag.NewFlagSet("repo clone", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	noSingle := fs.Bool("no-single-branch", false, "fetch all branches, not just ref")
	allTips := fs.Bool("all-tips", false, "fetch all branches, not just ref")
	noSingleShort := fs.Bool("no-single", false, "fetch all branches, not just ref")
	versionOut := fs.String("version-out", "", "write resolved version (tag or short commit) to file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	pos := fs.Args()
	if len(pos) < 1 || len(pos) > 3 {
		fmt.Fprintln(os.Stderr, "repo clone <url> [ref] [dest] [--no-single-branch|--all-tips]")
		return 2
	}
	url := pos[0]
	switch {
	case strings.HasPrefix(url, "http://"), strings.HasPrefix(url, "https://"):
		if !strings.HasSuffix(url, ".git") {
			url += ".git"
		}
	case strings.Contains(url, "://"):
	default:
		if abs, err := filepath.Abs(url); err == nil {
			url = "file://" + abs
		} else {
			url = "file://" + url
		}
	}
	ref := ""
	if len(pos) >= 2 {
		ref = pos[1]
	}
	dest := ""
	if len(pos) >= 3 {
		dest = strings.TrimSuffix(pos[2], "/")
	} else {
		dest = repoDefaultDest(pos[0])
	}
	name := repoNameFromURL(pos[0])
	if st, err := os.Stat(dest); err == nil && st.IsDir() {
		fmt.Fprintf(os.Stderr, "repo: directory %s already exists, cannot clone\n", dest)
		return 1
	}
	var single plumbing.ReferenceName
	if ref != "" && !isFullSHA(ref) {
		heads, tags, lerr := repoListRefs(url)
		if lerr == nil {
			found := false
			for _, h := range heads {
				if h == ref {
					single = plumbing.NewBranchReferenceName(ref)
					found = true
					break
				}
			}
			if !found {
				for _, t := range tags {
					if t == ref {
						single = plumbing.NewTagReferenceName(ref)
						found = true
						break
					}
				}
			}
			if !found {
				fmt.Fprintf(os.Stderr, "repo: ref %q not found in remote refs\n", ref)
				return 1
			}
			fmt.Fprintf(os.Stderr, "repo: remote heads: %s\n", strings.Join(heads, " "))
			fmt.Fprintf(os.Stderr, "repo: remote tags: %s\n", strings.Join(tags, " "))
		} else {
			fmt.Fprintf(os.Stderr, "repo: warning: unable to query remote refs for %s\n", pos[0])
			single = plumbing.NewBranchReferenceName(ref)
		}
	}
	fmt.Fprintf(os.Stderr, "repo: cloning %s %s to %s\n", pos[0], ref, dest)
	cloneOpts := &git.CloneOptions{
		URL:          url,
		Depth:        1,
		SingleBranch: !(*noSingle || *allTips || *noSingleShort),
	}
	if single != "" {
		cloneOpts.ReferenceName = single
	}
	repo, err := git.PlainClone(dest, false, cloneOpts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "repo: clone failed: %v\n", err)
		return 1
	}
	wt, err := repo.Worktree()
	if err != nil {
		fmt.Fprintf(os.Stderr, "repo: %v\n", err)
		return 1
	}
	if ref != "" {
		if isFullSHA(ref) {
			fetchOpts := &git.FetchOptions{Depth: 1}
			fetchOpts.RefSpecs = []config.RefSpec{config.RefSpec("+" + ref + ":" + ref)}
			_ = repo.Fetch(fetchOpts)
			if err := wt.Checkout(&git.CheckoutOptions{Hash: plumbing.NewHash(ref)}); err != nil {
				fmt.Fprintf(os.Stderr, "repo: checkout %s failed: %v\n", ref, err)
				return 1
			}
		} else if single.IsTag() {
			branch := plumbing.NewBranchReferenceName("tag_" + name + "_" + ref)
			if err := wt.Checkout(&git.CheckoutOptions{Branch: branch, Create: true}); err != nil {
				fmt.Fprintf(os.Stderr, "repo: checkout %s failed: %v\n", ref, err)
				return 1
			}
		}
	}
	subs, err := wt.Submodules()
	if err == nil {
		if uerr := subs.Update(&git.SubmoduleUpdateOptions{Init: true, RecurseSubmodules: git.DefaultSubmoduleRecursionDepth, Depth: 1}); uerr != nil {
			fmt.Fprintf(os.Stderr, "repo: shallow submodule update failed, retrying full: %v\n", uerr)
			if uerr := subs.Update(&git.SubmoduleUpdateOptions{Init: true, RecurseSubmodules: git.DefaultSubmoduleRecursionDepth}); uerr != nil {
				fmt.Fprintf(os.Stderr, "repo: submodule update: %v\n", uerr)
			}
		}
	}
	headSHA, shortSHA := "", ""
	if head, err := repo.Head(); err == nil {
		headSHA = head.Hash().String()
		shortSHA = headSHA
		if len(shortSHA) > 12 {
			shortSHA = shortSHA[:12]
		}
	}
	isTagRef := ref != "" && !isFullSHA(ref) && single.IsTag()
	refKind := "branch"
	switch {
	case ref == "":
		refKind = "default"
	case isFullSHA(ref):
		refKind = "commit"
	case isTagRef:
		refKind = "tag"
	}
	resolvedVersion := shortSHA
	if isTagRef {
		resolvedVersion = ref
	}
	if resolvedVersion == "" {
		resolvedVersion = ref
	}

	repoLogClone(ref, refKind, shortSHA, pos[0])
	stageGoSum(dest)

	upper := strings.ToUpper(name)
	fmt.Printf("export GIT_REPO_SRC=%q\n", dest)
	fmt.Printf("export GIT_REPO_SRC_%s=%q\n", upper, dest)
	if headSHA != "" {
		fmt.Printf("export GIT_REPO_COMMIT=%q\n", headSHA)
		fmt.Printf("export GIT_REPO_VERSION=%q\n", resolvedVersion)
		fmt.Printf("export GIT_REPO_SRC_%s_COMMIT=%q\n", upper, headSHA)
		fmt.Printf("export GIT_REPO_SRC_%s_VERSION=%q\n", upper, resolvedVersion)
	}

	if versionOut != nil && *versionOut != "" {
		outPath := *versionOut
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "repo: version-out dir %s: %v\n", outPath, err)
			return 1
		}
		if err := os.WriteFile(outPath, []byte(resolvedVersion+"\n"), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "repo: version-out %s: %v\n", outPath, err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "repo: %s resolved to %s (written %s)\n", pos[0], resolvedVersion, outPath)
	}
	return 0
}

func stageGoSum(dest string) {
	image := os.Getenv("IMAGE_NAME")
	if image == "" {
		return
	}
	src := filepath.Join(dest, "go.sum")
	if _, err := os.Stat(src); err != nil {
		return
	}
	dir := "/container/build/go.sum.d"
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		return
	}
	dst := filepath.Join(dir, filepath.Base(dest)+".sum")
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		return
	}
	fmt.Fprintf(os.Stderr, "repo: staged go.sum to %s\n", dst)
}

func repoListRefs(url string) (heads, tags []string, err error) {
	st := memory.NewStorage()
	remote, err := git.Init(st, nil)
	_ = remote
	if err != nil {
		return nil, nil, err
	}
	r := git.NewRemote(st, &config.RemoteConfig{Name: "origin", URLs: []string{url}})
	refs, err := r.List(&git.ListOptions{})
	if err != nil {
		return nil, nil, err
	}
	for _, ref := range refs {
		name := ref.Name().String()
		if strings.HasPrefix(name, "refs/heads/") {
			heads = append(heads, strings.TrimPrefix(name, "refs/heads/"))
		} else if strings.HasPrefix(name, "refs/tags/") && !strings.HasSuffix(name, "^{}") {
			tags = append(tags, strings.TrimPrefix(name, "refs/tags/"))
		}
	}
	return heads, tags, nil
}
