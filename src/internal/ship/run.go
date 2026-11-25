// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package ship

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

type Output interface {
	Name() string
	Send(ctx context.Context, lines []string) error
}

type TCPForward struct {
	Addr string
	Host string
	Tag  string
	dial func() (net.Conn, error)
}

func (t *TCPForward) Name() string { return "forward:" + t.Addr }

func (t *TCPForward) Send(ctx context.Context, lines []string) error {
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", t.Addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	var buf bytes.Buffer
	for _, l := range lines {
		buf.WriteString(l)
		buf.WriteByte('\n')
	}
	_, err = conn.Write(buf.Bytes())
	return err
}

type HTTPPost struct {
	URL    string
	client *http.Client
}

func (h *HTTPPost) Name() string { return "http:" + h.URL }

func (h *HTTPPost) Send(ctx context.Context, lines []string) error {
	body := "[" + strings.Join(lines, ",") + "]"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	c := h.client
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("http: %s", resp.Status)
	}
	return nil
}

type Syslog struct {
	Proto string
	Addr  string
	Host  string
	Tag   string
}

func (s *Syslog) Name() string { return "syslog:" + s.Proto + ":" + s.Addr }

func (s *Syslog) Send(ctx context.Context, lines []string) error {
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, s.Proto, s.Addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, l := range lines {
		msg, tag, host := l, "ship", s.Host
		var env Envelope
		if err := json.Unmarshal([]byte(l), &env); err == nil {
			if env.Msg != "" {
				msg = env.Msg
			}
			if env.Tag != "" {
				tag = env.Tag
			}
			if env.Host != "" {
				host = env.Host
			}
		}
		frame := fmt.Sprintf("<133>1 %s %s %s - - - %s", now, host, tag, msg)
		if s.Proto == "tcp" {
			frame = fmt.Sprintf("%d %s", len(frame), frame)
		}
		if _, err := conn.Write([]byte(frame)); err != nil {
			return err
		}
		if s.Proto == "tcp" {
			_, _ = conn.Write([]byte("\n"))
		}
	}
	return nil
}

func backoff(ctx context.Context, fails int, max time.Duration) bool {
	d := time.Duration(1<<min(fails, 6)) * time.Second
	if d > max {
		d = max
	}
	d += time.Duration(rand.Int63n(int64(time.Second)))
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

type compiledSource struct {
	Source
	re *regexp.Regexp
}

func Run(ctx context.Context, o Options) int {
	o.withDefaults()
	if len(o.Sources) == 0 {
		fmt.Fprintln(os.Stderr, "ship: no --tail (nothing to watch)")
		return 1
	}
	var srcs []compiledSource
	seen := map[string]bool{}
	for _, s := range o.Sources {
		if seen[s.Path] {
			fmt.Fprintf(os.Stderr, "ship: source %q listed twice (offsets are per path)\n", s.Path)
			return 1
		}
		seen[s.Path] = true
		cs := compiledSource{Source: s}
		if s.Match != "" {
			re, err := regexp.Compile(s.Match)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ship: bad --match %q: %v\n", s.Match, err)
				return 1
			}
			cs.re = re
		}
		if cs.Tag == "" {
			cs.Tag = "ship"
		}
		if cs.Stream == "" {
			cs.Stream = "stdout"
		}
		srcs = append(srcs, cs)
	}
	outputs := buildOutputs(o)
	if len(outputs) == 0 && !o.DryRun {
		fmt.Fprintln(os.Stderr, "ship: no outputs (--forward/--http/--syslog) and no --dry-run")
		return 1
	}

	if o.DryRun {
		return runDry(ctx, o, srcs)
	}

	names := make([]string, 0, len(outputs))
	for _, out := range outputs {
		names = append(names, out.Name())
	}
	onDrop := o.OnDrop
	if onDrop == nil {
		onDrop = func(n int64) { fmt.Fprintf(os.Stderr, "ship: dropped %d bytes (storage cap)\n", n) }
	}
	store, err := OpenStore(o.StateDir, o.ChunkSize, o.StorageMax, names, onDrop)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ship: %v\n", err)
		return 1
	}
	offs := loadOffsets(o.StateDir + "/offsets.json")
	fails := make([]int, len(outputs))

	tick := time.NewTicker(o.Poll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return 0
		case <-tick.C:
			for _, s := range srcs {
				for _, env := range tailSource(s, offs, o) {
					b, err := Encode(env)
					if err != nil {
						continue
					}
					if err := store.Append(b); err != nil {
						fmt.Fprintf(os.Stderr, "ship: store: %v\n", err)
					}
				}
			}
			offs.save()
			if err := store.Flush(); err != nil {
				fmt.Fprintf(os.Stderr, "ship: store: %v\n", err)
			}
			for i, out := range outputs {
				for {
					seq, path, need := store.Oldest()
					if path == "" || !wants(need, out.Name()) {
						break
					}
					lines, err := ReadChunk(path)
					if err != nil {
						fmt.Fprintf(os.Stderr, "ship: %v\n", err)
						break
					}
					if err := out.Send(ctx, lines); err != nil {
						fmt.Fprintf(os.Stderr, "ship: %s: %v (backoff)\n", out.Name(), err)
						if !backoff(ctx, fails[i], o.BackoffMax) {
							return 0
						}
						fails[i]++
						break
					}
					fails[i] = 0
					store.Ack(out.Name(), seq)
					if o.OnSend != nil {
						o.OnSend(out.Name(), seq)
					}
				}
			}
		}
	}
}

func wants(need []string, name string) bool {
	for _, n := range need {
		if n == name {
			return true
		}
	}
	return false
}

func tailSource(s compiledSource, offs *Offsets, o Options) []Envelope {
	f, err := os.Open(s.Path)
	if err != nil {
		return nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil
	}
	off := offs.m[s.Path]
	if st.Size() < off {
		off = 0
	}
	if st.Size() == off {
		return nil
	}
	if _, err := f.Seek(off, 0); err != nil {
		return nil
	}
	var out []Envelope
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if s.re != nil && !s.re.MatchString(line) {
			continue
		}
		out = append(out, Envelope{
			TS: o.Now().UTC().Format(time.RFC3339Nano), Host: o.Host,
			Tag: s.Tag, Stream: s.Stream, Msg: line,
		})
	}
	if pos, err := f.Seek(0, 1); err == nil {
		offs.m[s.Path] = pos
	}
	return out
}

func buildOutputs(o Options) []Output {
	var out []Output
	for _, a := range o.Forward {
		out = append(out, &TCPForward{Addr: a, Host: o.Host})
	}
	for _, u := range o.HTTP {
		out = append(out, &HTTPPost{URL: u})
	}
	for _, s := range o.Syslog {
		proto, addr := "tcp", s
		if rest, ok := strings.CutPrefix(s, "tcp://"); ok {
			addr = rest
		} else if rest, ok := strings.CutPrefix(s, "udp://"); ok {
			proto, addr = "udp", rest
		}
		out = append(out, &Syslog{Proto: proto, Addr: addr, Host: o.Host})
	}
	return out
}

func runDry(ctx context.Context, o Options, srcs []compiledSource) int {
	offs := &Offsets{m: map[string]int64{}}
	for _, s := range srcs {
		if st, err := os.Stat(s.Path); err == nil {
			offs.m[s.Path] = st.Size()
		}
	}
	tick := time.NewTicker(o.Poll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return 0
		case <-tick.C:
			for _, s := range srcs {
				for _, env := range tailSource(s, offs, o) {
					b, _ := Encode(env)
					fmt.Println(string(b))
				}
			}
		}
	}
}
