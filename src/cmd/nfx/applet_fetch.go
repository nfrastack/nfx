// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !nfx_runtime

package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func init() {
	register("fetch", "download a url with optional SHA256 verify", "", runFetch)
}

const defaultUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36 nfx/0.1"

func fetchUserAgent() string {
	if v, ok := os.LookupEnv("NFX_USER_AGENT"); ok {
		return v
	}
	return defaultUserAgent
}

func fetchRequest(client *http.Client, url, userAgent string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if userAgent == "" {
		userAgent = fetchUserAgent()
	}
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	return client.Do(req)
}

func runFetch(args []string) int {
	fs := flag.NewFlagSet("fetch", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	output := fs.String("o", "-", "write to file")
	extractDir := fs.String("extract", "", "extract tar/tar.gz archive to directory")
	strip := fs.Int("strip-components", 0, "strip leading path components when extracting")
	sha := fs.String("sha256", "", "expected hex sha256, verified before writing output")
	retries := fs.Int("retries", 5, "retry attempts on failure")
	delay := fs.Duration("retry-delay", 10*time.Second, "wait between retries")
	timeout := fs.Duration("timeout", 120*time.Second, "per attempt timeout")
	userAgent := fs.String("ua", "", "User-Agent header (default: browser-like, NFX_USER_AGENT to override)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	pos := fs.Args()
	if len(pos) < 1 {
		fmt.Fprintln(os.Stderr, "fetch [--sha256 hex] [--retries 5] [--retry-delay 10s] [--timeout 2m] [--ua AGENT] [-o file] [--extract dir] [--strip-components N] <url> [files...]")
		return 2
	}
	url := pos[0]
	var match []string
	if len(pos) > 1 {
		if *extractDir == "" {
			fmt.Fprintln(os.Stderr, "fetch: file filters require --extract")
			return 2
		}
		match = pos[1:]
	}
	out := *output
	var tmpName string
	if *extractDir != "" {
		t, err := os.CreateTemp("", "nfx-fetch-extract-*")
		if err != nil {
			fmt.Fprintf(os.Stderr, "fetch: %v\n", err)
			return 1
		}
		tmpName = t.Name()
		t.Close()
		defer os.Remove(tmpName)
		out = tmpName
	}
	client := &http.Client{Timeout: *timeout}
	var lastErr error
	for attempt := 0; attempt <= *retries; attempt++ {
		if attempt > 0 {
			fmt.Fprintf(os.Stderr, "fetch: retry %d/%d for %s\n", attempt, *retries, url)
			time.Sleep(*delay)
		}
		if err := fetchOnceUA(client, url, out, *sha, *userAgent); err != nil {
			lastErr = err
			fmt.Fprintf(os.Stderr, "fetch: %v\n", err)
			continue
		}
		if *extractDir != "" {
			if err := extractArchive(tmpName, *extractDir, *strip, url, match); err != nil {
				fmt.Fprintf(os.Stderr, "fetch: %v\n", err)
				return 1
			}
		}
		return 0
	}
	fmt.Fprintf(os.Stderr, "fetch: failed after %d attempts: %v\n", *retries+1, lastErr)
	return 1
}

func extractArchive(path, dir string, strip int, url string, match []string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var reader io.Reader = f
	if isGzipStream(f) {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		gz, err := gzip.NewReader(f)
		if err != nil {
			return fmt.Errorf("extract %s: %v", url, err)
		}
		defer gz.Close()
		reader = gz
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tr := tar.NewReader(reader)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("extract %s: %v", url, err)
		}
		name := stripComponents(hdr.Name, strip)
		if name == "" || !safeArchivePath(name) {
			continue
		}
		if len(match) > 0 && !matchArchiveName(name, match) {
			continue
		}
		p := filepath.Join(dir, name)
		switch hdr.Typeflag {
		case tar.TypeDir:
			os.MkdirAll(p, 0o755)
		case tar.TypeReg:
			os.MkdirAll(filepath.Dir(p), 0o755)
			fh, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)&0o777)
			if err != nil {
				return err
			}
			_, err = io.Copy(fh, tr)
			fh.Close()
			if err != nil {
				return err
			}
		case tar.TypeSymlink, tar.TypeLink:
			if !safeArchivePath(hdr.Linkname) || filepath.IsAbs(hdr.Linkname) {
				continue
			}
			os.Remove(p)
			if err := os.Symlink(hdr.Linkname, p); err != nil {
				return err
			}
		}
	}
}

func isGzipStream(f *os.File) bool {
	var magic [2]byte
	if _, err := f.Read(magic[:]); err != nil {
		return false
	}
	return magic[0] == 0x1f && magic[1] == 0x8b
}

func stripComponents(name string, strip int) string {
	if strip <= 0 {
		return strings.Trim(name, "/")
	}
	parts := strings.Split(strings.Trim(name, "/"), "/")
	if len(parts) <= strip {
		return ""
	}
	return filepath.Join(parts[strip:]...)
}

func matchArchiveName(name string, match []string) bool {
	base := filepath.Base(name)
	for _, m := range match {
		if name == m || base == m || base == filepath.Base(m) {
			return true
		}
	}
	return false
}

func safeArchivePath(name string) bool {
	if name == "" || filepath.IsAbs(name) {
		return false
	}
	for _, p := range strings.Split(filepath.ToSlash(name), "/") {
		if p == ".." {
			return false
		}
	}
	return true
}

func fetchOnce(client *http.Client, url, output, wantSHA string) error {
	return fetchOnceUA(client, url, output, wantSHA, "")
}

func fetchOnceUA(client *http.Client, url, output, wantSHA, userAgent string) error {
	resp, err := fetchRequest(client, url, userAgent)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	tmp, err := os.CreateTemp("", "nfx-fetch-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), resp.Body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	got := fmt.Sprintf("%x", h.Sum(nil))
	if wantSHA != "" && !equalHexFold(got, wantSHA) {
		return fmt.Errorf("sha256 mismatch for %s: got %s want %s", url, got, wantSHA)
	}
	if output == "-" {
		f, err := os.Open(tmpName)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(os.Stdout, f)
		return err
	}
	return os.Rename(tmpName, output)
}

func equalHexFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		c, d := a[i], b[i]
		if c >= 'A' && c <= 'F' {
			c += 'a' - 'A'
		}
		if d >= 'A' && d <= 'F' {
			d += 'a' - 'A'
		}
		if c != d {
			return false
		}
	}
	return true
}
