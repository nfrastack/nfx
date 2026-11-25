// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package featurespec

import (
	"strings"
	"testing"
)

const good = `
version: 1
features:
  - id: nginx.tls
    images: [nginx, ghcr.io/nfrastack/container-nginx-php-fpm:latest]
    summary: TLS listeners
  - id: base.loop.unlimited
    images: [base]
    summary: Uncapped loops
    since: "2026.12"
`

func TestParseGood(t *testing.T) {
	s, err := Parse([]byte(good))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(s.Features) != 2 {
		t.Fatalf("want 2 features, got %d", len(s.Features))
	}
	if got := s.Features[0].Images[1]; got != "nginx-php-fpm" {
		t.Errorf("image not normalized: %q", got)
	}
}

func TestParseErrors(t *testing.T) {
	cases := map[string]string{
		"empty":         "",
		"no features":   "version: 1\nfeatures: []\n",
		"bad version":   "version: 2\nfeatures:\n  - id: a.b\n    images: [a]\n    summary: x\n",
		"bad id":        "version: 1\nfeatures:\n  - id: Nginx\n    images: [nginx]\n    summary: x\n",
		"no images":     "version: 1\nfeatures:\n  - id: a.b\n    summary: x\n",
		"no summary":    "version: 1\nfeatures:\n  - id: a.b\n    images: [a]\n",
		"dup id":        "version: 1\nfeatures:\n  - id: a.b\n    images: [a]\n    summary: x\n  - id: a.b\n    images: [a]\n    summary: y\n",
		"dup image":     "version: 1\nfeatures:\n  - id: a.b\n    images: [a, container-a]\n    summary: x\n",
		"unknown field": "version: 1\nfeatures:\n  - id: a.b\n    images: [a]\n    summary: x\n    bogus: y\n",
	}
	for name, doc := range cases {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestRenderGo(t *testing.T) {
	s, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	out, err := RenderGo(s)
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	for _, want := range []string{
		"DO NOT EDIT",
		`ID: Feature("base.loop.unlimited")`,
		`ID: Feature("nginx.tls")`,
		`Images: []string{"nginx", "nginx-php-fpm"}`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("rendered output missing %q:\n%s", want, text)
		}
	}
	if strings.Index(text, `"base.loop.unlimited"`) > strings.Index(text, `"nginx.tls"`) {
		t.Error("output is not sorted by id")
	}
	again, _ := RenderGo(s)
	if string(again) != text {
		t.Error("rendering is not deterministic")
	}
}

func TestNormalizeImage(t *testing.T) {
	cases := map[string]string{
		"nginx":                         "nginx",
		"nfrastack/container-NGINX:8.0": "nginx",
		"ghcr.io/nfrastack/container-nginx-php-fpm@sha256:abc": "nginx-php-fpm",
		"  ": "",
	}
	for in, want := range cases {
		if got := NormalizeImage(in); got != want {
			t.Errorf("NormalizeImage(%q) = %q, want %q", in, got, want)
		}
	}
}
