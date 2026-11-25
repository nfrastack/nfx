// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package ship

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
)

type Store struct {
	dir      string
	chunkMax int64
	storeMax int64
	seq      atomic.Int64
	onDrop   func(int64)

	outputs []string
	cursors map[string]int64
}

const openName = "open.log"

func chunkName(seq int) string { return fmt.Sprintf("ship-%08d.log", seq) }

func parseChunkSeq(name string) (int, bool) {
	if !strings.HasPrefix(name, "ship-") || !strings.HasSuffix(name, ".log") {
		return 0, false
	}
	n, err := strconv.Atoi(name[len("ship-") : len(name)-len(".log")])
	if err != nil {
		return 0, false
	}
	return n, true
}

func OpenStore(dir string, chunkMax, storeMax int64, outputs []string, onDrop func(int64)) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(dir, "chunks"), 0o755); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, chunkMax: chunkMax, storeMax: storeMax, outputs: outputs, cursors: map[string]int64{}, onDrop: onDrop}
	max := 0
	entries, err := os.ReadDir(filepath.Join(dir, "chunks"))
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if seq, ok := parseChunkSeq(e.Name()); ok && seq > max {
			max = seq
		}
	}
	if st, err := os.Stat(filepath.Join(dir, "chunks", openName)); err == nil && st.Size() > 0 {
		if err := dropTornTail(filepath.Join(dir, "chunks", openName)); err != nil {
			return nil, err
		}
	}
	s.seq.Store(int64(max))
	s.cursors = loadCursors(filepath.Join(dir, "cursors.json"), outputs)
	return s, nil
}

func dropTornTail(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(b) > 0 && b[len(b)-1] != '\n' {
		i := len(b) - 1
		for i > 0 && b[i-1] != '\n' {
			i--
		}
		return os.WriteFile(path, b[:i], 0o644)
	}
	return nil
}

func (s *Store) Append(line []byte) error {
	open := filepath.Join(s.dir, "chunks", openName)
	f, err := os.OpenFile(open, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return err
	}
	st, err := f.Stat()
	f.Close()
	if err != nil {
		return err
	}
	if st.Size() >= s.chunkMax {
		if err := s.seal(); err != nil {
			return err
		}
	}
	return s.enforceCap()
}

func (s *Store) seal() error {
	next := s.seq.Add(1)
	old := filepath.Join(s.dir, "chunks", openName)
	sealed := filepath.Join(s.dir, "chunks", chunkName(int(next)))
	if st, err := os.Stat(old); err != nil || st.Size() == 0 {
		s.seq.Add(-1)
		return nil
	}
	return os.Rename(old, sealed)
}

func (s *Store) Flush() error {
	return s.seal()
}

func (s *Store) Oldest() (seq int, path string, need []string) {
	min := int64(-1)
	for _, out := range s.outputs {
		if c := s.cursors[out]; min < 0 || c < min {
			min = c
		}
	}
	if min < 0 {
		return 0, "", nil
	}
	entries, err := os.ReadDir(filepath.Join(s.dir, "chunks"))
	if err != nil {
		return 0, "", nil
	}
	best := -1
	for _, e := range entries {
		n, ok := parseChunkSeq(e.Name())
		if !ok {
			continue
		}
		if int64(n) > min && (best < 0 || n < best) {
			best = n
		}
	}
	if best < 0 {
		return 0, "", nil
	}
	var needOut []string
	for _, out := range s.outputs {
		if s.cursors[out] < int64(best) {
			needOut = append(needOut, out)
		}
	}
	return best, filepath.Join(s.dir, "chunks", chunkName(best)), needOut
}

func (s *Store) Ack(output string, seq int) {
	if cur, ok := s.cursors[output]; !ok || int64(seq) > cur {
		s.cursors[output] = int64(seq)
	}
	saveCursors(filepath.Join(s.dir, "cursors.json"), s.cursors)
	s.collect()
}

func (s *Store) collect() {
	min := int64(-1)
	for _, out := range s.outputs {
		if c := s.cursors[out]; min < 0 || c < min {
			min = c
		}
	}
	if min <= 0 {
		return
	}
	entries, err := os.ReadDir(filepath.Join(s.dir, "chunks"))
	if err != nil {
		return
	}
	for _, e := range entries {
		if n, ok := parseChunkSeq(e.Name()); ok && int64(n) <= min {
			_ = os.Remove(filepath.Join(s.dir, "chunks", e.Name()))
		}
	}
}

func (s *Store) enforceCap() error {
	for {
		var total int64
		type ent struct {
			name string
			size int64
			seq  int
		}
		var sealed []ent
		entries, err := os.ReadDir(filepath.Join(s.dir, "chunks"))
		if err != nil {
			return err
		}
		for _, e := range entries {
			info, err := e.Info()
			if err != nil {
				continue
			}
			total += info.Size()
			if n, ok := parseChunkSeq(e.Name()); ok {
				sealed = append(sealed, ent{e.Name(), info.Size(), n})
			}
		}
		if total <= s.storeMax || len(sealed) == 0 {
			return nil
		}
		sort.Slice(sealed, func(i, j int) bool { return sealed[i].seq < sealed[j].seq })
		victim := sealed[0]
		if err := os.Remove(filepath.Join(s.dir, "chunks", victim.name)); err != nil {
			return err
		}
		for _, out := range s.outputs {
			if s.cursors[out] < int64(victim.seq) {
				s.cursors[out] = int64(victim.seq)
			}
		}
		saveCursors(filepath.Join(s.dir, "cursors.json"), s.cursors)
		if s.onDrop != nil {
			s.onDrop(victim.size)
		}
	}
}

func ReadChunk(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	return out, sc.Err()
}

func loadCursors(path string, outputs []string) map[string]int64 {
	m := map[string]int64{}
	b, err := os.ReadFile(path)
	if err != nil {
		return m
	}
	_ = json.Unmarshal(b, &m)
	for _, o := range outputs {
		if _, ok := m[o]; !ok {
			m[o] = 0
		}
	}
	return m
}

func saveCursors(path string, m map[string]int64) {
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

type Offsets struct {
	path string
	m    map[string]int64
}

func loadOffsets(path string) *Offsets {
	o := &Offsets{path: path, m: map[string]int64{}}
	b, err := os.ReadFile(path)
	if err != nil {
		return o
	}
	_ = json.Unmarshal(b, &o.m)
	return o
}

func (o *Offsets) save() {
	b, err := json.Marshal(o.m)
	if err != nil {
		return
	}
	tmp := o.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, o.path)
}
