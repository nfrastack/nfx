// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
// SPDX-License-Identifier: AGPL-3.0-only

package ship

import (
	"github.com/nfrastack/nfx/internal/manifest"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

type Envelope struct {
	TS     string `json:"ts"`
	Host   string `json:"host"`
	Tag    string `json:"tag"`
	Stream string `json:"stream,omitempty"`
	Msg    string `json:"msg"`
	Exit   *int   `json:"exit,omitempty"`
}

func Encode(e Envelope) ([]byte, error) {
	return json.Marshal(e)
}

type Options struct {
	Sources    []Source
	StateDir   string
	ChunkSize  int64
	StorageMax int64
	Forward    []string
	HTTP       []string
	Syslog     []string
	DryRun     bool
	Host       string
	Poll       time.Duration
	BackoffMax time.Duration
	Now        func() time.Time
	Tag   string
	Match string
	OnDrop func(bytes int64)
	OnSend func(output string, seq int)
}

var DefaultStateDir = manifest.StateDir() + "/nfx/ship"

const (
	DefaultChunkSize  = 1024 * 1024
	DefaultStorageMax = 128 * 1024 * 1024
	DefaultPoll       = 250 * time.Millisecond
	DefaultBackoffMax = 60 * time.Second
)

type Source struct {
	Path   string
	Tag    string
	Match  string
	Stream string
}

func (o *Options) withDefaults() {
	if o.ChunkSize <= 0 {
		o.ChunkSize = DefaultChunkSize
	}
	if o.StorageMax <= 0 {
		o.StorageMax = DefaultStorageMax
	}
	if o.Poll <= 0 {
		o.Poll = DefaultPoll
	}
	if o.BackoffMax <= 0 {
		o.BackoffMax = DefaultBackoffMax
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Host == "" {
		h, err := os.Hostname()
		if err != nil || h == "" {
			h = "container"
		}
		o.Host = h
	}
}

func ParseSourceSpec(spec string) (Source, error) {
	parts := strings.Split(spec, ",")
	src := Source{Path: strings.TrimSpace(parts[0])}
	if src.Path == "" {
		return src, fmt.Errorf("empty path in source %q", spec)
	}
	for _, kv := range parts[1:] {
		kv = strings.TrimSpace(kv)
		if kv == "" {
			continue
		}
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return src, fmt.Errorf("source %q: %q is not key=value", spec, kv)
		}
		switch strings.TrimSpace(k) {
		case "tag":
			src.Tag = v
		case "match":
			src.Match = v
		case "stream":
			src.Stream = v
		default:
			return src, fmt.Errorf("source %q: unknown key %q", spec, k)
		}
	}
	return src, nil
}

func Validate(o Options) (sources, outputs int, err error) {
	o.withDefaults()
	if len(o.Sources) == 0 {
		return 0, 0, fmt.Errorf("no sources (--source/--tail)")
	}
	found := 0
	seen := map[string]bool{}
	for _, s := range o.Sources {
		if seen[s.Path] {
			return 0, 0, fmt.Errorf("source %q listed twice (offsets are per path)", s.Path)
		}
		seen[s.Path] = true
		if s.Match != "" {
			if _, err := regexp.Compile(s.Match); err != nil {
				return 0, 0, fmt.Errorf("bad match %q: %w", s.Match, err)
			}
		}
		if _, err := os.Stat(s.Path); err == nil {
			found++
		} else {
			fmt.Fprintf(os.Stderr, "ship: warning: source %q not present yet\n", s.Path)
		}
	}
	if found == 0 {
		return 0, 0, fmt.Errorf("none of %d source paths exist", len(o.Sources))
	}
	outs := buildOutputs(o)
	if len(outs) == 0 {
		return len(o.Sources), 0, fmt.Errorf("no outputs (--forward/--http/--syslog)")
	}
	for _, s := range o.Syslog {
		if !strings.HasPrefix(s, "tcp://") && !strings.HasPrefix(s, "udp://") {
			return 0, 0, fmt.Errorf("syslog %q needs tcp:// or udp://", s)
		}
	}
	return len(o.Sources), len(outs), nil
}

func ParseDuration(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		return d, nil
	}
	var n int
	if _, err := fmt.Sscanf(s, "%d", &n); err == nil && n >= 0 {
		return time.Duration(n) * time.Second, nil
	}
	return 0, fmt.Errorf("bad duration %q", s)
}
