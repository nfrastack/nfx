// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func init() {
	register("changelog", "show latest CHANGELOG entry for the running image", "", runChangelog)
}

func runChangelog(args []string) int {
	if len(args) > 0 && args[0] == "list" {
		return runChangelogList()
	}
	image := strings.TrimSpace(os.Getenv("IMAGE_NAME"))
	path := findChangelog(image, os.Getenv("IMAGE_REPO_URL"))
	if image == "" || path == "" {
		fmt.Println("** Sorry - I do not know what image this is. Check if there are changelogs in /container/build")
		return 0
	}
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Printf("** Sorry - cannot read %s: %v\n", path, err)
		return 1
	}
	fmt.Printf("** Showing the most recent version entry changelog for %s - See more at /container/build\n", image)
	inSection := false
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "##") {
			if inSection {
				break
			}
			inSection = true
		}
		if inSection {
			fmt.Println(line)
		}
	}
	return 0
}

func runChangelogList() int {
	matches, _ := filepath.Glob("/container/build/*/CHANGELOG.md")
	type entry struct {
		path string
		when time.Time
	}
	var found []entry
	for _, p := range matches {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			found = append(found, entry{path: p, when: st.ModTime()})
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].when.Before(found[j].when) })
	for _, e := range found {
		data, err := os.ReadFile(e.path)
		if err != nil {
			continue
		}
		ver := ""
		if line, _, _ := strings.Cut(string(data), "\n"); line != "" {
				if f := strings.Fields(line); len(f) >= 2 {
					ver = f[1]
				}
			}
		fmt.Printf("Image: %s %s\n", filepath.Base(filepath.Dir(e.path)), ver)
	}
	return 0
}
