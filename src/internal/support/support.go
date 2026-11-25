// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// redacted support bundles: collect config/state/logs as text, scrub secrets and PII, pack into a tar.

package support

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

const (
	MaxFileBytes  = 256 * 1024
	MaxTotalBytes = 10 * 1024 * 1024
)

type FileEntry struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	SHA  string `json:"sha256"`
}

type Redaction struct {
	Counts map[string]int `json:"counts"`
}

func (r *Redaction) bump(k string) {
	if r.Counts == nil {
		r.Counts = map[string]int{}
	}
	r.Counts[k]++
}

type Item struct {
	// Archive path (forward slashes).
	Name string
	// Host path to read; takes precedence over Content.
	Path string
	// Inline content (already text).
	Content string
}

type Meta struct {
	Created    time.Time `json:"created"`
	Hostname   string    `json:"hostname"`
	NfxVersion string    `json:"nfx_version"`
	Image      string    `json:"image"`
	Distro     string    `json:"distro"`
	Variant    string    `json:"variant"`
	Arch       string    `json:"arch"`
	Mode       string    `json:"mode"`
	Redactions int       `json:"redactions"`
	Files      int       `json:"files"`
	TotalBytes int64     `json:"total_bytes"`
	Notes      []string  `json:"notes,omitempty"`
}

var (
	reEmail    = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	reIPv4     = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	reURLInfo  = regexp.MustCompile(`://[^/@\s:]+:[^/@\s]+@`)
	reBearer   = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]+`)
	rePEM      = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`)
	reAKIA     = regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)
	reGH       = regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b|\bgithub_pat_[A-Za-z0-9_]{20,}\b`)
	reSlackTok = regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]+\b`)
	reHomeUser = regexp.MustCompile(`/home/([A-Za-z0-9._-]+)`)
	reLongTok  = regexp.MustCompile(`\b[A-Za-z0-9+/=_-]{32,}\b`)
	reEnvLine  = regexp.MustCompile(`(?m)^([ \t]*(?:export[ \t]+)?)([A-Za-z_][A-Za-z0-9_]*)(\s*=\s*)("[^"]*"|'[^']*'|[^\s#]*)`)
	reSecretKV = regexp.MustCompile(`(?i)(pass(word)?|secret|token|api[_-]?key|private[_-]?key|access[_-]?key|auth|credential|license|identity|salt|signature|jwt|dsn|cookie|session)`)
)

func isSecretKey(k string) bool {
	up := strings.ToUpper(k)
	if strings.HasSuffix(up, "_FILE") {
		return true
	}
	return reSecretKV.MatchString(k)
}

// Redact scrubs secrets/PII from text. It is deliberately conservative:
// key names and hostnames stay visible; values are replaced.
func Redact(s string) (string, Redaction) {
	var r Redaction
	s = rePEM.ReplaceAllStringFunc(s, func(string) string { r.bump("pem"); return "REDACTED" })
	s = reEnvLine.ReplaceAllStringFunc(s, func(m string) string {
		sub := reEnvLine.FindStringSubmatch(m)
		if len(sub) < 5 || !isSecretKey(sub[2]) {
			return m
		}
		r.bump("secret_env")
		return sub[1] + sub[2] + sub[3] + "REDACTED"
	})
	s = reURLInfo.ReplaceAllStringFunc(s, func(string) string { r.bump("url_userinfo"); return "://REDACTED@" })
	s = reBearer.ReplaceAllStringFunc(s, func(m string) string {
		parts := strings.Fields(m)
		r.bump("auth_header")
		if len(parts) == 2 {
			return parts[0] + " REDACTED"
		}
		return "REDACTED"
	})
	s = reAKIA.ReplaceAllStringFunc(s, func(string) string { r.bump("aws_key"); return "REDACTED" })
	s = reGH.ReplaceAllStringFunc(s, func(string) string { r.bump("github_token"); return "REDACTED" })
	s = reSlackTok.ReplaceAllStringFunc(s, func(string) string { r.bump("slack_token"); return "REDACTED" })
	s = reEmail.ReplaceAllStringFunc(s, func(string) string { r.bump("email"); return "<email>" })
	s = reIPv4.ReplaceAllStringFunc(s, func(m string) string {
		// leave version-like numbers alone is not possible reliably; IPs are 4 octets
		r.bump("ip")
		return "<ip>"
	})
	s = reHomeUser.ReplaceAllStringFunc(s, func(m string) string { r.bump("home_user"); return "/home/<user>" })
	return s, r
}

func redactLongTokens(s string) string {
	// Only standalone tokens that look like random secrets: mixed case
	// or hex with digits, and not plain words/paths.
	return reLongTok.ReplaceAllStringFunc(s, func(m string) string {
		if !looksRandom(m) {
			return m
		}
		return "REDACTED"
	})
}

func looksRandom(m string) bool {
	hasDigit, hasLower, hasUpper := false, false, false
	for _, c := range m {
		switch {
		case c >= '0' && c <= '9':
			hasDigit = true
		case c >= 'a' && c <= 'z':
			hasLower = true
		case c >= 'A' && c <= 'Z':
			hasUpper = true
		}
	}
	if hasDigit && hasLower && hasUpper {
		return true
	}
	// long hex string
	if len(m) >= 32 {
		hexOnly := true
		for _, c := range m {
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				hexOnly = false
				break
			}
		}
		if hexOnly && hasDigit {
			return true
		}
	}
	return false
}

func isBinary(data []byte) bool {
	n := 512
	if len(data) < n {
		n = len(data)
	}
	for i := 0; i < n; i++ {
		if data[i] == 0 {
			return true
		}
	}
	return false
}

// WriteBundle writes items (after redaction) plus generated bundle.json
// and README.txt into a tar.zst at outPath. Returns entry list.
func WriteBundle(outPath string, meta Meta, items []Item) ([]FileEntry, Redaction, error) {
	var all Redaction
	total := int64(0)
	var entries []FileEntry
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		return nil, all, err
	}
	tw := tar.NewWriter(zw)

	add := func(name string, data []byte) error {
		if len(data) > MaxFileBytes {
			data = data[:MaxFileBytes]
		}
		if total+int64(len(data)) > MaxTotalBytes {
			return fmt.Errorf("bundle size budget exceeded at %s", name)
		}
		sum := sha256.Sum256(data)
		hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: meta.Created}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
		total += int64(len(data))
		entries = append(entries, FileEntry{Path: name, Size: int64(len(data)), SHA: hex.EncodeToString(sum[:])})
		return nil
	}

	// placeholder entries get replaced after we know the file list;
	// bundle.json is written last but listed in itself via a second pass:
	// we compute entries excluding bundle.json/README first.
	type pending struct {
		name string
		data []byte
	}
	var pend []pending
	for _, it := range items {
		var raw []byte
		var err error
		if it.Path != "" {
			raw, err = os.ReadFile(it.Path)
			if err != nil {
				continue
			}
		} else {
			raw = []byte(it.Content)
		}
		if isBinary(raw) {
			meta.Notes = append(meta.Notes, "skipped binary: "+it.Name)
			continue
		}
		text, red := Redact(string(raw))
		text = redactLongTokens(text)
		for k, v := range red.Counts {
			if all.Counts == nil {
				all.Counts = map[string]int{}
			}
			all.Counts[k] += v
		}
		pend = append(pend, pending{name: it.Name, data: []byte(text)})
	}
	sort.Slice(pend, func(i, j int) bool { return pend[i].name < pend[j].name })

	readme := fmt.Sprintf(`nfx support bundle
==================

Created:          %s
Hostname:         %s
nfx version:      %s
Image:            %s
Distro/variant:   %s / %s (%s)

This bundle was generated inside the container by 'nfx support bundle'
(or the console Support view). Secrets, credentials, email addresses and
IP addresses have been replaced with REDACTED / <email> / <ip> markers.
Key names and configuration structure are preserved so the setup stays
readable. Check the redaction summary in bundle.json before sharing.

To report a problem, open an issue in the image's GitHub repository and
attach this file, or send it to the maintainer privately (see the image
README). Please do not attach unredacted logs.

Files: see bundle.json for the full list (path, size, sha256).
`, meta.Created.Format(time.RFC3339), meta.Hostname, meta.NfxVersion, meta.Image, meta.Distro, meta.Variant, meta.Arch)

	for _, p := range pend {
		if err := add(p.name, p.data); err != nil {
			return nil, all, err
		}
	}
	// bundle.json (entries so far, plus itself + README listed manually)
	meta.Files = len(entries) + 2
	meta.TotalBytes = total
	redTotal := 0
	for _, v := range all.Counts {
		redTotal += v
	}
	meta.Redactions = redTotal
	bj, _ := json.MarshalIndent(struct {
		Meta       Meta           `json:"meta"`
		Redactions map[string]int `json:"redaction_counts"`
		Files      []FileEntry    `json:"files"`
	}{meta, all.Counts, entries}, "", "  ")
	if err := add("bundle.json", append(bj, '\n')); err != nil {
		return nil, all, err
	}
	if err := add("README.txt", []byte(readme)); err != nil {
		return nil, all, err
	}
	if err := tw.Close(); err != nil {
		return nil, all, err
	}
	if err := zw.Close(); err != nil {
		return nil, all, err
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return nil, all, err
	}
	if err := os.WriteFile(outPath, buf.Bytes(), 0o644); err != nil {
		return nil, all, err
	}
	return entries, all, nil
}

// Tail returns the last maxBytes of a file as text.
func Tail(path string, maxBytes int64) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return "", false
	}
	start := int64(0)
	if st.Size() > maxBytes {
		start = st.Size() - maxBytes
	}
	buf := make([]byte, st.Size()-start)
	if _, err := f.ReadAt(buf, start); err != nil && err != io.EOF {
		return "", false
	}
	if start > 0 {
		// drop partial first line
		s := string(buf)
		if i := strings.Index(s, "\n"); i >= 0 {
			s = s[i+1:]
		}
		return s, true
	}
	return string(buf), true
}

func DefaultOutPath(hostname string, now time.Time) string {
	if hostname == "" {
		hostname = "container"
	}
	ts := now.UTC().Format("20060102-150405")
	return filepath.Join("/tmp", fmt.Sprintf("nfx-support-%s-%s.tar.zst", hostname, ts))
}
