// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !nfx_runtime

package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

func init() {
	register("parse", "template tools: render, update, install, json", "", runParse)
}

func runParse(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "parse: render|update|install")
		return 2
	}
	switch args[0] {
	case "render":
		return runParseRender(args[1:])
	case "update":
		return runParseUpdate(args[1:])
	case "install":
		return runParseInstall(args[1:])
	case "json":
		return runParseJSON(args[1:], false)
	case "json-get":
		return runParseJSON(args[1:], true)
	default:
		fmt.Fprintf(os.Stderr, "parse: unknown subcommand %q\n", args[0])
		return 2
	}
}

func parseVal(name string) string {
	return os.Getenv(name)
}

func parseSubstitute(content string, vars []string) string {
	out, err := parseTemplate(content, vars)
	if err != nil {
		fmt.Fprintf(os.Stderr, "parse: %v\n", err)
		return content
	}
	return out
}

func parseTemplate(content string, vars []string) (string, error) {
	listed := map[string]bool{}
	for _, v := range vars {
		listed[v] = true
	}
	lines := strings.Split(content, "\n")
	type frame struct {
		taken  bool
		active bool
	}
	var stack []frame
	active := func() bool {
		for _, f := range stack {
			if !f.active {
				return false
			}
		}
		return true
	}
	var out []string
	for ln, line := range lines {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "{{if ") && strings.HasSuffix(t, "}}") {
			expr := strings.TrimSpace(t[len("{{if ") : len(t)-2])
			res, err := parseCondEval(expr)
			if err != nil {
				return "", fmt.Errorf("line %d: %v", ln+1, err)
			}
			parent := active()
			stack = append(stack, frame{taken: res, active: parent && res})
			continue
		}
		if t == "{{else}}" {
			if len(stack) == 0 {
				return "", fmt.Errorf("line %d: {{else}} without {{if}}", ln+1)
			}
			top := &stack[len(stack)-1]
			parent := true
			for _, f := range stack[:len(stack)-1] {
				if !f.active {
					parent = false
					break
				}
			}
			top.active = parent && !top.taken
			top.taken = true
			continue
		}
		if t == "{{endif}}" {
			if len(stack) == 0 {
				return "", fmt.Errorf("line %d: {{endif}} without {{if}}", ln+1)
			}
			stack = stack[:len(stack)-1]
			continue
		}
		if !active() {
			continue
		}
		out = append(out, line)
	}
	if len(stack) != 0 {
		return "", fmt.Errorf("unterminated {{if}} block")
	}
	result := strings.Join(out, "\n")
	for _, v := range vars {
		result = strings.ReplaceAll(result, "{{"+v+"}}", parseVal(v))
		result = strings.ReplaceAll(result, "${"+v+"}", parseVal(v))
		result = strings.ReplaceAll(result, "{{csv "+v+"}}", parseCSV(parseVal(v)))
	}
	return result, nil
}

func parseCondEval(expr string) (bool, error) {
	neg := false
	if strings.HasPrefix(expr, "!") {
		neg = true
		expr = strings.TrimSpace(expr[1:])
		if expr == "" {
			return false, fmt.Errorf("bad condition")
		}
	}
	if i := strings.Index(expr, "!="); i >= 0 {
		name, pat := strings.TrimSpace(expr[:i]), strings.TrimSpace(expr[i+2:])
		if name == "" {
			return false, fmt.Errorf("bad condition %q", expr)
		}
		hit := parseGlob(pat, os.Getenv(name))
		if neg {
			hit = !hit
		}
		return !hit, nil
	}
	if i := strings.IndexByte(expr, '='); i >= 0 {
		name, pat := strings.TrimSpace(expr[:i]), strings.TrimSpace(expr[i+1:])
		if name == "" {
			return false, fmt.Errorf("bad condition %q", expr)
		}
		hit := parseGlob(pat, os.Getenv(name))
		if neg {
			hit = !hit
		}
		return hit, nil
	}
	if strings.ContainsAny(expr, " \t") {
		return false, fmt.Errorf("bad condition %q", expr)
	}
	hit := parseTruthy(os.Getenv(expr))
	if neg {
		hit = !hit
	}
	return hit, nil
}

func parseTruthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "yes", "1", "on":
		return true
	}
	return false
}

func parseGlob(pat, s string) bool {
	var rx strings.Builder
	rx.WriteString("^(?:")
	for i := 0; i < len(pat); {
		c := pat[i]
		switch c {
		case '*':
			rx.WriteString(".*")
		case '?':
			rx.WriteString(".")
		case '\\', '.', '+', '(', ')', '|', '^', '$', '[', ']', '{', '}':
			rx.WriteByte('\\')
			rx.WriteByte(c)
		default:
			rx.WriteByte(c)
		}
		i++
	}
	rx.WriteString(")$")
	ok, err := regexp.MatchString("(?i:"+rx.String()+")", s)
	return err == nil && ok
}

func parseCSV(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return `""`
	}
	parts := strings.Split(s, ",")
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteByte(',')
		}
		p = strings.TrimSpace(p)
		p = strings.ReplaceAll(p, `\`, `\\`)
		p = strings.ReplaceAll(p, `"`, `\"`)
		b.WriteByte('"')
		b.WriteString(p)
		b.WriteByte('"')
	}
	return b.String()
}

func parseWriteAtomic(dest string, data []byte, mode os.FileMode) error {
	if dir := filepath.Dir(dest); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".parse-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		return err
	}
	return os.Rename(tmpName, dest)
}

func runParseRender(args []string) int {
	fs := flag.NewFlagSet("parse render", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	newline := fs.Bool("newline", false, "convert literal \\n to real newlines")
	mode := fs.String("mode", "0644", "destination file mode")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	pos := fs.Args()
	if len(pos) < 2 {
		fmt.Fprintln(os.Stderr, "parse render [--newline] [--mode 0644] <src> <dst> [VAR...]")
		return 2
	}
	src, dst, vars := pos[0], pos[1], pos[2:]
	raw, err := os.ReadFile(src)
	if err != nil {
		fmt.Fprintf(os.Stderr, "parse: %v\n", err)
		return 1
	}
	out := parseSubstitute(string(raw), vars)
	if *newline {
		out = strings.ReplaceAll(out, `\n`, "\n")
	}
	var perm os.FileMode = 0644
	if m, err := parseFileMode(*mode); err == nil {
		perm = m
	}
	if err := parseWriteAtomic(dst, []byte(out), perm); err != nil {
		fmt.Fprintf(os.Stderr, "parse: %v\n", err)
		return 1
	}
	return 0
}

func runParseUpdate(args []string) int {
	fs := flag.NewFlagSet("parse update", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	newline := fs.Bool("newline", false, "convert literal \\n to real newlines")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	pos := fs.Args()
	if len(pos) < 1 {
		fmt.Fprintln(os.Stderr, "parse update [--newline] <file...> [VAR...]")
		fmt.Fprintln(os.Stderr, "  files and vars split with -- : parse update -- f1 f2 -- V1 V2")
		return 2
	}
	var files, vars []string
	if idx := indexOf(pos, "--"); idx >= 0 {
		files, vars = pos[:idx], pos[idx+1:]
	} else {
		files = pos[:1]
		vars = pos[1:]
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "parse: %v\n", err)
			return 1
		}
		out := parseSubstitute(string(raw), vars)
		if *newline {
			out = strings.ReplaceAll(out, `\n`, "\n")
		}
		perm := os.FileMode(0644)
		uid, gid, haveOwner := -1, -1, false
		if st, err := os.Stat(f); err == nil {
			perm = st.Mode().Perm()
			uid, gid, haveOwner = fileOwner(st)
		}
		if err := parseWriteAtomic(f, []byte(out), perm); err != nil {
			fmt.Fprintf(os.Stderr, "parse: %v\n", err)
			return 1
		}
		if haveOwner {
			tryChownUID(f, uid, gid)
		}
	}
	return 0
}

func runParseInstall(args []string) int {
	fs := flag.NewFlagSet("parse install", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	mode := fs.String("mode", "0644", "destination file mode")
	user := fs.String("user", "", "chown destination to user (root only, best effort)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	pos := fs.Args()
	if len(pos) != 2 {
		fmt.Fprintln(os.Stderr, "parse install [--mode 0644] [--user name] <src> <dst>")
		return 2
	}
	raw, err := os.ReadFile(pos[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "parse: %v\n", err)
		return 1
	}
	perm := os.FileMode(0644)
	if m, err := parseFileMode(*mode); err == nil {
		perm = m
	}
	if err := parseWriteAtomic(pos[1], raw, perm); err != nil {
		fmt.Fprintf(os.Stderr, "parse: %v\n", err)
		return 1
	}
	if *user != "" {
		tryChownUser(pos[1], *user)
	}
	return 0
}

func indexOf(list []string, want string) int {
	for i, s := range list {
		if s == want {
			return i
		}
	}
	return -1
}

func parseFileMode(s string) (os.FileMode, error) {
	var m uint32
	_, err := fmt.Sscanf(strings.TrimPrefix(s, "0"), "%o", &m)
	if err != nil {
		return 0, err
	}
	return os.FileMode(m & 0777), nil
}

func fileOwner(st os.FileInfo) (uid, gid int, ok bool) {
	s, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(s.Uid), int(s.Gid), true
}

func tryChownUID(path string, uid, gid int) {
	if os.Geteuid() != 0 {
		return
	}
	_ = os.Chown(path, uid, gid)
}

func tryChownUser(path, name string) {
	if os.Geteuid() != 0 {
		return
	}
	u, err := user.Lookup(name)
	if err != nil {
		return
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return
	}
	gid := -1
	if u.Gid != "" {
		if g, err := strconv.Atoi(u.Gid); err == nil {
			gid = g
		}
	}
	_ = os.Chown(path, uid, gid)
}

func runParseJSON(args []string, getOnly bool) int {
	fs := flag.NewFlagSet("parse json", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	typ := fs.String("type", "auto", "value type: auto, string, int, float, bool, json")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	pos := fs.Args()
	if getOnly {
		if len(pos) != 2 {
			fmt.Fprintln(os.Stderr, "parse json-get <file> <dot.path>")
			return 2
		}
		return runParseJSONGet(pos[0], pos[1])
	}
	if len(pos) < 2 {
		fmt.Fprintln(os.Stderr, "parse json [--type auto|string|int|float|bool|json] <file> <dot.path> [value]")
		fmt.Fprintln(os.Stderr, "  value defaults to $VALUE env when omitted; repeat --set path=value for bulk")
		return 2
	}
	file, path := pos[0], pos[1]
	val := ""
	if len(pos) >= 3 {
		val = strings.Join(pos[2:], " ")
	} else {
		val = os.Getenv("VALUE")
	}
	sets := [][2]string{{path, val}}
	return runParseJSONSet(file, sets, *typ)
}

func runParseJSONGet(file, path string) int {
	raw, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintf(os.Stderr, "parse: %v\n", err)
		return 1
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		fmt.Fprintf(os.Stderr, "parse: %s: %v\n", file, err)
		return 1
	}
	v, ok := jsonPathGet(doc, strings.Split(path, "."))
	if !ok {
		fmt.Fprintf(os.Stderr, "parse: %s: no such path\n", path)
		return 1
	}
	switch t := v.(type) {
	case string:
		fmt.Println(t)
	default:
		b, _ := json.Marshal(t)
		fmt.Println(string(b))
	}
	return 0
}

func runParseJSONSet(file string, sets [][2]string, typ string) int {
	raw, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintf(os.Stderr, "parse: %v\n", err)
		return 1
	}
	var doc any
	if len(bytes.TrimSpace(raw)) == 0 {
		doc = map[string]any{}
	} else if err := json.Unmarshal(raw, &doc); err != nil {
		fmt.Fprintf(os.Stderr, "parse: %s: %v\n", file, err)
		return 1
	}
	for _, s := range sets {
		v, err := jsonCoerce(s[1], typ)
		if err != nil {
			fmt.Fprintf(os.Stderr, "parse: %v\n", err)
			return 1
		}
		doc = jsonPathSet(doc, strings.Split(s[0], "."), v)
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "parse: %v\n", err)
		return 1
	}
	out = append(out, '\n')
	perm := os.FileMode(0644)
	if st, err := os.Stat(file); err == nil {
		perm = st.Mode().Perm()
	}
	if err := parseWriteAtomic(file, out, perm); err != nil {
		fmt.Fprintf(os.Stderr, "parse: %v\n", err)
		return 1
	}
	return 0
}

func jsonCoerce(s, typ string) (any, error) {
	switch typ {
	case "string":
		return s, nil
	case "int":
		var v int64
		_, err := fmt.Sscanf(s, "%d", &v)
		return v, err
	case "float":
		var v float64
		_, err := fmt.Sscanf(s, "%g", &v)
		return v, err
	case "bool":
		switch strings.ToLower(s) {
		case "true", "1", "yes":
			return true, nil
		case "false", "0", "no":
			return false, nil
		}
		return nil, fmt.Errorf("not a bool: %q", s)
	case "json":
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			return nil, err
		}
		return v, nil
	default:
		var v any
		if err := json.Unmarshal([]byte(s), &v); err == nil {
			switch v.(type) {
			case string:
				return s, nil
			default:
				return v, nil
			}
		}
		return s, nil
	}
}

func jsonPathGet(doc any, path []string) (any, bool) {
	cur := doc
	for _, seg := range path {
		switch t := cur.(type) {
		case map[string]any:
			v, ok := t[seg]
			if !ok {
				return nil, false
			}
			cur = v
		case []any:
			var i int
			if _, err := fmt.Sscanf(seg, "%d", &i); err != nil || i < 0 || i >= len(t) {
				return nil, false
			}
			cur = t[i]
		default:
			return nil, false
		}
	}
	return cur, true
}

func jsonPathSet(doc any, path []string, val any) any {
	if len(path) == 0 {
		return val
	}
	seg, rest := path[0], path[1:]
	var idx = -1
	if _, err := fmt.Sscanf(seg, "%d", &idx); err != nil {
		idx = -1
	}
	if idx >= 0 {
		var arr []any
		if a, ok := doc.([]any); ok {
			arr = a
		}
		for len(arr) <= idx {
			arr = append(arr, map[string]any{})
		}
		arr[idx] = jsonPathSet(arr[idx], rest, val)
		return arr
	}
	m, ok := doc.(map[string]any)
	if !ok || m == nil {
		m = map[string]any{}
	}
	m[seg] = jsonPathSet(m[seg], rest, val)
	return m
}
