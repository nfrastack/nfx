// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package manifest

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// mintTestLicense builds a payload.signature artifact for keyID signed by
// priv, bound to tool (empty tool = generic license). Mirrors the wire
// format verified by internal/license.
func mintTestLicense(t *testing.T, priv ed25519.PrivateKey, keyID, tool string) string {
	t.Helper()
	payload := fmt.Sprintf(`{"format":1,"key_id":%q,"tool":%q,"expires_at":%q,"tier":"pro","features":[]}`,
		keyID, tool, time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339))
	sig := ed25519.Sign(priv, []byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." +
		base64.RawURLEncoding.EncodeToString(sig)
}

// advFixture writes defaults + a .advanced companion that must only load
// when entitled, and returns the defaults dir.
func advFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "defaults"),
		[]byte("MYAPP_FOO=bar\nget_defaults_advanced\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "_defaults")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "defaults.advanced"),
		[]byte("MYAPP_SECRET=topsecret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func clearLicenseEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"NFX_LICENSE_KEYS_FILE", "CONTAINER_LICENSE_FILE", "CONTAINER_LICENSE_CODE"} {
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	// Pin: ambient IMAGE_NAME must not leak product scope into tests.
	t.Setenv("IMAGE_NAME", "")
}

// Keys configured but nothing verifies: the .advanced companion must be
// skipped and advanced must stay off.
func TestAdvancedCompanionLockedDown(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NFX_LICENSE_KEYS", `{"k1":"`+hex.EncodeToString(pub)+`"}`)
	clearLicenseEnv(t)

	env := map[string]string{}
	warns, _, advanced := LoadDefaultsDirs([]string{advFixture(t)}, env)
	if advanced {
		t.Fatal("advanced reported without a valid license")
	}
	if env["MYAPP_FOO"] != "bar" {
		t.Fatalf("plain defaults not loaded: %v", env)
	}
	if v, ok := env["MYAPP_SECRET"]; ok {
		t.Fatalf("advanced companion loaded without license: %q", v)
	}
	joined := strings.Join(warns, "\n")
	if !strings.Contains(joined, "no valid license found") {
		t.Fatalf("expected license warning, got: %v", warns)
	}
}

// Keys configured plus a valid license: the companion loads and advanced
// turns on.
func TestAdvancedCompanionLicensed(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NFX_LICENSE_KEYS", `{"k1":"`+hex.EncodeToString(pub)+`"}`)
	t.Setenv("IMAGE_NAME", "")
	t.Setenv("CONTAINER_LICENSE_CODE", mintTestLicense(t, priv, "k1", ""))
	os.Unsetenv("NFX_LICENSE_KEYS_FILE")
	os.Unsetenv("CONTAINER_LICENSE_FILE")

	env := map[string]string{}
	_, _, advanced := LoadDefaultsDirs([]string{advFixture(t)}, env)
	if !advanced {
		t.Fatal("advanced not reported with a valid license")
	}
	if env["MYAPP_SECRET"] != "topsecret" {
		t.Fatalf("advanced companion not loaded with license: %v", env)
	}
}

// A license bound to another product must not unlock this image; the same
// license must unlock the image it names. Product comes from IMAGE_NAME.
func TestAdvancedCompanionProductScoped(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NFX_LICENSE_KEYS", `{"k1":"`+hex.EncodeToString(pub)+`"}`)
	t.Setenv("CONTAINER_LICENSE_CODE", mintTestLicense(t, priv, "k1", "nginx"))
	os.Unsetenv("NFX_LICENSE_KEYS_FILE")
	os.Unsetenv("CONTAINER_LICENSE_FILE")

	dir := advFixture(t)

	t.Setenv("IMAGE_NAME", "nfrastack/redis")
	env := map[string]string{}
	warns, _, advanced := LoadDefaultsDirs([]string{dir}, env)
	if advanced {
		t.Fatal("advanced reported for a license bound to another product")
	}
	if _, ok := env["MYAPP_SECRET"]; ok {
		t.Fatal("companion loaded for a license bound to another product")
	}
	joined := strings.Join(warns, "\n")
	if !strings.Contains(joined, `no license grants product "redis"`) {
		t.Fatalf("expected product-mismatch warning, got: %v", warns)
	}

	t.Setenv("IMAGE_NAME", "nfrastack/nginx")
	env = map[string]string{}
	_, _, advanced = LoadDefaultsDirs([]string{dir}, env)
	if !advanced {
		t.Fatal("advanced not reported for the licensed product")
	}
	if env["MYAPP_SECRET"] != "topsecret" {
		t.Fatalf("companion not loaded for the licensed product: %v", env)
	}
}

// No keys at all (community/dev builds): no valid license, so the
// companion is skipped and advanced stays off. Plain defaults still load.
func TestAdvancedCompanionNoLicense(t *testing.T) {
	t.Setenv("NFX_LICENSE_KEYS", "")
	clearLicenseEnv(t)

	env := map[string]string{}
	_, _, advanced := LoadDefaultsDirs([]string{advFixture(t)}, env)
	if advanced {
		t.Fatal("advanced reported without any license keys")
	}
	if env["MYAPP_FOO"] != "bar" {
		t.Fatalf("plain defaults not loaded: %v", env)
	}
	if v, ok := env["MYAPP_SECRET"]; ok {
		t.Fatalf("advanced companion loaded without a license: %q", v)
	}
}
