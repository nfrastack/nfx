// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// shared helpers: run helper CLIs, write secret files

//go:build !nfx_runtime

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func defaultExecRunner(name string, env []string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	cmd.Env = env
	cmd.Stdin = nil
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if strings.TrimSpace(stderr.String()) != "" {
			fmt.Fprintf(os.Stderr, "secrets: %s: %s\n", name, strings.TrimSpace(stderr.String()))
		}
		return stdout.Bytes(), err
	}
	return stdout.Bytes(), nil
}

func getenv(key string) string {
	return strings.TrimSpace(os.Getenv(key))
}

func writeSecretFile(path, value, user, group, modeStr string) error {
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(path, []byte(value), 0644); err != nil {
		return err
	}
	if modeStr != "" {
		m, err := strconv.ParseUint(modeStr, 8, 32)
		if err != nil {
			return fmt.Errorf("bad mode %q: %v", modeStr, err)
		}
		if err := os.Chmod(path, os.FileMode(m)); err != nil {
			return err
		}
	}
	if user != "" || group != "" {
		uid, gid := -1, -1
		if user != "" {
			u, err := secretsLookupUser(user)
			if err != nil {
				return fmt.Errorf("unknown user %q: %v", user, err)
			}
			uid = u
		}
		if group != "" {
			g, err := secretsLookupGroup(group)
			if err != nil {
				return fmt.Errorf("unknown group %q: %v", group, err)
			}
			gid = g
		}
		if err := os.Chown(path, uid, gid); err != nil {
			return err
		}
	}
	return nil
}

func decodeJSON(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(v); err != nil {
		return err
	}
	return nil
}
