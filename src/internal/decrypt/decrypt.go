// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package decrypt

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"filippo.io/age"
)

func ParseIdentities(raw []byte) ([]age.Identity, error) {
	ids, err := age.ParseIdentities(bytes.NewReader(unwrap(raw)))
	if err != nil {
		return nil, fmt.Errorf("bad identity: %w", err)
	}
	return ids, nil
}

func unwrap(b []byte) []byte {
	if dec, err := base64.StdEncoding.DecodeString(string(bytes.TrimSpace(b))); err == nil {
		if zr, err := gzip.NewReader(bytes.NewReader(dec)); err == nil {
			if raw, err := io.ReadAll(zr); err == nil {
				zr.Close()
				return raw
			}
			zr.Close()
		}
	}
	return b
}

func DecryptFile(src, dest string, mode os.FileMode, ids []age.Identity) error {
	var in io.Reader
	if src == "-" {
		in = os.Stdin
	} else {
		f, err := os.Open(src)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	r, err := age.Decrypt(in, ids...)
	if err != nil {
		return fmt.Errorf("%s: %w", src, err)
	}
	if dest == "-" {
		_, err := io.Copy(os.Stdout, r)
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".nfx-decrypt-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	failed := true
	defer func() {
		if failed {
			os.Remove(tmpName)
		}
	}()
	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()
		return fmt.Errorf("%s: %w", dest, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("%s: %w", dest, err)
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return err
	}
	failed = false
	return nil
}
