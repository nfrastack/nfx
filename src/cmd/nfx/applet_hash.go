// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !nfx_runtime

package main

import (
	"bufio"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"flag"
	"fmt"
	"golang.org/x/crypto/bcrypt"
	"hash"
	"io"
	"os"
	"strings"
)

func init() {
	register("hash", "checksum files + password hashes (htpasswd, ssha)", "", runHash)
}

func hashNew(algo string) (hash.Hash, error) {
	switch strings.ToLower(algo) {
	case "md5":
		return md5.New(), nil
	case "sha1":
		return sha1.New(), nil
	case "sha256", "":
		return sha256.New(), nil
	case "sha512":
		return sha512.New(), nil
	default:
		return nil, fmt.Errorf("unknown algorithm %q (want md5, sha1, sha256, sha512)", algo)
	}
}

func hashFile(h hash.Hash, path string) (string, error) {
	var r io.Reader
	if path == "-" {
		r = os.Stdin
	} else {
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer f.Close()
		r = f
	}
	h.Reset()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func runHash(args []string) int {
	if len(args) > 0 && (args[0] == "htpasswd" || args[0] == "ssha") {
		if len(args) < 2 {
			fmt.Fprintf(os.Stderr, "hash %s: password required\n", args[0])
			return 2
		}
		pw := strings.Join(args[1:], " ")
		if args[0] == "htpasswd" {
			fmt.Println(hashHtpasswd(pw))
		} else {
			fmt.Println(hashSSHA(pw))
		}
		return 0
	}
	fs := flag.NewFlagSet("hash", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	algo := fs.String("a", "sha256", "algorithm: md5, sha1, sha256, sha512")
	check := fs.Bool("c", false, "check mode: read '<hex>  <file>' lines and verify")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	h, err := hashNew(*algo)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hash: %v\n", err)
		return 2
	}
	if *check {
		return runHashCheck(h, fs.Args())
	}
	paths := fs.Args()
	if len(paths) == 0 {
		paths = []string{"-"}
	}
	rc := 0
	for _, p := range paths {
		sum, err := hashFile(h, p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "hash: %s: %v\n", p, err)
			rc = 1
			continue
		}
		if p == "-" {
			fmt.Println(sum)
		} else {
			fmt.Printf("%s  %s\n", sum, p)
		}
	}
	return rc
}

func runHashCheck(h hash.Hash, files []string) int {
	var sc *bufio.Scanner
	if len(files) == 0 {
		sc = bufio.NewScanner(os.Stdin)
	} else if len(files) == 1 {
		f, err := os.Open(files[0])
		if err != nil {
			fmt.Fprintf(os.Stderr, "hash: %v\n", err)
			return 1
		}
		defer f.Close()
		sc = bufio.NewScanner(f)
	} else {
		fmt.Fprintln(os.Stderr, "hash -c: only one check file")
		return 2
	}
	rc := 0
	checked := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			fmt.Fprintf(os.Stderr, "hash: malformed line: %q\n", line)
			rc = 1
			continue
		}
		want, path := f[0], strings.TrimPrefix(f[1], "*")
		got, err := hashFile(h, path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "hash: %s: %v\n", path, err)
			rc = 1
			continue
		}
		checked++
		if !strings.EqualFold(got, want) {
			fmt.Fprintf(os.Stderr, "hash: %s: FAILED\n", path)
			rc = 1
			continue
		}
		fmt.Printf("%s: OK\n", path)
	}
	if err := sc.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "hash: %v\n", err)
		return 1
	}
	if checked == 0 {
		fmt.Fprintln(os.Stderr, "hash: no checks performed")
		return 1
	}
	return rc
}

func hashHtpasswd(val string) string {
	if val == "" {
		return ""
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(val), 10)
	if err != nil {
		return val
	}
	s := string(hash)
	if len(s) > 3 && s[:4] == "$2a$" {
		s = "$2y$" + s[4:]
	}
	return s
}

func hashSSHA(val string) string {
	if val == "" {
		return ""
	}
	salt := make([]byte, 8)
	if _, err := rand.Read(salt); err != nil {
		return val
	}
	h := sha1.New()
	h.Write([]byte(val))
	h.Write(salt)
	sum := h.Sum(nil)
	sum = append(sum, salt...)
	return "{SSHA}" + base64.StdEncoding.EncodeToString(sum)
}
