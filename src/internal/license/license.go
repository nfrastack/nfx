// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package license

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var BakedKeysJSON string

var warnedOnce = struct {
	sync.Mutex
	seen map[string]bool
}{seen: map[string]bool{}}

func dedupeWarns(warns []string) []string {
	warnedOnce.Lock()
	defer warnedOnce.Unlock()
	out := warns[:0]
	for _, w := range warns {
		if !warnedOnce.seen[w] {
			warnedOnce.seen[w] = true
			out = append(out, w)
		}
	}
	return out
}

type Customer struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	OrgID string `json:"org_id,omitempty"`
}

type Contact struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
	Role  string `json:"role,omitempty"`
}

type Limits struct {
	MaxJobs      *int `json:"max_jobs,omitempty"`
	MaxInstances *int `json:"max_instances,omitempty"`
}

type Doc struct {
	Format       int       `json:"format"`
	KeyID        string    `json:"key_id"`
	LicenseID    string    `json:"license_id,omitempty"`
	IssuedAt     string    `json:"issued_at,omitempty"`
	NotBefore    string    `json:"not_before,omitempty"`
	ExpiresAt    string    `json:"expires_at"`
	Customer     Customer  `json:"customer"`
	Tier         string    `json:"tier"`
	Features     []string  `json:"features"`
	Tool         string    `json:"tool,omitempty"`
	LicenseClass string    `json:"license_class,omitempty"`
	Contacts     []Contact `json:"contacts,omitempty"`
	Limits       *Limits   `json:"limits,omitempty"`
	RenewalOf    string    `json:"renewal_of,omitempty"`
	Revoked      bool      `json:"revoked,omitempty"`
}

type Verified struct {
	Doc     Doc
	Source  string
	Payload []byte
}

type Entitlements struct {
	Advanced   bool
	Features   map[string]bool
	TiersSeen  []string
	Sources    []string
	AnyLicense bool
}

func TrustStore() (map[string][]byte, error) {
	out := map[string][]byte{}
	if raw := strings.TrimSpace(BakedKeysJSON); raw != "" {
		m, err := ParseKeys([]byte(raw))
		if err != nil {
			return nil, fmt.Errorf("baked license keys: %v", err)
		}
		for k, v := range m {
			out[k] = v
		}
	}
	if p := strings.TrimSpace(os.Getenv("NFX_LICENSE_KEYS_FILE")); p != "" {
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("license keys file %s: %v", p, err)
		}
		m, err := ParseKeys(raw)
		if err != nil {
			return nil, fmt.Errorf("license keys file %s: %v", p, err)
		}
		for k, v := range m {
			out[k] = v
		}
		return out, nil
	}
	if raw := strings.TrimSpace(os.Getenv("NFX_LICENSE_KEYS")); raw != "" {
		m, err := ParseKeys([]byte(raw))
		if err != nil {
			return nil, fmt.Errorf("NFX_LICENSE_KEYS: %v", err)
		}
		for k, v := range m {
			out[k] = v
		}
		return out, nil
	}
	if len(out) == 0 {
		return nil, errNoKeys
	}
	return out, nil
}

var errNoKeys = fmt.Errorf("no keys: set BakedKeysJSON at link time or NFX_LICENSE_KEYS_FILE / NFX_LICENSE_KEYS")

func HasKeys() bool {
	_, err := TrustStore()
	return err == nil
}

func ParseKeys(raw []byte) (map[string][]byte, error) {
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

func Candidates() []string {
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
	for _, e := range strings.Split(os.Getenv("CONTAINER_LICENSE_PATH"), ",") {
		add(e)
	}
	add("/license/key")
	add("/run/secrets/license")
	add("./license.key")
	add("/license")
	return out
}

func splitArtifact(raw string) (payload, sig []byte, err error) {
	raw = strings.TrimSpace(raw)
	i := strings.LastIndexByte(raw, '.')
	if i <= 0 || i == len(raw)-1 {
		return nil, nil, fmt.Errorf("malformed license: expected payload.signature")
	}
	if payload, err = decodeB64(raw[:i]); err != nil {
		return nil, nil, fmt.Errorf("malformed license payload: %v", err)
	}
	if sig, err = decodeB64(raw[i+1:]); err != nil {
		return nil, nil, fmt.Errorf("malformed license signature: %v", err)
	}
	return payload, sig, nil
}

func decodeB64(s string) ([]byte, error) {
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.StdEncoding.DecodeString(s)
}

func VerifyDoc(payload, sig []byte, keys map[string][]byte) (*Verified, error) {
	var doc Doc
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
	return &Verified{Doc: doc, Payload: payload}, nil
}

func Grants(doc *Doc, tool, feature string) bool {
	if tool != "" && doc.Tool != "" && !grantsProduct(doc.Tool, tool) {
		return false
	}
	return HasFeature(doc, feature)
}

func grantsProduct(licensed, want string) bool {
	want = normalizeProduct(want)
	for _, p := range ProductLineage(licensed) {
		if p == want {
			return true
		}
	}
	return false
}

func normalizeProduct(p string) string {
	return ProductSlugFromImage(p)
}

func ProductLineage(product string) []string {
	p := normalizeProduct(product)
	if p == "" {
		return nil
	}
	out := []string{p}
	for i := strings.LastIndexByte(p, '-'); i > 0; i = strings.LastIndexByte(p[:i], '-') {
		out = append(out, p[:i])
	}
	if p != "base" {
		for _, a := range out {
			if a == "base" {
				return out
			}
		}
		out = append(out, "base")
	}
	return out
}

func HasFeature(doc *Doc, feature string) bool {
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

func LoadBundleWithKeys(keys map[string][]byte, extraPaths ...string) (verified []*Verified, warns []string) {
	seen := map[string]bool{}
	var raws []struct {
		raw    string
		source string
	}
	addRaw := func(raw, source string) {
		raw = strings.TrimSpace(raw)
		if raw == "" || seen[raw] {
			return
		}
		seen[raw] = true
		raws = append(raws, struct {
			raw    string
			source string
		}{raw, source})
	}
	for _, p := range extraPaths {
		fi, serr := os.Stat(p)
		if serr != nil {
			warns = append(warns, fmt.Sprintf("license %s: %v", p, serr))
			continue
		}
		if fi.IsDir() {
			entries, derr := os.ReadDir(p)
			if derr != nil {
				warns = append(warns, fmt.Sprintf("license dir %s: %v", p, derr))
				continue
			}
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(e.Name(), ".lic") {
					names = append(names, e.Name())
				}
			}
			sort.Strings(names)
			for _, n := range names {
				full := filepath.Join(p, n)
				if b, rerr := os.ReadFile(full); rerr == nil {
					addRaw(string(b), full)
				} else {
					warns = append(warns, fmt.Sprintf("license %s: %v", full, rerr))
				}
			}
			continue
		}
		if b, rerr := os.ReadFile(p); rerr == nil {
			addRaw(string(b), p)
		} else {
			warns = append(warns, fmt.Sprintf("license %s: %v", p, rerr))
		}
	}
	if code := strings.TrimSpace(os.Getenv("CONTAINER_LICENSE_CODE")); code != "" {
		addRaw(code, "env:CONTAINER_LICENSE_CODE")
	}
	for _, p := range Candidates() {
		fi, serr := os.Stat(p)
		if serr != nil {
			continue
		}
		if fi.IsDir() {
			entries, derr := os.ReadDir(p)
			if derr != nil {
				warns = append(warns, fmt.Sprintf("license dir %s: %v", p, derr))
				continue
			}
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(e.Name(), ".lic") {
					names = append(names, e.Name())
				}
			}
			sort.Strings(names)
			for _, n := range names {
				full := filepath.Join(p, n)
				if b, rerr := os.ReadFile(full); rerr == nil {
					addRaw(string(b), full)
				} else {
					warns = append(warns, fmt.Sprintf("license %s: %v", full, rerr))
				}
			}
			continue
		}
		if b, rerr := os.ReadFile(p); rerr == nil {
			addRaw(string(b), p)
		}
	}
	for _, r := range raws {
		payload, sig, serr := splitArtifact(r.raw)
		if serr != nil {
			warns = append(warns, fmt.Sprintf("license %s: %v", r.source, serr))
			continue
		}
		v, verr := VerifyDoc(payload, sig, keys)
		if verr != nil {
			warns = append(warns, fmt.Sprintf("license %s invalid: %v", r.source, verr))
			continue
		}
		v.Source = r.source
		verified = append(verified, v)
	}
	return verified, warns
}

func LoadBundle(extraPaths ...string) (verified []*Verified, warns []string, err error) {
	keys, kerr := TrustStore()
	if kerr != nil {
		return nil, nil, kerr
	}
	verified, warns = LoadBundleWithKeys(keys, extraPaths...)
	return verified, warns, nil
}

func LoadOneWithKeys(keys map[string][]byte, path string) (*Verified, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	payload, sig, serr := splitArtifact(string(b))
	if serr != nil {
		return nil, serr
	}
	v, verr := VerifyDoc(payload, sig, keys)
	if verr != nil {
		return nil, verr
	}
	v.Source = path
	return v, nil
}

func ProductSlugFromImage(image string) string {
	s := strings.TrimSpace(image)
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		s = s[i+1:]
	}
	if i := strings.IndexByte(s, ':'); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '@'); i >= 0 {
		s = s[:i]
	}
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "container-")
	return s
}

func ProductFromEnv() string {
	return ProductSlugFromImage(os.Getenv("IMAGE_NAME"))
}

func EntitlementsForProduct(verified []*Verified, product string) Entitlements {
	if strings.TrimSpace(product) == "" {
		return EntitlementsFor(verified)
	}
	kept := make([]*Verified, 0, len(verified))
	for _, v := range verified {
		if v != nil && Grants(&v.Doc, product, "") {
			kept = append(kept, v)
		}
	}
	return EntitlementsFor(kept)
}

func EntitlementsFor(verified []*Verified) Entitlements {
	ent := Entitlements{Features: map[string]bool{}}
	tiers := map[string]bool{}
	for _, v := range verified {
		ent.AnyLicense = true
		ent.Advanced = true
		ent.Sources = append(ent.Sources, v.Source)
		if t := strings.TrimSpace(v.Doc.Tier); t != "" {
			tiers[t] = true
		}
		for _, f := range v.Doc.Features {
			f = strings.ToLower(strings.TrimSpace(f))
			if f != "" {
				ent.Features[f] = true
			}
		}
	}
	for t := range tiers {
		ent.TiersSeen = append(ent.TiersSeen, t)
	}
	sort.Strings(ent.TiersSeen)
	return ent
}

func NoEntitlements() Entitlements {
	return Entitlements{Features: map[string]bool{}}
}

func LoadEntitlementsFor(product string) (Entitlements, []string) {
	verified, warns, err := LoadBundle()
	if err != nil {
		if err == errNoKeys {
			return NoEntitlements(), nil
		}
		return NoEntitlements(), dedupeWarns([]string{err.Error()})
	}
	if len(verified) == 0 {
		warns = append(warns, "no valid license found: advanced features disabled")
		return Entitlements{Features: map[string]bool{}}, dedupeWarns(warns)
	}
	ent := EntitlementsForProduct(verified, product)
	if strings.TrimSpace(product) != "" && !ent.AnyLicense {
		warns = append(warns, fmt.Sprintf("no license grants product %q: advanced features disabled", product))
		return Entitlements{Features: map[string]bool{}}, warns
	}
	return ent, dedupeWarns(warns)
}

func LoadEntitlements() (Entitlements, []string) {
	return LoadEntitlementsFor(ProductFromEnv())
}
