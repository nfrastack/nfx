package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
)

func runBuildAssets(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "build assets: src|scripts|clean [paths...] | <dir> [dest]")
		return 2
	}
	switch args[0] {
	case "src":
		return buildAssetsCopy(args[1:])
	case "scripts":
		path := "/build-assets/scripts"
		if len(args) > 1 {
			path = args[1]
		}
		return buildAssetsScripts(path)
	case "clean":
		path := "/build-assets"
		if len(args) > 1 {
			path = args[1]
		}
		return buildAssetsClean(path)
	default:
		dest := ""
		if len(args) > 1 {
			dest = args[1]
		}
		return buildAssetsDir(args[0], dest)
	}
}

func buildAssetsCopy(args []string) int {
	var src, dest string
	switch len(args) {
	case 0:
		fmt.Fprintln(os.Stderr, "build assets: no build-asset src destination entered")
		return 0
	case 1:
		src = "/build-assets/src/"
		dest = args[0]
	default:
		src = args[0]
		dest = args[1]
	}
	fi, err := os.Stat(src)
	if err != nil || !fi.IsDir() {
		return 0
	}
	entries, err := os.ReadDir(src)
	if err != nil || len(entries) == 0 {
		return 0
	}
	fmt.Fprintf(os.Stderr, "build assets: copying %s -> %s\n", src, dest)
	if err := os.MkdirAll(dest, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "build assets: mkdir %s: %v\n", dest, err)
		return 1
	}
	if err := runCmd("/", "cp", "-a", src+"/.", dest+"/"); err != nil {
		fmt.Fprintf(os.Stderr, "build assets: copy %s -> %s failed: %v\n", src, dest, err)
		return 1
	}
	return 0
}

func buildAssetsScripts(path string) int {
	fi, err := os.Stat(path)
	if err != nil || !fi.IsDir() {
		return 0
	}
	matches, err := filepath.Glob(filepath.Join(path, "*.sh"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "build assets: scripts glob %s: %v\n", path, err)
		return 1
	}
	sort.Strings(matches)
	for _, script := range matches {
		if st, err := os.Stat(script); err != nil || st.IsDir() {
			continue
		}
		fmt.Fprintf(os.Stderr, "** Applying %s\n", script)
		if err := runCmd("/", "bash", script); err != nil {
			fmt.Fprintf(os.Stderr, "build assets: %s failed: %v\n", script, err)
			return 1
		}
	}
	return 0
}

func buildAssetsDir(dir, dest string) int {
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		return 0
	}
	if entries, err := os.ReadDir(dir); err == nil && len(entries) == 0 {
		return 0
	}
	if _, err := os.Stat(filepath.Join(dir, "package.json")); err == nil {
		fmt.Fprintf(os.Stderr, "build assets: npm ci in %s\n", dir)
		if err := runCmd(dir, "npm", "ci"); err != nil {
			return 1
		}
		fmt.Fprintf(os.Stderr, "build assets: npm run build in %s\n", dir)
		if err := runCmd(dir, "npm", "run", "build"); err != nil {
			fmt.Fprintf(os.Stderr, "build assets: npm run build failed (continuing): %v\n", err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "composer.json")); err == nil {
		fmt.Fprintf(os.Stderr, "build assets: composer install in %s\n", dir)
		if err := runCmd(dir, "composer", "install", "--no-dev", "--no-interaction", "--no-progress"); err != nil {
			return 1
		}
	}
	if dest != "" && dest != dir {
		fmt.Fprintf(os.Stderr, "build assets: sync %s -> %s\n", dir, dest)
		if err := os.MkdirAll(dest, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "build assets: mkdir %s: %v\n", dest, err)
			return 1
		}
		if err := runCmd("/", "cp", "-a", dir+"/.", dest+"/"); err != nil {
			fmt.Fprintf(os.Stderr, "build assets: sync %s -> %s failed: %v\n", dir, dest, err)
			return 1
		}
	}
	return 0
}

func buildAssetsClean(dir string) int {
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintf(os.Stderr, "build assets: clean %s: %v\n", dir, err)
		return 1
	}
	return 0
}

func runCmd(dir, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stdin = nil
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
