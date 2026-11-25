// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// license verification only (never mints).
// syntax: <base64url(payload)>.<base64url(sig)>, ed25519

package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
)

func init() {
	register("license", "license tools: show, check", "", runLicense)
}

type licenseCustomer struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	OrgID string `json:"org_id,omitempty"`
}

type licenseContact struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
	Role  string `json:"role,omitempty"`
}

type licenseLimits struct {
	MaxJobs      *int `json:"max_jobs,omitempty"`
	MaxInstances *int `json:"max_instances,omitempty"`
}

type licenseDoc struct {
	Format       int              `json:"format"`
	KeyID        string           `json:"key_id"`
	LicenseID    string           `json:"license_id,omitempty"`
	IssuedAt     string           `json:"issued_at,omitempty"`
	NotBefore    string           `json:"not_before,omitempty"`
	ExpiresAt    string           `json:"expires_at"`
	Customer     licenseCustomer  `json:"customer"`
	Tier         string           `json:"tier"`
	Features     []string         `json:"features"`
	Tool         string           `json:"tool,omitempty"`
	LicenseClass string           `json:"license_class,omitempty"`
	Contacts     []licenseContact `json:"contacts,omitempty"`
	Limits       *licenseLimits   `json:"limits,omitempty"`
	RenewalOf    string           `json:"renewal_of,omitempty"`
	Revoked      bool             `json:"revoked,omitempty"`
}

func runLicense(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "license: show|check")
		return 2
	}
	switch args[0] {
	case "show":
		return runLicenseShow(args[1:])
	case "check":
		return runLicenseCheck(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "license: unknown subcommand %q\n", args[0])
		return 2
	}
}

func licenseKeys() (map[string][]byte, error) {
	if p := strings.TrimSpace(os.Getenv("NFX_LICENSE_KEYS_FILE")); p != "" {
		return loadLicenseKeys(p)
	}
	if raw := strings.TrimSpace(os.Getenv("NFX_LICENSE_KEYS")); raw != "" {
		return parseLicenseKeys([]byte(raw))
	}
	return nil, fmt.Errorf("no keys: set NFX_LICENSE_KEYS_FILE or NFX_LICENSE_KEYS")
}

func loadLicenseKeys(path string) (map[string][]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseLicenseKeys(raw)
}

func parseLicenseKeys(raw []byte) (map[string][]byte, error) {
	var hexMap map[string]string
	if err := json.Unmarshal(raw, &hexMap); err != nil {
		return nil, fmt.Errorf("keys must be JSON {\"key_id\": \"hex-pubkey\"}: %v", err)
	}
	out := make(map[string][]byte, len(hexMap))
	for id, h := range hexMap {
		h = strings.TrimSpace(h)
		pub, err := hex.DecodeString(h)
		if err != nil || len(pub) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("key %q: bad ed25519 hex pubkey", id)
		}
		out[id] = pub
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no keys configured")
	}
	return out, nil
}

func licenseCandidates() []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	add(os.Getenv("CONTAINER_LICENSE_FILE"))
	add("/license/key")
	add("/run/secrets/license")
	add("./license.key")
	return out
}

func loadLicenseArtifact(override string) (payload, sig []byte, source string, err error) {
	if override != "" {
		raw, rerr := os.ReadFile(override)
		if rerr != nil {
			return nil, nil, "", rerr
		}
		payload, sig, err = splitLicenseArtifact(strings.TrimSpace(string(raw)))
		return payload, sig, override, err
	}
	if code := strings.TrimSpace(os.Getenv("CONTAINER_LICENSE_CODE")); code != "" {
		payload, sig, err = splitLicenseArtifact(code)
		if err == nil {
			return payload, sig, "env:CONTAINER_LICENSE_CODE", nil
		}
	}
	for _, p := range licenseCandidates() {
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			continue
		}
		payload, sig, err = splitLicenseArtifact(strings.TrimSpace(string(raw)))
		if err != nil {
			return nil, nil, "", fmt.Errorf("%s: %v", p, err)
		}
		return payload, sig, p, nil
	}
	return nil, nil, "", fmt.Errorf("no license found (files %s or $CONTAINER_LICENSE_CODE)", strings.Join(licenseCandidates(), ", "))
}

func decodeLicenseB64(s string) ([]byte, error) {
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.StdEncoding.DecodeString(s)
}

func splitLicenseArtifact(raw string) (payload, sig []byte, err error) {
	i := strings.LastIndexByte(raw, '.')
	if i <= 0 || i == len(raw)-1 {
		return nil, nil, fmt.Errorf("malformed license: expected payload.signature")
	}
	if payload, err = decodeLicenseB64(raw[:i]); err != nil {
		return nil, nil, fmt.Errorf("malformed license payload: %v", err)
	}
	if sig, err = decodeLicenseB64(raw[i+1:]); err != nil {
		return nil, nil, fmt.Errorf("malformed license signature: %v", err)
	}
	return payload, sig, nil
}

type verifiedLicense struct {
	doc     licenseDoc
	source  string
	payload []byte
}

func verifyLicenseFile(override, expectTool string, keys map[string][]byte) (*verifiedLicense, error) {
	payload, sig, source, err := loadLicenseArtifact(override)
	if err != nil {
		return nil, err
	}
	var doc licenseDoc
	if err := json.Unmarshal(payload, &doc); err != nil {
		return nil, fmt.Errorf("license payload: %v", err)
	}
	if doc.Format != 1 {
		return nil, fmt.Errorf("unsupported license format %d", doc.Format)
	}
	if doc.KeyID == "" {
		return nil, fmt.Errorf("license missing key_id")
	}
	pub, ok := keys[doc.KeyID]
	if !ok {
		return nil, fmt.Errorf("unknown signing key %q", doc.KeyID)
	}
	if !ed25519.Verify(pub, payload, sig) {
		return nil, fmt.Errorf("signature verification failed")
	}
	now := time.Now().UTC()
	if doc.NotBefore != "" {
		if t, err := time.Parse(time.RFC3339, doc.NotBefore); err == nil && now.Before(t) {
			return nil, fmt.Errorf("license not yet valid (valid from %s)", doc.NotBefore)
		}
	}
	if doc.ExpiresAt == "" {
		return nil, fmt.Errorf("license missing expiry")
	}
	exp, err := time.Parse(time.RFC3339, doc.ExpiresAt)
	if err != nil {
		return nil, fmt.Errorf("license expiry: %v", err)
	}
	if now.After(exp) {
		return nil, fmt.Errorf("license expired %s", doc.ExpiresAt)
	}
	if doc.Revoked {
		return nil, fmt.Errorf("license revoked")
	}
	if expectTool != "" && doc.Tool != "" && doc.Tool != expectTool {
		return nil, fmt.Errorf("license is for %q, not %q", doc.Tool, expectTool)
	}
	return &verifiedLicense{doc: doc, source: source, payload: payload}, nil
}

func licenseHas(doc *licenseDoc, feature string) bool {
	if feature == "" {
		return true
	}
	want := strings.ToLower(strings.TrimSpace(feature))
	for _, f := range doc.Features {
		f = strings.ToLower(strings.TrimSpace(f))
		if f == "*" || f == want {
			return true
		}
	}
	switch strings.ToLower(strings.TrimSpace(doc.Tier)) {
	case "enterprise", "unlimited":
		return true
	}
	return false
}

func printLicense(v *verifiedLicense) {
	d := v.doc
	fmt.Printf("customer: %s <%s>\n", d.Customer.Name, d.Customer.Email)
	if d.Customer.OrgID != "" {
		fmt.Printf("org: %s\n", d.Customer.OrgID)
	}
	fmt.Printf("tier: %s\n", d.Tier)
	fmt.Printf("tool: %s\n", d.Tool)
	fmt.Printf("key: %s", d.KeyID)
	if d.LicenseID != "" {
		fmt.Printf(" license: %s", d.LicenseID)
	}
	fmt.Println()
	fmt.Printf("features: %s\n", strings.Join(d.Features, ","))
	if d.Limits != nil {
		parts := []string{}
		if d.Limits.MaxJobs != nil {
			parts = append(parts, fmt.Sprintf("max_jobs=%d", *d.Limits.MaxJobs))
		}
		if d.Limits.MaxInstances != nil {
			parts = append(parts, fmt.Sprintf("max_instances=%d", *d.Limits.MaxInstances))
		}
		if len(parts) > 0 {
			fmt.Printf("limits: %s\n", strings.Join(parts, " "))
		}
	}
	exp, _ := time.Parse(time.RFC3339, d.ExpiresAt)
	days := int(time.Until(exp).Hours() / 24)
	fmt.Printf("expires: %s (%d days left)\n", d.ExpiresAt, days)
	fmt.Printf("source: %s\n", v.source)
}

func runLicenseShow(args []string) int {
	fs := flag.NewFlagSet("license show", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	file := fs.String("file", "", "read this license instead of resolving")
	keysFile := fs.String("keys", "", "JSON key map file (else $NFX_LICENSE_KEYS_FILE / $NFX_LICENSE_KEYS)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	keys, err := licenseKeysFromFlag(*keysFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "license: %v\n", err)
		return 1
	}
	v, err := verifyLicenseFile(*file, "", keys)
	if err != nil {
		fmt.Fprintf(os.Stderr, "license: invalid: %v\n", err)
		return 1
	}
	printLicense(v)
	return 0
}

func licenseKeysFromFlag(path string) (map[string][]byte, error) {
	if strings.TrimSpace(path) != "" {
		return loadLicenseKeys(path)
	}
	return licenseKeys()
}

func runLicenseCheck(args []string) int {
	fs := flag.NewFlagSet("license check", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	file := fs.String("file", "", "read this license instead of resolving")
	keysFile := fs.String("keys", "", "JSON key map file (else $NFX_LICENSE_KEYS_FILE / $NFX_LICENSE_KEYS)")
	tool := fs.String("tool", "", "require license tool to match (default: $IMAGE_NAME basename)")
	warnDays := fs.Int("warn-days", 30, "exit 2 when expiring within this many days")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	feature := ""
	if fs.NArg() > 0 {
		feature = fs.Arg(0)
	}
	expect := strings.TrimSpace(*tool)
	if expect == "" {
		if img := strings.TrimSpace(os.Getenv("IMAGE_NAME")); img != "" {
			parts := strings.Split(img, "/")
			expect = parts[len(parts)-1]
		}
	}
	keys, err := licenseKeysFromFlag(*keysFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "license: %v\n", err)
		return 1
	}
	v, err := verifyLicenseFile(*file, expect, keys)
	if err != nil {
		fmt.Fprintf(os.Stderr, "license: invalid: %v\n", err)
		return 1
	}
	if !licenseHas(&v.doc, feature) {
		if feature == "" {
			fmt.Fprintln(os.Stderr, "license: invalid")
			return 1
		}
		fmt.Fprintf(os.Stderr, "license: feature %q not granted (tier %q)\n", feature, v.doc.Tier)
		return 1
	}
	exp, _ := time.Parse(time.RFC3339, v.doc.ExpiresAt)
	left := time.Until(exp)
	if feature == "" {
		fmt.Printf("license: valid (tier %s)\n", v.doc.Tier)
	} else {
		fmt.Printf("license: feature %q granted (tier %s)\n", feature, v.doc.Tier)
	}
	if left < time.Duration(*warnDays)*24*time.Hour {
		fmt.Fprintf(os.Stderr, "license: expiring within %d days\n", *warnDays)
		return 2
	}
	return 0
}
