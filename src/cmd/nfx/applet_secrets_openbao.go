// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// fetch secrets from openbao/vault into files

//go:build !nfx_runtime

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func runSecretsOpenBao(args []string) int {
	fs := flag.NewFlagSet("openbao", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if !isTrueWord(getenv("OPENBAO_CREATE_ENV")) {
		return 0
	}
	identity := getenv("SECRET_IDENTITY")
	target := getenv("SECRET_TARGET_PATH")
	if identity == "" || target == "" {
		fmt.Fprintln(os.Stderr, "secrets: SECRET_IDENTITY and SECRET_TARGET_PATH are required")
		return 1
	}
	o := &openbao{
		host:    firstNonEmpty(getenv("SECRET_HOST"), getenv("VAULT_ADDR"), getenv("OPENBAO_ADDR")),
		token:   firstNonEmpty(getenv("SECRET_TOKEN"), getenv("VAULT_TOKEN")),
		kind:    strings.ToLower(getenv("SECRET_TYPE")),
		user:    getenv("SECRET_FILE_USER"),
		group:   getenv("SECRET_FILE_GROUP"),
		mode:    getenv("SECRET_FILE_PERMISSIONS"),
		flatten: isTrueWord(getenv("OPENBAO_SECRETS_FLATTEN")),
	}
	if o.host == "" {
		fmt.Fprintln(os.Stderr, "secrets: VAULT_ADDR is not set, and no SECRET_HOST is available")
		return 1
	}
	if o.token == "" {
		fmt.Fprintln(os.Stderr, "secrets: VAULT_TOKEN is not set, and no SECRET_TOKEN is available")
		return 1
	}
	env := append(os.Environ(), "VAULT_ADDR="+o.host, "VAULT_TOKEN="+o.token)
	if out, err := execRunner("vault", env, "token", "lookup"); err != nil {
		_ = out
		fmt.Fprintln(os.Stderr, "secrets: failed to authenticate with Vault, check SECRET_TOKEN")
		return 1
	}
	stores, err := o.listStores(env)
	if err != nil {
		fmt.Fprintf(os.Stderr, "secrets: %v\n", err)
		return 1
	}
	var wanted []string
	if strings.ToLower(identity) == "all" {
		wanted = stores
		if len(wanted) == 0 {
			fmt.Fprintln(os.Stderr, "secrets: no kv secret stores available")
			return 1
		}
	} else {
		wanted = []string{identity}
		found := false
		for _, s := range stores {
			if s == identity {
				found = true
				break
			}
		}
		if !found {
			fmt.Fprintf(os.Stderr, "secrets: store %q not found\n", identity)
			return 1
		}
	}
	for _, store := range wanted {
		if err := o.extractStore(env, store, target); err != nil {
			fmt.Fprintf(os.Stderr, "secrets: %v\n", err)
			return 1
		}
	}
	return 0
}

type openbao struct {
	host    string
	token   string
	kind    string
	user    string
	group   string
	mode    string
	flatten bool
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (o *openbao) listStores(env []string) ([]string, error) {
	raw, err := execRunner("vault", env, "secrets", "list", "-format=json")
	if err != nil {
		return nil, fmt.Errorf("listing secret stores: %v", err)
	}
	var mounts map[string]struct {
		Type string `json:"type"`
	}
	if err := decodeJSON(raw, &mounts); err != nil {
		return nil, fmt.Errorf("parsing secret stores: %v", err)
	}
	var out []string
	for path, m := range mounts {
		if m.Type == "kv" {
			out = append(out, strings.TrimSuffix(path, "/"))
		}
	}
	return out, nil
}

func (o *openbao) kvKeys(env []string, store string) ([]string, error) {
	if !strings.HasSuffix(store, "/") {
		store += "/"
	}
	raw, err := execRunner("vault", env, "kv", "list", "-format=json", store)
	if err != nil {
		return nil, fmt.Errorf("listing %s: %v", store, err)
	}
	var keys []string
	if err := decodeJSON(raw, &keys); err != nil {
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		for _, l := range lines[1:] {
			if l = strings.TrimSpace(l); l != "" {
				keys = append(keys, strings.TrimSuffix(l, "/"))
			}
		}
		return keys, nil
	}
	return keys, nil
}

func (o *openbao) kvData(env []string, path string) (map[string]string, error) {
	raw, err := execRunner("vault", env, "kv", "get", "-format=json", path)
	if err != nil {
		return nil, fmt.Errorf("fetching %s: %v", path, err)
	}
	var doc struct {
		Data struct {
			Data map[string]any `json:"data"`
		} `json:"data"`
	}
	if err := decodeJSON(raw, &doc); err != nil {
		return nil, fmt.Errorf("parsing %s: %v", path, err)
	}
	out := map[string]string{}
	for k, v := range doc.Data.Data {
		out[k] = fmt.Sprint(v)
	}
	return out, nil
}

func safeName(s string) string {
	return strings.ReplaceAll(s, "/", "_")
}

func dotenvName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	return b.String()
}

func (o *openbao) extractStore(env []string, store, target string) error {
	storePath := strings.TrimSuffix(store, "/") + "/"
	storeDir := target
	if o.kind != "dotenv" && !o.flatten {
		storeDir = filepath.Join(target, filepath.Base(strings.TrimSuffix(store, "/")))
	}
	if err := os.MkdirAll(storeDir, 0755); err != nil {
		return fmt.Errorf("creating %s: %v", storeDir, err)
	}
	logPath := filepath.Join(storeDir, ".openbao")
	if _, err := os.Stat(logPath); err != nil {
		if err := os.WriteFile(logPath, []byte{}, 0644); err != nil {
			return fmt.Errorf("creating %s: %v", logPath, err)
		}
	}
	keys, err := o.kvKeys(env, storePath)
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return fmt.Errorf("no secrets found in store: %s", store)
	}
	if o.kind == "dotenv" {
		name := dotenvName(getenv("SECRET_SOURCE"))
		if name == "" {
			name = dotenvName(filepath.Base(strings.TrimSuffix(store, "/")))
		}
		if name == "" {
			name = "secrets"
		}
		dotenv := filepath.Join(storeDir, name+".env")
		for _, k := range keys {
			data, err := o.kvData(env, storePath+k)
			if err != nil {
				fmt.Fprintf(os.Stderr, "secrets: skipping %s%s: %v\n", storePath, k, err)
				continue
			}
			for dk, dv := range data {
				if dk == "" || dv == "" {
					continue
				}
				fh, err := os.OpenFile(dotenv, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
				if err != nil {
					return fmt.Errorf("writing %s: %v", dotenv, err)
				}
				fmt.Fprintf(fh, "%s=%s\n", dk, dv)
				fh.Close()
			}
		}
		if err := chownMaybe(dotenv, o.user, o.group, o.mode); err != nil {
			return err
		}
		return nil
	}
	for _, k := range keys {
		data, err := o.kvData(env, storePath+k)
		if err != nil {
			fmt.Fprintf(os.Stderr, "secrets: skipping %s: %v\n", storePath+k, err)
			continue
		}
		for dk, dv := range data {
			if dk == "" || dv == "" {
				continue
			}
			out := filepath.Join(storeDir, safeName(dk))
			if err := writeSecretFile(out, dv, "", "", ""); err != nil {
				return fmt.Errorf("writing %s: %v", out, err)
			}
			if err := chownMaybe(out, o.user, o.group, o.mode); err != nil {
				return err
			}
			appendLogLine(logPath, dk)
		}
	}
	return nil
}

func chownMaybe(path, user, group, mode string) error {
	if mode != "" {
		m, err := strconv.ParseUint(mode, 8, 32)
		if err != nil {
			return fmt.Errorf("bad mode %q", mode)
		}
		if err := os.Chmod(path, os.FileMode(m)); err != nil {
			return err
		}
	}
	if user == "" && group == "" {
		return nil
	}
	uid, gid := -1, -1
	if user != "" {
		u, err := secretsLookupUser(user)
		if err != nil {
			return err
		}
		uid = u
	}
	if group != "" {
		g, err := secretsLookupGroup(group)
		if err != nil {
			return err
		}
		gid = g
	}
	return os.Chown(path, uid, gid)
}

func appendLogLine(path, line string) {
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	defer fh.Close()
	raw, _ := os.ReadFile(path)
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(l) == line {
			return
		}
	}
	fh.WriteString(line + "\n")
}
