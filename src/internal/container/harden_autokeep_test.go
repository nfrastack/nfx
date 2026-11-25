// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package container

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const autokeepNFX = `
[func.certs.body.issue]
op = exec
command = openssl req -x509 -nodes -days 365 -keyout key.pem -out cert.pem
`

func autokeepRoot(t *testing.T, runtimeFile, runtimeContent string) string {
	t.Helper()
	root := t.TempDir()
	if runtimeFile != "" {
		full := filepath.Join(root, filepath.FromSlash(runtimeFile))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(runtimeContent), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "etc", "apk"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc", "apk", "world"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func autokeepOptions(root string, env map[string]string, deleted *[]string) Options {
	return Options{
		Root: root,
		Env:  env,
		LookPath: func(string) (string, error) {
			return "/sbin/apk", nil
		},
		ApkFileList: func(pkg string) ([]string, error) {
			if pkg == "openssl" {
				return []string{
					"openssl-3.5.0-r0 contains:",
					"usr/bin/openssl",
					"etc/ssl/openssl.cnf",
				}, nil
			}
			return nil, nil
		},
		ApkDel: func(pkgs []string) error {
			*deleted = append(*deleted, pkgs...)
			return nil
		},
		Log: func(string, ...any) {},
	}
}

func containsPkg(pkgs []string, want string) bool {
	for _, p := range pkgs {
		if p == want {
			return true
		}
	}
	return false
}

func TestAutoKeepRescuesReferencedBinary(t *testing.T) {
	root := autokeepRoot(t, "container/functions/10-app.nfx", autokeepNFX)
	var deleted []string
	opts := autokeepOptions(root, map[string]string{}, &deleted)

	if err := Harden(opts); err != nil {
		t.Fatalf("Harden: %v", err)
	}
	sort.Strings(deleted)
	if containsPkg(deleted, "openssl") {
		t.Fatalf("openssl should be auto-kept, deleted=%v", deleted)
	}
	if !containsPkg(deleted, "nano") {
		t.Fatalf("nano should still be stripped, deleted=%v", deleted)
	}
}

func TestAutoKeepDisabledByEnv(t *testing.T) {
	root := autokeepRoot(t, "container/functions/10-app.nfx", autokeepNFX)
	var deleted []string
	opts := autokeepOptions(root, map[string]string{
		"CONTAINER_HARDEN_AUTOKEEP": "FALSE",
	}, &deleted)

	if err := Harden(opts); err != nil {
		t.Fatalf("Harden: %v", err)
	}
	if !containsPkg(deleted, "openssl") {
		t.Fatalf("openssl should be stripped when auto-keep disabled, deleted=%v", deleted)
	}
}

func TestAutoKeepDisabledByManifest(t *testing.T) {
	root := autokeepRoot(t, "container/functions/10-app.nfx", autokeepNFX)
	rules := "[harden]\nmanifest_version = 1\nauto_keep = false\n"
	dir := filepath.Join(root, "container", "build", "nfrastack_app")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "build-rules"), []byte(rules), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "container", "build", "build.log"),
		[]byte("x|IMAGE: nfrastack/app\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var deleted []string
	opts := autokeepOptions(root, map[string]string{}, &deleted)
	if err := Harden(opts); err != nil {
		t.Fatalf("Harden: %v", err)
	}
	if !containsPkg(deleted, "openssl") {
		t.Fatalf("openssl should be stripped when manifest disables auto_keep, deleted=%v", deleted)
	}
}

func TestAutoKeepExplicitManifestRemoveWins(t *testing.T) {
	root := autokeepRoot(t, "container/functions/10-app.nfx", autokeepNFX)
	rules := "[harden]\nmanifest_version = 1\nremove_packages = openssl\n"
	dir := filepath.Join(root, "container", "build", "nfrastack_app")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "build-rules"), []byte(rules), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "container", "build", "build.log"),
		[]byte("x|IMAGE: nfrastack/app\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var deleted []string
	opts := autokeepOptions(root, map[string]string{}, &deleted)
	if err := Harden(opts); err != nil {
		t.Fatalf("Harden: %v", err)
	}
	if !containsPkg(deleted, "openssl") {
		t.Fatalf("explicit manifest remove_packages must win, deleted=%v", deleted)
	}
}

func TestAutoKeepIgnoresBuildMetadata(t *testing.T) {
	root := autokeepRoot(t, "", "")
	logDir := filepath.Join(root, "container", "build", "nfrastack_app")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logDir, "build.log"),
		[]byte("apk add openssl-3.5.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var deleted []string
	opts := autokeepOptions(root, map[string]string{}, &deleted)
	if err := Harden(opts); err != nil {
		t.Fatalf("Harden: %v", err)
	}
	if !containsPkg(deleted, "openssl") {
		t.Fatalf("build metadata mentions must not auto-keep openssl, deleted=%v", deleted)
	}
}

func TestScanRuntimeReferencesBoundaries(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "container", "functions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := strings.Join([]string{
		"command = openssl genrsa",
		"command = /usr/bin/openssl req",
		"# openssl.cnf is a config file name, still a safe keep if matched",
		"command = nano editor",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, "x.nfx"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	o := &Options{Root: root, Log: func(string, ...any) {}}
	found := o.scanRuntimeReferences([]string{"openssl", "nano", "curl"})
	if !found["openssl"] || !found["nano"] {
		t.Fatalf("expected openssl and nano referenced, got %v", found)
	}
	if found["curl"] {
		t.Fatalf("curl should not be referenced, got %v", found)
	}
}
