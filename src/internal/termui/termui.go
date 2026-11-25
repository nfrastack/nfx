// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// minimal ui: raw mode, window size, key decoding and line screen with ansi clipping

package termui

import (
	"io"
	"strings"
)

type Style int

const (
	Plain Style = iota
	Header
	Selected
	Dim
	Accent
	ErrorStyle
)

type Line struct {
	Text  string
	Style Style
}

func (s Style) ansi(noColor bool) string {
	if noColor {
		return ""
	}
	switch s {
	case Header:
		return "\033[1m"
	case Selected:
		return "\033[7m"
	case Dim:
		return "\033[2m"
	case Accent:
		return "\033[36m"
	case ErrorStyle:
		return "\033[31m"
	}
	return ""
}

func RuneWidth(s string) int {
	w := 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			j := i + 1
			if j < len(s) && s[j] == '[' {
				j++
				for j < len(s) && !(s[j] >= '@' && s[j] <= '~') {
					j++
				}
				if j < len(s) {
					j++
				}
				i = j
				continue
			}
		}
		_, size := decodeRune(s[i:])
		w++
		i += size
	}
	return w
}

func decodeRune(s string) (rune, int) {
	for _, r := range s {
		return r, len(string(r))
	}
	return 0, 1
}

func Clip(s string, width int) string {
	if width <= 0 {
		return ""
	}
	var b strings.Builder
	w := 0
	for i := 0; i < len(s) && w < width; {
		if s[i] == 0x1b {
			j := i + 1
			if j < len(s) && s[j] == '[' {
				j++
				for j < len(s) && !(s[j] >= '@' && s[j] <= '~') {
					j++
				}
				if j < len(s) {
					j++
				}
				b.WriteString(s[i:j])
				i = j
				continue
			}
		}
		_, size := decodeRune(s[i:])
		b.WriteString(s[i : i+size])
		w++
		i += size
	}
	return b.String()
}

func Wrap(text string, width int, indent string) []string {
	if width <= 0 {
		return nil
	}
	if RuneWidth(text) <= width {
		return []string{text}
	}
	var out []string
	cur := ""
	avail := width
	flush := func() {
		out = append(out, cur)
		cur = indent
		avail = width - RuneWidth(indent)
		if avail < 1 {
			avail = 1
		}
	}
	for _, word := range strings.Fields(text) {
		for RuneWidth(word) > avail {
			part := Clip(word, avail)
			if cur != "" && cur != indent {
				_ = part
			}
			cur += part
			flush()
			word = word[len(part):]
			if word == "" {
				break
			}
		}
		if word == "" {
			continue
		}
		if cur == "" || cur == indent {
			cur += word
		} else if RuneWidth(cur)+1+RuneWidth(word) <= width {
			cur += " " + word
		} else {
			flush()
			cur += word
		}
	}
	if strings.TrimSpace(cur) != "" || len(out) == 0 {
		out = append(out, cur)
	}
	return out
}

func Pad(s string, width int) string {
	if d := width - RuneWidth(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

func Render(w io.Writer, width, height int, noColor bool, lines []Line) {
	var b strings.Builder
	b.WriteString("\033[H")
	reset := "\033[0m"
	for i := 0; i < height; i++ {
		var ln Line
		if i < len(lines) {
			ln = lines[i]
		}
		text := Clip(ln.Text, width)
		if code := ln.Style.ansi(noColor); code != "" && ln.Text != "" {
			b.WriteString(code)
			b.WriteString(Pad(text, width))
			b.WriteString(reset)
		} else {
			b.WriteString(Pad(text, width))
			if ln.Style == Selected && !noColor {
				b.WriteString(reset)
			}
		}
		if i < height-1 {
			b.WriteString("\r\n")
		}
	}
	_, _ = io.WriteString(w, b.String())
}

func EnterAlt(w io.Writer) { _, _ = io.WriteString(w, "\033[?1049h\033[H\033[?25l") }
func ExitAlt(w io.Writer)  { _, _ = io.WriteString(w, "\033[0m\033[?25h\033[?1049l") }

type KeyType int

const (
	KeyNone KeyType = iota
	KeyRune
	KeyEnter
	KeyEsc
	KeyUp
	KeyDown
	KeyLeft
	KeyRight
	KeyPgUp
	KeyPgDn
	KeyTab
	KeyBackspace
	KeyCtrlC
	KeyEOF
	KeyDelete
	KeyHome
	KeyEnd
	KeyCtrlD
	KeyCtrlU
)

type Key struct {
	Type KeyType
	Rune rune
}

func ReadKey(r io.Reader) Key {
	var buf [1]byte
	if _, err := r.Read(buf[:]); err != nil {
		return Key{Type: KeyEOF}
	}
	switch buf[0] {
	case 0x03:
		return Key{Type: KeyCtrlC}
	case 0x04:
		return Key{Type: KeyCtrlD}
	case 0x15:
		return Key{Type: KeyCtrlU}
	case '\r', '\n':
		return Key{Type: KeyEnter}
	case '\t':
		return Key{Type: KeyTab}
	case 0x7f, 0x08:
		return Key{Type: KeyBackspace}
	case 0x1b:
		return readEscape(r)
	}
	if buf[0] < 0x20 {
		return Key{Type: KeyNone}
	}
	// UTF-8 multibyte rune
	b := []byte{buf[0]}
	if buf[0] >= 0x80 {
		n := 0
		switch {
		case buf[0]&0xE0 == 0xC0:
			n = 1
		case buf[0]&0xF0 == 0xE0:
			n = 2
		case buf[0]&0xF8 == 0xF0:
			n = 3
		}
		for i := 0; i < n; i++ {
			var c [1]byte
			if _, err := r.Read(c[:]); err != nil {
				break
			}
			b = append(b, c[0])
		}
	}
	for _, rn := range string(b) {
		return Key{Type: KeyRune, Rune: rn}
	}
	return Key{Type: KeyNone}
}

func readEscape(r io.Reader) Key {
	var buf [1]byte
	if _, err := r.Read(buf[:]); err != nil {
		return Key{Type: KeyEsc}
	}
	if buf[0] != '[' && buf[0] != 'O' {
		return Key{Type: KeyEsc}
	}
	var seq []byte
	for {
		var c [1]byte
		if _, err := r.Read(c[:]); err != nil {
			return Key{Type: KeyEsc}
		}
		seq = append(seq, c[0])
		if c[0] >= 0x40 && c[0] <= 0x7e {
			break
		}
		if len(seq) > 8 {
			break
		}
	}
	return escapeSeq(seq)
}

func escapeSeq(seq []byte) Key {
	s := string(seq)
	switch s {
	case "A":
		return Key{Type: KeyUp}
	case "B":
		return Key{Type: KeyDown}
	case "C":
		return Key{Type: KeyRight}
	case "D":
		return Key{Type: KeyLeft}
	case "H":
		return Key{Type: KeyHome}
	case "F":
		return Key{Type: KeyEnd}
	case "5~":
		return Key{Type: KeyPgUp}
	case "6~":
		return Key{Type: KeyPgDn}
	case "3~":
		return Key{Type: KeyDelete}
	case "Z":
		return Key{Type: KeyTab}
	}
	return Key{Type: KeyNone}
}
