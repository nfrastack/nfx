// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package featurespec

import (
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

const Version = 1

type Spec struct {
	Version  int       `yaml:"version"`
	Features []Feature `yaml:"features"`
}

type Feature struct {
	ID      string   `yaml:"id"`
	Images  []string `yaml:"images"`
	Summary string   `yaml:"summary"`
	Since   string   `yaml:"since,omitempty"`
}

var idRe = regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-z0-9][a-z0-9-]*)+$`)

func Parse(data []byte) (*Spec, error) {
	var s Spec
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("features schema: %v", err)
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return &s, nil
}

func (s *Spec) Validate() error {
	if s.Version != Version {
		return fmt.Errorf("features schema: unsupported version %d (want %d)", s.Version, Version)
	}
	if len(s.Features) == 0 {
		return fmt.Errorf("features schema: no features")
	}
	seen := map[string]bool{}
	for i, f := range s.Features {
		if !idRe.MatchString(f.ID) {
			return fmt.Errorf("features[%d]: bad id %q (want lowercase dotted, e.g. nginx.tls)", i, f.ID)
		}
		if seen[f.ID] {
			return fmt.Errorf("features[%d]: duplicate id %q", i, f.ID)
		}
		seen[f.ID] = true
		if strings.TrimSpace(f.Summary) == "" {
			return fmt.Errorf("feature %s: summary is required", f.ID)
		}
		if len(f.Images) == 0 {
			return fmt.Errorf("feature %s: images is required (which product owns it)", f.ID)
		}
		imgSeen := map[string]bool{}
		for j, img := range f.Images {
			n := NormalizeImage(img)
			if n == "" {
				return fmt.Errorf("feature %s: images[%d] is empty", f.ID, j)
			}
			if imgSeen[n] {
				return fmt.Errorf("feature %s: duplicate image %q", f.ID, n)
			}
			imgSeen[n] = true
			f.Images[j] = n
		}
	}
	return nil
}

func NormalizeImage(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		s = s[i+1:]
	}
	if i := strings.IndexAny(s, ":@"); i >= 0 {
		s = s[:i]
	}
	s = strings.ToLower(s)
	return strings.TrimPrefix(s, "container-")
}
