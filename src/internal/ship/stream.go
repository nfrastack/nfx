// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package ship

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"sync"
	"time"
)

type Stream struct {
	mu      sync.Mutex
	store   *Store
	outputs []Output
	fails   []int
	opts    Options
	re      *regexp.Regexp
	wake    chan struct{}
	cancel  context.CancelFunc
	done    chan struct{}
}

func OpenStream(parent context.Context, o Options) (*Stream, error) {
	o.withDefaults()
	if o.Tag == "" {
		o.Tag = "exec"
	}
	var re *regexp.Regexp
	if o.Match != "" {
		var err error
		re, err = regexp.Compile(o.Match)
		if err != nil {
			return nil, fmt.Errorf("bad match %q: %w", o.Match, err)
		}
	}
	outs := buildOutputs(o)
	if len(outs) == 0 {
		return nil, fmt.Errorf("no outputs")
	}
	names := make([]string, 0, len(outs))
	for _, out := range outs {
		names = append(names, out.Name())
	}
	onDrop := o.OnDrop
	if onDrop == nil {
		onDrop = func(n int64) { fmt.Fprintf(os.Stderr, "ship: dropped %d bytes (storage cap)\n", n) }
	}
	store, err := OpenStore(o.StateDir, o.ChunkSize, o.StorageMax, names, onDrop)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	s := &Stream{
		store: store, outputs: outs, fails: make([]int, len(outs)), opts: o, re: re,
		wake: make(chan struct{}, 1), cancel: cancel, done: make(chan struct{}),
	}
	go s.loop(ctx)
	return s, nil
}

func (s *Stream) Append(stream, line string) error {
	if s.re != nil && !s.re.MatchString(line) {
		return nil
	}
	b, err := Encode(Envelope{
		TS: s.opts.Now().UTC().Format(time.RFC3339Nano), Host: s.opts.Host,
		Tag: s.opts.Tag, Stream: stream, Msg: line,
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	err = s.store.Append(b)
	s.mu.Unlock()
	if err == nil {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
	return err
}

func (s *Stream) AppendExit(code int) error {
	b, err := Encode(Envelope{
		TS: s.opts.Now().UTC().Format(time.RFC3339Nano), Host: s.opts.Host,
		Tag: s.opts.Tag, Stream: "exec", Msg: "command exited", Exit: &code,
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	err = s.store.Append(b)
	s.mu.Unlock()
	if err == nil {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
	return err
}

func (s *Stream) loop(ctx context.Context) {
	defer close(s.done)
	tick := time.NewTicker(s.opts.Poll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
			s.pump(ctx)
		case <-tick.C:
			s.pump(ctx)
		}
	}
}

func (s *Stream) pump(ctx context.Context) bool {
	s.mu.Lock()
	_ = s.store.Flush()
	type pending struct {
		out   Output
		i     int
		seq   int
		path  string
		lines []string
	}
	var work []pending
	acked := 0
	for i, out := range s.outputs {
		seq, path, need := s.store.Oldest()
		if path == "" || !wants(need, out.Name()) {
			continue
		}
		lines, err := ReadChunk(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ship: %v\n", err)
			continue
		}
		work = append(work, pending{out, i, seq, path, lines})
	}
	s.mu.Unlock()

	for _, w := range work {
		if err := w.out.Send(ctx, w.lines); err != nil {
			if ctx.Err() != nil {
				return acked > 0
			}
			fmt.Fprintf(os.Stderr, "ship: %s: %v (backoff)\n", w.out.Name(), err)
			if !backoff(ctx, s.fails[w.i], s.opts.BackoffMax) {
				return acked > 0
			}
			s.fails[w.i]++
			continue
		}
		s.fails[w.i] = 0
		s.mu.Lock()
		s.store.Ack(w.out.Name(), w.seq)
		s.mu.Unlock()
		acked++
		if s.opts.OnSend != nil {
			s.opts.OnSend(w.out.Name(), w.seq)
		}
	}
	return acked > 0
}

func (s *Stream) Close(ctx context.Context) error {
	s.cancel()
	<-s.done
	s.mu.Lock()
	err := s.store.Flush()
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.pump(ctx)
	for ctx.Err() == nil && s.pump(ctx) {
	}
	return ctx.Err()
}
