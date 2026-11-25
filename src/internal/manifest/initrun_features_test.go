// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package manifest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nfrastack/nfx/internal/license"
)

func testRunner(ent license.Entitlements) *initRunner {
	return &initRunner{
		cur:  map[string]string{},
		ent:  ent,
		opts: InitOptions{Env: map[string]string{}},
	}
}

func granted(features ...string) license.Entitlements {
	e := license.Entitlements{Advanced: true, Features: map[string]bool{}}
	for _, f := range features {
		e.Features[f] = true
	}
	return e
}

func denied() license.Entitlements {
	return license.Entitlements{Features: map[string]bool{}}
}

func TestCustomFilesGated(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := &InitStep{ID: "copy", Op: "custom_files", Fields: map[string]string{"src": src, "dest": dst}}

	if err := testRunner(denied()).opCopy(st, map[string]string{}); err != nil {
		t.Fatalf("denied custom_files must not error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "a.txt")); err == nil {
		t.Fatal("custom_files copied without the feature")
	}

	if err := testRunner(granted(string(license.FeatureCustomFiles))).opCopy(st, map[string]string{}); err != nil {
		t.Fatalf("granted custom_files: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "a.txt")); err != nil {
		t.Fatalf("custom_files did not copy with the feature: %v", err)
	}
}

func TestCustomScriptsGated(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "ran")
	script := "#!/bin/sh\ntouch " + marker + "\n"
	if err := os.WriteFile(filepath.Join(dir, "10-test"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	st := &InitStep{ID: "scripts", Op: "custom_scripts", Fields: map[string]string{"dir": dir}}

	if err := testRunner(denied()).opRunScripts(st, map[string]string{}); err != nil {
		t.Fatalf("denied custom_scripts must not error: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("custom_scripts ran without the feature")
	}

	if err := testRunner(granted(string(license.FeatureCustomScripts))).opRunScripts(st, map[string]string{}); err != nil {
		t.Fatalf("granted custom_scripts: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("custom_scripts did not run with the feature: %v", err)
	}
}
