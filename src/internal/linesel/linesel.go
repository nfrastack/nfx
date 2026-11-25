// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: MIT

package linesel

import (
	"fmt"
	"strconv"
	"strings"
)

type Selector func(n int) bool

func Parse(s string) (Selector, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" {
		return func(int) bool { return false }, nil
	}
	if !strings.ContainsAny(s, "-,") {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("invalid line selector %q", s)
		}
		return func(i int) bool { return i >= 1 && i <= n }, nil
	}
	type span struct{ lo, hi int }
	var spans []span
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "-") {
			ab := strings.SplitN(part, "-", 2)
			a, errA := strconv.Atoi(strings.TrimSpace(ab[0]))
			b, errB := strconv.Atoi(strings.TrimSpace(ab[1]))
			if errA != nil || errB != nil || a < 1 || b < a {
				return nil, fmt.Errorf("invalid line range %q in selector %q", part, s)
			}
			spans = append(spans, span{a, b})
		} else {
			n, err := strconv.Atoi(part)
			if err != nil || n < 1 {
				return nil, fmt.Errorf("invalid line number %q in selector %q", part, s)
			}
			spans = append(spans, span{n, n})
		}
	}
	if len(spans) == 0 {
		return nil, fmt.Errorf("invalid line selector %q", s)
	}
	return func(i int) bool {
		for _, sp := range spans {
			if i >= sp.lo && i <= sp.hi {
				return true
			}
		}
		return false
	}, nil
}
