// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// parses service.nfx files
// sections and KEY=value lines, ${VAR} from environment.
// reference in docs/manifest.md

package manifest

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"golang.org/x/crypto/bcrypt"
	"os"
	"os/exec"
	"os/user"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/nfrastack/nfx/internal/linesel"
)

type Pair struct {
	Key   string
	Value string
}

type LogPolicy struct {
	Type                string
	ManifestType        string
	Path                string
	Prefix              string
	Timestamp           string
	TimestampSet        bool
	PrefixConsole       string
	PrefixConsoleSet    bool
	PrefixFile          string
	PrefixFileSet       bool
	TimestampConsole    string
	TimestampConsoleSet bool
	TimestampFile       string
	TimestampFileSet    bool
	StripPrefix         string
	StripPrefixEcho     string
	StripANSIConsole    bool
	AnsiConsole         bool
	AnsiConsoleSet      bool
	StripANSIFile       bool
	AnsiFile            bool
	AnsiFileSet         bool
	Owner               string
	Mode                string
	Rotate              bool
	RotateKeep          int
	RotateCompressSet   bool
	RotateCompress      bool
	LinesHead           string
	LinesTail           int
}

type RestartPolicy struct {
	Present      bool
	Restarts     int
	Forever      bool
	ForeverSet   bool
	FatalExits   []int
	FatalMessage string
	QuietStart   bool
	Oneshot      bool
	Burst        int
	Window       time.Duration
	MinUptime    time.Duration
	Backoff      time.Duration
	BackoffMax   time.Duration
}

type BlockerPolicy struct {
	Present  bool
	Filter   string
	Inline   bool
	FindTime time.Duration
	BanTime  time.Duration
	MaxRetry int
	Action   string
	Unban    string
	IgnoreIP string
}

const (
	DefaultBlockerFindTime = 10 * time.Minute
	DefaultBlockerBanTime  = 10 * time.Minute
	DefaultBlockerMaxRetry = 5
)

const (
	DefaultRestartBurst      = 5
	DefaultRestartWindow     = 60 * time.Second
	DefaultRestartMinUptime  = 10 * time.Second
	DefaultRestartBackoff    = 5 * time.Second
	DefaultRestartBackoffMax = 5 * time.Minute
)

type CondVar struct {
	Var   string
	Value string
	Neg   bool
}

type Conditional struct {
	Vars      []CondVar
	Env       []Pair
	Svc       map[string]string
	Log       map[string]string
	Translate []string
}

type File struct {
	ManifestVersion string
	Before          string
	Command         string
	Args            string
	User            string
	Dir             string
	Name            string
	Title           string
	After           string
	VersionFrom     string
	VersionMatch    string
	VersionExtra    string
	Translate       []string
	Restart         map[string]string
	Env             []Pair
	Log             map[string]string
	Blocker         map[string]string
	Ifs             []Conditional
}

type Resolved struct {
	Command      string
	Args         []string
	User         string
	Dir          string
	Name         string
	Title        string
	After        []string
	Version      string
	VersionExtra string
	Warnings     []string
	Env          []Pair
	Log          LogPolicy
	Restart      RestartPolicy
	Blocker      BlockerPolicy
	AppliedIf    []string
}

func Parse(data []byte) (File, error) {
	var f File
	section := ""
	curIf := -1
	setLog := func(k, v string) {
		if f.Log == nil {
			f.Log = map[string]string{}
		}
		f.Log[k] = v
	}
	for ln, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") {
				return f, fmt.Errorf("line %d: bad section %q", ln+1, raw)
			}
			section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			curIf = -1
			switch {
			case section == "service" || section == "log" || section == "env" || section == "restart" || section == "blocker":
			case strings.HasPrefix(section, "if:"):
				inner := strings.TrimSpace(line[1 : len(line)-1])
				cond := strings.TrimSpace(inner[len("if:"):])
				c := Conditional{}
				for _, req := range splitGateConds(cond) {
					req = strings.TrimSpace(req)
					k, v, ok := strings.Cut(req, "=")
					k, v = strings.TrimSpace(k), stripInlineComment(strings.TrimSpace(v))
					if !ok || k == "" {
						return f, fmt.Errorf("line %d: bad condition %q (want [if:VAR=value,...])", ln+1, raw)
					}
					neg := false
					if strings.HasSuffix(k, "!") {
						neg = true
						k = strings.TrimSpace(strings.TrimSuffix(k, "!"))
						if k == "" {
							return f, fmt.Errorf("line %d: bad condition %q (want [if:VAR=value,...])", ln+1, raw)
						}
					}
					c.Vars = append(c.Vars, CondVar{Var: k, Value: v, Neg: neg})
				}
				if len(c.Vars) == 0 {
					return f, fmt.Errorf("line %d: empty condition %q", ln+1, raw)
				}
				f.Ifs = append(f.Ifs, c)
				curIf = len(f.Ifs) - 1
			default:
				return f, fmt.Errorf("line %d: unknown section %q", ln+1, raw)
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return f, fmt.Errorf("line %d: bad line %q (want KEY=value)", ln+1, raw)
		}
		k, v = strings.TrimSpace(k), stripInlineComment(strings.TrimSpace(v))
		if k == "" {
			return f, fmt.Errorf("line %d: empty key", ln+1)
		}
		switch section {
		case "service":
			switch strings.ToLower(k) {
			case "command":
				f.Command = v
			case "args":
				f.Args = v
			case "user":
				f.User = v
			case "dir":
				f.Dir = v
			case "name":
				f.Name = v
			case "title":
				f.Title = v
			case "after":
				f.After = v
			case "before":
				f.Before = v
			case "version_from":
				f.VersionFrom = v
			case "version_match":
				f.VersionMatch = v
			case "version_extra_from":
				f.VersionExtra = v
			case "manifest_version":
				f.ManifestVersion = v
			case "translate":
				f.Translate = append(f.Translate, v)
			case "env":
				f.Env = append(f.Env, splitEnvList(v)...)
			default:
				return f, fmt.Errorf("line %d: unknown [service] key %q", ln+1, k)
			}
		case "log":
			setLog(strings.ToLower(k), v)
		case "blocker":
			if f.Blocker == nil {
				f.Blocker = map[string]string{}
			}
			lrk := strings.ToLower(k)
			switch lrk {
			case "filter", "filter-inline", "findtime", "bantime",
				"maxretry", "action", "unban-action", "ignore-ip":
				f.Blocker[lrk] = v
			default:
				return f, fmt.Errorf("line %d: unknown [blocker] key %q", ln+1, k)
			}
		case "restart":
			if f.Restart == nil {
				f.Restart = map[string]string{}
			}
			lrk := strings.ToLower(k)
			switch lrk {
			case "restarts", "forever", "oneshot", "quiet_start", "fatal-exits", "on-fatal-message",
				"burst", "window", "min-uptime", "backoff", "backoff_max":
				f.Restart[lrk] = v
			default:
				return f, fmt.Errorf("line %d: unknown [restart] key %q", ln+1, k)
			}
		case "env":
			if strings.EqualFold(k, "translate") {
				return f, fmt.Errorf("line %d: translate belongs in [service], not [env]", ln+1)
			}
			f.Env = append(f.Env, Pair{Key: k, Value: v})
		default:
			if curIf < 0 {
				return f, fmt.Errorf("line %d: entry outside any section", ln+1)
			}
			lk := strings.ToLower(k)
			switch {
			case strings.HasPrefix(lk, "log."):
				field := strings.TrimSpace(k[4:])
				switch strings.ToLower(field) {
				case "type", "path", "prefix", "prefix_console", "prefix_file",
					"timestamp", "timestamp_console", "timestamp_file", "strip_prefix", "strip_prefix_echo",
					"owner", "mode", "rotate", "rotate_keep", "rotate_compress", "ansi_console", "ansi_file":
					if f.Ifs[curIf].Log == nil {
						f.Ifs[curIf].Log = map[string]string{}
					}
					f.Ifs[curIf].Log[strings.ToLower(field)] = v
				default:
					return f, fmt.Errorf("line %d: bad log field %q (want type|path|prefix|prefix_console|prefix_file|timestamp|timestamp_console|timestamp_file|strip_prefix|strip_prefix_echo|ansi_console|ansi_file|owner|mode|rotate|rotate_keep|rotate_compress)", ln+1, k)
				}
			case strings.HasPrefix(lk, "svc."):
				field := strings.ToLower(strings.TrimSpace(k[4:]))
				switch field {
				case "user", "dir", "name", "args", "version_from", "version_match", "version_extra_from":
					if f.Ifs[curIf].Svc == nil {
						f.Ifs[curIf].Svc = map[string]string{}
					}
					f.Ifs[curIf].Svc[field] = v
				default:
					return f, fmt.Errorf("line %d: bad svc field %q", ln+1, k)
				}
			case strings.EqualFold(k, "translate"):
				f.Ifs[curIf].Translate = append(f.Ifs[curIf].Translate, v)
			default:
				f.Ifs[curIf].Env = append(f.Ifs[curIf].Env, Pair{Key: k, Value: v})
			}
		}
		if section == "" {
			return f, fmt.Errorf("line %d: entry outside any section", ln+1)
		}
	}
	return f, nil
}

func splitEnvList(s string) []Pair {
	var out []Pair
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		k, v, _ := strings.Cut(p, "=")
		out = append(out, Pair{Key: strings.TrimSpace(k), Value: strings.TrimSpace(v)})
	}
	return out
}

func expand(s string, env map[string]string) string {
	return expandUserHome(expandDepth(s, env, 0))
}

func expandUserHome(s string) string {
	if len(s) < 2 || s[0] != '~' {
		return s
	}
	if !isUserName(s[1:]) {
		return s
	}
	if u, err := lookupUserHome(s[1:]); err == nil {
		return u
	}
	return ""
}

func isNameStart(c byte) bool {
	return c == '_' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

func isNameChar(c byte) bool {
	return isNameStart(c) || '0' <= c && c <= '9'
}

func expandDepth(s string, env map[string]string, depth int) string {
	if depth > 8 {
		return s
	}
	var out strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		if c != '$' {
			out.WriteByte(c)
			i++
			continue
		}
		if i+1 < len(s) && s[i+1] == '{' {
			end := -1
			nest := 1
			for j := i + 2; j < len(s); j++ {
				if s[j] == '$' && j+1 < len(s) && s[j+1] == '{' {
					nest++
					j++
					continue
				}
				if s[j] == '}' {
					nest--
					if nest == 0 {
						end = j
						break
					}
				}
			}
			if end < 0 {
				out.WriteByte(c)
				i++
				continue
			}
			out.WriteString(expandParamDepth(s[i+2:end], env, depth+1))
			i = end + 1
			continue
		}
		if i+1 < len(s) && s[i+1] == '$' && i+2 < len(s) && isNameStart(s[i+2]) {
			j := i + 2
			for j < len(s) && isNameChar(s[j]) {
				j++
			}
			out.WriteByte('$')
			out.WriteString(s[i+2 : j])
			i = j
			continue
		}
		j := i + 1
		for j < len(s) && (s[j] == '_' || '0' <= s[j] && s[j] <= '9' || 'a' <= s[j] && s[j] <= 'z' || 'A' <= s[j] && s[j] <= 'Z') {
			j++
		}
		if j == i+1 {
			out.WriteByte(c)
			i++
			continue
		}
		out.WriteString(env[s[i+1:j]])
		i = j
	}
	return stripQuotes(out.String())
}

func stripInlineComment(v string) string {
	var inS, inD bool
	depth := 0
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c == '\'' && !inD && depth == 0 {
			inS = !inS
			continue
		}
		if c == '"' && !inS && depth == 0 {
			inD = !inD
			continue
		}
		if !inS && !inD {
			if c == '$' && i+1 < len(v) && v[i+1] == '{' {
				depth++
				i++
				continue
			}
			if c == '}' && depth > 0 {
				depth--
				continue
			}
			if c == '#' && depth == 0 && (i == 0 || v[i-1] == ' ' || v[i-1] == '\t') {
				return strings.TrimSpace(v[:i])
			}
		}
	}
	return v
}

func StripInlineComment(v string) string {
	return stripInlineComment(v)
}

func stripQuotes(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func expandParam(body string, env map[string]string) string {
	return expandParamDepth(body, env, 0)
}

func expandParamDepth(body string, env map[string]string, depth int) string {
	if depth > 8 {
		return body
	}
	name, op, word := splitParamOp(body)
	if strings.Contains(name, "${") {
		name = expandDepth(name, env, depth+1)
	}
	val, present := lookupEnv(env, name)
	set := func(v string) string {
		if name == "" || !validName(name) {
			return v
		}
		env[name] = v
		return v
	}
	switch op {
	case "":
		return val
	case ":-":
		if val == "" {
			return expandDepth(word, env, depth+1)
		}
		return val
	case "-":
		if !present {
			return expandDepth(word, env, depth+1)
		}
		return val
	case ":=":
		if val == "" {
			return set(expandDepth(word, env, depth+1))
		}
		return val
	case "=":
		if !present {
			return set(expandDepth(word, env, depth+1))
		}
		return val
	case ":+", "+":
		if (op == ":+" && val == "") || (!present) {
			return ""
		}
		return expandDepth(word, env, depth+1)
	case ":?", "?":
		if (op == ":?" && val == "") || (!present) {
			return ""
		}
		return val
	case "%", "%%", "#", "##":
		return stripPattern(val, op, word, env)
	case "/", "//":
		pat, rep, _ := strings.Cut(word, "/")
		pat = expandDepth(pat, env, depth+1)
		rep = expandDepth(rep, env, depth+1)
		if op == "//" {
			return strings.ReplaceAll(val, pat, rep)
		}
		return strings.Replace(val, pat, rep, 1)
	case ",,", "^^", ",", "^":
		return mapCase(val, word, op)
	case ":jsonlist":
		return mapJSONList(val)
	case ":yesno":
		return mapYesNo(val)
	case ":noyes":
		return mapNoYes(val)
	case ":10":
		return mapOneZero(val)
	case ":01":
		return mapZeroOne(val)
	case ":ssha":
		return mapSSHA(val)
	case ":base64":
		return mapB64(val)
	case ":htpasswd":
		return mapHtpasswd(val)
	default:
		return ""
	}
}

func splitParamOp(body string) (name, op, word string) {
	depth := 0
	for i := 0; i < len(body); {
		c := body[i]
		if c == '$' && i+1 < len(body) && body[i+1] == '{' {
			depth++
			i += 2
			continue
		}
		if c == '}' && depth > 0 {
			depth--
			i++
			continue
		}
		if depth == 0 {
			var o string
			for _, cand := range []string{":-", ":=", ":+", ":?", ":yesno", ":noyes", ":jsonlist", ":10", ":01", ":ssha", ":base64", ":htpasswd", "%%", "##", ",,", "^^", "//", "-", "=", "+", "?", "%", "#", ",", "^", "/"} {
				if strings.HasPrefix(body[i:], cand) {
					o = cand
					break
				}
			}
			if o != "" {
				if validParamName(body[:i]) {
					return body[:i], o, body[i+len(o):]
				}
				i++
				continue
			}
		}
		i++
	}
	if validParamName(body) {
		return body, "", ""
	}
	return "", "", ""
}

func validParamName(s string) bool {
	return validName(s) || strings.Contains(s, "${")
}

func isPureParam(s string) bool {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "${") || !strings.HasSuffix(s, "}") {
		return false
	}
	depth := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '$' && i+1 < len(s) && s[i+1] == '{' {
			depth++
			i++
			continue
		}
		if s[i] == '}' {
			depth--
			if depth == 0 {
				return i == len(s)-1
			}
		}
	}
	return false
}

func validName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '.' {
			if i == 0 {
				return false
			}
			continue
		}
		if c != '_' && (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			return false
		}
	}
	return s[0] < '0' || s[0] > '9'
}

func mapCase(val, pattern, op string) string {
	lower := op == ",," || op == ","
	firstOnly := op == "," || op == "^"
	runes := []rune(val)
	for i, r := range runes {
		if firstOnly && i > 0 {
			break
		}
		if pattern != "" {
			if ok, _ := pathMatch(pattern, string(r)); !ok {
				continue
			}
		}
		if lower {
			runes[i] = unicode.ToLower(r)
		} else {
			runes[i] = unicode.ToUpper(r)
		}
	}
	return string(runes)
}

func mapJSONList(s string) string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		out = append(out, strconv.Quote(p))
	}
	return strings.Join(out, ",")
}

func mapYesNo(val string) string {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "true", "yes", "1", "on":
		return "Yes"
	case "false", "no", "0", "off":
		return "No"
	default:
		return val
	}
}

func mapNoYes(val string) string {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "true", "yes", "1", "on":
		return "No"
	case "false", "no", "0", "off":
		return "Yes"
	default:
		return val
	}
}

func mapOneZero(val string) string {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "true", "yes", "1", "on":
		return "1"
	case "false", "no", "0", "off":
		return "0"
	default:
		return val
	}
}

func mapZeroOne(val string) string {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "true", "yes", "1", "on":
		return "0"
	case "false", "no", "0", "off":
		return "1"
	default:
		return val
	}
}

func mapB64(val string) string {
	return base64.StdEncoding.EncodeToString([]byte(val))
}

func mapSSHA(val string) string {
	if val == "" {
		return ""
	}
	salt := make([]byte, 8)
	if _, err := rand.Read(salt); err != nil {
		return val
	}
	h := sha1.New()
	h.Write([]byte(val))
	h.Write(salt)
	sum := h.Sum(nil)
	sum = append(sum, salt...)
	return "{SSHA}" + base64.StdEncoding.EncodeToString(sum)
}

func mapHtpasswd(val string) string {
	if val == "" {
		return ""
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(val), 10)
	if err != nil {
		return val
	}
	s := string(hash)
	if len(s) > 3 && s[:4] == "$2a$" {
		s = "$2y$" + s[4:]
	}
	return s
}

func stripPattern(val, op, pattern string, env map[string]string) string {
	pat := expand(pattern, env)
	if !strings.ContainsAny(pat, "*?[") {
		switch op {
		case "%", "%%":
			return strings.TrimSuffix(val, pat)
		default:
			return strings.TrimPrefix(val, pat)
		}
	}
	longest := op == "%%" || op == "##"
	if op == "#" || op == "##" {
		best, hit := "", false
		for i := 0; i <= len(val); i++ {
			if ok, _ := pathMatch(pat, val[:i]); ok {
				best, hit = val[i:], true
				if !longest {
					break
				}
			}
		}
		if hit {
			return best
		}
		return val
	}
	best, hit := "", false
	for i := len(val); i >= 0; i-- {
		if ok, _ := pathMatch(pat, val[i:]); ok {
			best, hit = val[:i], true
			if !longest {
				break
			}
		}
	}
	if hit {
		return best
	}
	return val
}

func pathMatch(pattern, s string) (bool, error) {
	rx, err := globToRegexp(pattern)
	if err != nil {
		return false, err
	}
	return regexp.MatchString("^(?:"+rx+")$", s)
}

func globToRegexp(pat string) (string, error) {
	var out strings.Builder
	for i := 0; i < len(pat); {
		c := pat[i]
		switch c {
		case '*':
			out.WriteString(".*")
			i++
		case '?':
			out.WriteString(".")
			i++
		case '[':
			j := strings.IndexByte(pat[i:], ']')
			if j < 0 {
				return "", fmt.Errorf("bad pattern %q", pat)
			}
			out.WriteString(pat[i : i+j+1])
			i += j + 1
		default:
			out.WriteString(regexp.QuoteMeta(string(c)))
			i++
		}
	}
	return out.String(), nil
}

func lookupEnv(env map[string]string, name string) (string, bool) {
	if v, ok := env[name]; ok {
		return v, true
	}
	for k, v := range env {
		if strings.EqualFold(k, name) {
			return v, true
		}
	}
	return "", false
}

func SplitArgs(s string) []string {
	var out []string
	var cur strings.Builder
	inQ := false
	quoted := false
	flush := func() {
		if cur.Len() > 0 || quoted {
			out = append(out, cur.String())
			cur.Reset()
		}
		quoted = false
	}
	for _, r := range s {
		switch {
		case r == '"':
			inQ = !inQ
			quoted = true
		case (r == ' ' || r == '\t') && !inQ:
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

func Resolve(f File, env map[string]string) (Resolved, error) {
	var r Resolved
	if strings.TrimSpace(f.Command) == "" {
		return r, fmt.Errorf("missing required [service] command")
	}
	if v := strings.TrimSpace(expand(f.ManifestVersion, env)); v != "" && v != "1" {
		return r, fmt.Errorf("unsupported manifest version %q (want 1)", f.ManifestVersion)
	}
	rp, err := resolveRestart(f.Restart, env)
	if err != nil {
		return r, err
	}
	r.Restart = rp
	bp, err := resolveBlocker(f.Blocker, env)
	if err != nil {
		return r, err
	}
	r.Blocker = bp
	r.Command = expand(f.Command, env)
	cur := EnvMap(env, nil)
	addPair := func(k, v string) {
		ev := expand(v, cur)
		r.Env = append(r.Env, Pair{Key: k, Value: ev})
		cur[k] = ev
	}
	for _, p := range f.Env {
		addPair(p.Key, p.Value)
	}
	svc := map[string]string{
		"user": f.User, "dir": f.Dir, "name": f.Name, "title": f.Title, "after": f.After, "args": f.Args,
		"version_from": f.VersionFrom, "version_match": f.VersionMatch,
		"version_extra_from": f.VersionExtra,
	}
	logm := map[string]string{}
	for k, v := range f.Log {
		logm[strings.ToLower(k)] = v
	}
	translates := append([]string{}, f.Translate...)
	for i := range f.Ifs {
		c := &f.Ifs[i]
		if !matchCond(c.Vars, cur) {
			continue
		}
		var shown []string
		for _, cv := range c.Vars {
			shown = append(shown, cv.Var+"="+cv.Value)
		}
		r.AppliedIf = append(r.AppliedIf, strings.Join(shown, ","))
		for _, p := range c.Env {
			addPair(p.Key, p.Value)
		}
		for k, v := range c.Svc {
			svc[k] = v
		}
		for k, v := range c.Log {
			logm[k] = v
		}
		translates = append(translates, c.Translate...)
	}
	r.Args = SplitArgs(expand(svc["args"], cur))
	r.User = expand(svc["user"], cur)
	r.Dir = expand(svc["dir"], cur)
	r.Name = expand(svc["name"], cur)
	r.Title = expand(svc["title"], cur)
	for _, dep := range strings.FieldsFunc(expand(svc["after"], cur), func(c rune) bool { return c == ',' || c == ' ' || c == '\t' }) {
		r.After = append(r.After, dep)
	}
	applyTranslate(&r, translates, cur)
	ef := f
	ef.VersionFrom, ef.VersionMatch, ef.VersionExtra = expand(svc["version_from"], cur), expand(svc["version_match"], cur), expand(svc["version_extra_from"], cur)
	var w string
	r.Version, w = ResolveVersion(ef, cur)
	if w != "" {
		r.Warnings = append(r.Warnings, w)
	}
	resolveVersionExtra(&r, ef, cur)
	lt := strings.ToLower(strings.TrimSpace(expand(logm["type"], cur)))
	switch lt {
	case "console", "file", "both", "none":
		r.Log.Type = lt
		r.Log.ManifestType = lt
	default:
		return r, fmt.Errorf("bad [log] type %q (want console|file|both|none)", logm["type"])
	}
	r.Log.Path = expand(logm["path"], cur)
	r.Log.Prefix = expand(logm["prefix"], cur)
	r.Log.Timestamp = expand(logm["timestamp"], cur)
	_, r.Log.TimestampSet = logm["timestamp"]
	if v, ok := logm["prefix_console"]; ok {
		r.Log.PrefixConsole, r.Log.PrefixConsoleSet = expand(v, cur), true
	}
	if v, ok := logm["prefix_file"]; ok {
		r.Log.PrefixFile, r.Log.PrefixFileSet = expand(v, cur), true
	}
	if v, ok := logm["timestamp_console"]; ok {
		r.Log.TimestampConsole, r.Log.TimestampConsoleSet = expand(v, cur), true
	}
	if v, ok := logm["timestamp_file"]; ok {
		r.Log.TimestampFile, r.Log.TimestampFileSet = expand(v, cur), true
	}
	if !r.Log.TimestampSet {
		r.Log.Timestamp = defaultLogTimestamp(cur, "CONTAINER_LOG_PREFIX_DATE_FMT", "CONTAINER_LOG_PREFIX_SEPERATOR", "CONTAINER_LOG_PREFIX_TIME_FMT")
	}
	if !r.Log.TimestampFileSet && logTimestampEnvSet(cur, "CONTAINER_LOG_FILE_PREFIX_DATE_FMT", "CONTAINER_LOG_FILE_PREFIX_SEPERATOR", "CONTAINER_LOG_FILE_PREFIX_TIME_FMT") {
		r.Log.TimestampFile, r.Log.TimestampFileSet = defaultLogTimestamp(cur, "CONTAINER_LOG_FILE_PREFIX_DATE_FMT", "CONTAINER_LOG_FILE_PREFIX_SEPERATOR", "CONTAINER_LOG_FILE_PREFIX_TIME_FMT"), true
	}
	r.Log.StripPrefix = expand(logm["strip_prefix"], cur)
	if r.Log.StripPrefix != "" {
		if _, err := regexp.Compile(r.Log.StripPrefix); err != nil {
			return r, fmt.Errorf("bad [log] strip_prefix %q: %v", logm["strip_prefix"], err)
		}
	}
	r.Log.StripPrefixEcho = expand(logm["strip_prefix_echo"], cur)
	if r.Log.StripPrefixEcho != "" {
		if _, err := regexp.Compile(r.Log.StripPrefixEcho); err != nil {
			return r, fmt.Errorf("bad [log] strip_prefix_echo %q: %v", logm["strip_prefix_echo"], err)
		}
	}
	if v, ok := logm["ansi_console"]; ok {
		r.Log.AnsiConsoleSet = true
		r.Log.AnsiConsole = isTrueWord(strings.TrimSpace(expand(v, cur)))
		r.Log.StripANSIConsole = r.Log.AnsiConsoleSet && !r.Log.AnsiConsole
	}
	r.Log.StripANSIFile = true
	if v, ok := logm["ansi_file"]; ok {
		r.Log.AnsiFileSet = true
		r.Log.AnsiFile = isTrueWord(strings.TrimSpace(expand(v, cur)))
		r.Log.StripANSIFile = !(r.Log.AnsiFileSet && r.Log.AnsiFile)
	}
	r.Log.Owner = expand(logm["owner"], cur)
	r.Log.Mode = strings.TrimSpace(expand(logm["mode"], cur))
	r.Log.RotateKeep = -1
	if v, ok := logm["rotate"]; ok && isTrueWord(strings.TrimSpace(expand(v, cur))) {
		r.Log.Rotate = true
	}
	if v, ok := logm["rotate_keep"]; ok {
		n, err := strconv.Atoi(strings.TrimSpace(expand(v, cur)))
		if err != nil || n < 0 {
			return r, fmt.Errorf("bad [log] rotate_keep %q (want N >= 0)", logm["rotate_keep"])
		}
		r.Log.RotateKeep = n
	}
	if v, ok := logm["rotate_compress"]; ok {
		r.Log.RotateCompressSet = true
		r.Log.RotateCompress = isTrueWord(strings.TrimSpace(expand(v, cur)))
	}
	if v, ok := logm["lines_head"]; ok {
		if raw := strings.TrimSpace(expand(v, cur)); raw != "" {
			if _, err := linesel.Parse(raw); err != nil {
				return r, fmt.Errorf("bad [log] lines_head %q: %v", logm["lines_head"], err)
			}
			r.Log.LinesHead = raw
		}
	}
	if v, ok := logm["lines_tail"]; ok {
		if raw := strings.TrimSpace(expand(v, cur)); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 {
				return r, fmt.Errorf("bad [log] lines_tail %q (want N >= 0)", logm["lines_tail"])
			}
			r.Log.LinesTail = n
		}
	}
	// The manifest value is the declarative default. Operator environment
	// overrides it when set: <SERVICE>_LOG_LINES_HEAD/TAIL then the global
	// LOG_LINES_HEAD/TAIL. This applies whether or not the key is present so a
	// hardcoded manifest default can still be tuned/disabled at runtime.
	if v, ok := envLinesValue(cur, r.Name, "HEAD"); ok {
		if _, err := linesel.Parse(v); err != nil {
			return r, fmt.Errorf("bad LOG_LINES_HEAD %q: %v", v, err)
		}
		r.Log.LinesHead = v
	}
	if v, ok := envLinesValue(cur, r.Name, "TAIL"); ok {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return r, fmt.Errorf("bad LOG_LINES_TAIL %q (want N >= 0)", v)
		}
		r.Log.LinesTail = n
	}
	if (lt == "file" || lt == "both") && r.Log.Path == "" {
		return r, fmt.Errorf("[log] path is required for type %q", lt)
	}
	return r, nil
}

func matchCond(vars []CondVar, env map[string]string) bool {
	groups := map[string][]CondVar{}
	var order []string
	for _, c := range vars {
		key := strings.ToUpper(c.Var)
		if _, seen := groups[key]; !seen {
			order = append(order, key)
		}
		groups[key] = append(groups[key], c)
	}
	names := map[string]string{}
	for _, c := range vars {
		names[strings.ToUpper(c.Var)] = c.Var
	}
	_ = order
	for key, reqs := range groups {
		vname := names[key]
		lower, upper := false, false
		if strings.HasPrefix(strings.ToLower(vname), "lower(") && strings.HasSuffix(vname, ")") {
			lower = true
			vname = vname[6 : len(vname)-1]
		} else if strings.HasPrefix(strings.ToLower(vname), "upper(") && strings.HasSuffix(vname, ")") {
			upper = true
			vname = vname[6 : len(vname)-1]
		}
		var v string
		var ok bool
		if strings.Contains(vname, "$") {
			expanded := expand(vname, env)
			if isPureParam(vname) {
				v, ok = expanded, true
			} else {
				v, ok = lookupEnv(env, expanded)
			}
		} else {
			v, ok = lookupEnv(env, vname)
		}
		v = strings.TrimSpace(v)
		if lower {
			v = strings.ToLower(v)
		} else if upper {
			v = strings.ToUpper(v)
		}
		negated := false
		for _, r := range reqs {
			if r.Neg {
				negated = true
			}
		}
		if negated {
			for _, r := range reqs {
				hit := matchOne(v, ok, r.Value)
				if r.Neg {
					hit = !hit
				}
				if !hit {
					return false
				}
			}
			continue
		}
		matched := false
		for _, r := range reqs {
			if matchOne(v, ok, r.Value) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func matchOne(v string, ok bool, raw string) bool {
	pat := strings.TrimSpace(raw)
	if pat == "" {
		return !ok || v == ""
	}
	if !ok {
		return false
	}
	if strings.ContainsAny(pat, "*?[") {
		okm, _ := pathMatch(strings.ToLower(pat), strings.ToLower(v))
		return okm
	}
	switch strings.ToLower(pat) {
	case "true":
		return isTrueWord(v)
	case "false":
		return isFalseWord(v)
	default:
		return strings.EqualFold(v, pat)
	}
}

func isTrueWord(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "yes", "1", "on":
		return true
	}
	return false
}

func isFalseWord(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "false", "no", "0", "off":
		return true
	}
	return false
}

func logEnv(env map[string]string, key string) string {
	if v, ok := env[key]; ok && v != "" {
		return v
	}
	return os.Getenv(key)
}

const StandardTimestampFormat = "%Y-%m-%d.%H:%M:%S"

func defaultLogTimestamp(env map[string]string, dateKey, sepKey, timeKey string) string {
	if logEnv(env, dateKey) == "" && logEnv(env, sepKey) == "" && logEnv(env, timeKey) == "" {
		return ""
	}
	d := logEnv(env, dateKey)
	if d == "" {
		d = "%Y-%m-%d"
	}
	s := logEnv(env, sepKey)
	if s == "" {
		s = "T"
	}
	t := logEnv(env, timeKey)
	if t == "" {
		t = "%H:%M.%S"
	}
	return d + s + t
}

func logTimestampEnvSet(env map[string]string, dateKey, sepKey, timeKey string) bool {
	return logEnv(env, dateKey) != "" || logEnv(env, sepKey) != "" || logEnv(env, timeKey) != ""
}

func defaultConsolePrefix(svcID string) string {
	return "[" + svcID + "]"
}

func resolveConsolePrefix(svcID string, r Resolved) (string, bool) {
	prefix := r.Log.Prefix
	if r.Log.PrefixConsoleSet {
		prefix = r.Log.PrefixConsole
	}
	if prefix == "" && !r.Log.PrefixConsoleSet {
		return defaultConsolePrefix(svcID), true
	}
	return prefix, prefix == defaultConsolePrefix(svcID)
}

func ResolveConsolePrefix(svcID string, r Resolved) (string, bool) {
	return resolveConsolePrefix(svcID, r)
}

func envLinesValue(env map[string]string, svcName, kind string) (string, bool) {
	keys := make([]string, 0, 2)
	if p := strings.ToUpper(strings.NewReplacer("-", "_", ".", "_", " ", "_").Replace(strings.TrimSpace(svcName))); p != "" {
		keys = append(keys, p+"_LOG_LINES_"+kind)
	}
	keys = append(keys, "LOG_LINES_"+kind)
	for _, k := range keys {
		if raw := strings.TrimSpace(env[k]); raw != "" {
			return raw, true
		}
	}
	return "", false
}

func LogEnv(svcID string, r Resolved) []string {
	if prefix, isDefault := resolveConsolePrefix(svcID, r); isDefault && prefix != "" {
		return []string{"NFX_LOG_PREFIX=" + prefix}
	}
	return nil
}

func shortSvcID(id string) string {
	if i := strings.IndexByte(id, '-'); i > 0 {
		head, tail := id[:i], id[i+1:]
		if tail != "" {
			numeric := true
			for _, c := range head {
				if c < '0' || c > '9' {
					numeric = false
					break
				}
			}
			if numeric {
				return tail
			}
		}
	}
	return id
}

func ExecArgv(svcID string, r Resolved) []string {
	argv := []string{"exec", "run"}
	consolePrefix, prefixIsDefault := resolveConsolePrefix(shortSvcID(svcID), r)
	if consolePrefix != "" && !prefixIsDefault {
		argv = append(argv, "--prefix", consolePrefix)
	}
	if r.Log.StripPrefix != "" {
		argv = append(argv, "--strip-prefix", r.Log.StripPrefix)
	}
	if r.Log.StripPrefixEcho != "" {
		argv = append(argv, "--strip-prefix-echo", r.Log.StripPrefixEcho)
	}
	if r.Log.StripANSIConsole {
		argv = append(argv, "--strip-ansi-console")
	}
	if r.Log.StripANSIFile {
		argv = append(argv, "--strip-ansi-file")
	}
	consoleTS := r.Log.Timestamp
	consoleTSSet := r.Log.TimestampSet
	if r.Log.TimestampConsoleSet {
		consoleTS, consoleTSSet = r.Log.TimestampConsole, true
	}
	consoleBare := consoleTSSet && consoleTS == ""
	if consoleBare {
		argv = append(argv, "--no-timestamp")
	}
	filePrefix := r.Log.Prefix
	filePrefixSet := r.Log.Prefix != "" || r.Log.PrefixConsoleSet || r.Log.PrefixFileSet
	if r.Log.PrefixFileSet {
		filePrefix, filePrefixSet = r.Log.PrefixFile, true
	}
	fileTS := r.Log.Timestamp
	fileTSSet := r.Log.Timestamp != "" || r.Log.TimestampConsoleSet || r.Log.TimestampFileSet
	if r.Log.TimestampFileSet {
		fileTS, fileTSSet = r.Log.TimestampFile, true
	}
	if filePrefixSet && (filePrefix != consolePrefix || r.Log.PrefixFileSet) {
		argv = append(argv, "--file-prefix", filePrefix)
	}
	if fileTSSet && (fileTS != consoleTS || r.Log.TimestampFileSet) {
		argv = append(argv, "--file-format", fileTS)
	}
	mt := r.Log.ManifestType
	if mt == "" {
		mt = r.Log.Type
	}
	if mt != "" {
		argv = append(argv, "--log-type", mt)
	}
	if svcID != "" {
		argv = append(argv, "--service-id", svcID)
	}
	if r.Log.Path != "" {
		argv = append(argv, "--output", r.Log.Path)
	}
	if r.User != "" {
		argv = append(argv, "--run-user", r.User)
	}
	fileOutput := r.Log.Path != ""
	if fileOutput && r.Log.Owner != "" {
		user, group, _ := strings.Cut(r.Log.Owner, ":")
		if strings.TrimSpace(user) != "" {
			argv = append(argv, "--output-user", strings.TrimSpace(user))
		}
		if strings.TrimSpace(group) != "" {
			argv = append(argv, "--output-group", strings.TrimSpace(group))
		}
	}
	if fileOutput && r.Log.Mode != "" {
		argv = append(argv, "--output-mode", r.Log.Mode)
	}
	if r.Blocker.Present {
		if r.Blocker.Inline {
			argv = append(argv, "--blocker-inline", r.Blocker.Filter)
		} else {
			argv = append(argv, "--blocker-filter", r.Blocker.Filter)
		}
		argv = append(argv, "--blocker-findtime", r.Blocker.FindTime.String())
		argv = append(argv, "--blocker-bantime", r.Blocker.BanTime.String())
		argv = append(argv, "--blocker-maxretry", strconv.Itoa(r.Blocker.MaxRetry))
		if r.Blocker.Action != "" {
			argv = append(argv, "--blocker-action", r.Blocker.Action)
		}
		if r.Blocker.Unban != "" {
			argv = append(argv, "--blocker-unban-action", r.Blocker.Unban)
		}
		if r.Blocker.IgnoreIP != "" {
			argv = append(argv, "--blocker-ignore-ip", r.Blocker.IgnoreIP)
		}
	}
	if strings.TrimSpace(r.Log.LinesHead) != "" {
		argv = append(argv, "--lines-head", r.Log.LinesHead)
	}
	if r.Log.LinesTail > 0 {
		argv = append(argv, "--lines-tail", strconv.Itoa(r.Log.LinesTail))
	}
	if consoleTS != "" && consoleTS != StandardTimestampFormat {
		argv = append(argv, "--format", consoleTS)
	}
	argv = append(argv, "--", r.Command)
	argv = append(argv, r.Args...)
	return argv
}

func EnvMap(base map[string]string, pairs []Pair) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for _, p := range pairs {
		out[p.Key] = p.Value
	}
	return out
}

const versionExecTimeout = 10 * time.Second

func ResolveVersion(f File, env map[string]string) (string, string) {
	spec := strings.TrimSpace(expand(f.VersionFrom, env))
	if spec == "" {
		return "", ""
	}
	kind, arg, _ := strings.Cut(spec, ":")
	kind, arg = strings.TrimSpace(kind), strings.TrimSpace(arg)
	switch strings.ToLower(kind) {
	case "env":
		if v, ok := lookupEnv(env, arg); ok {
			return applyMatch(f.VersionMatch, v)
		}
		return "", "version env " + arg + " unset"
	case "file":
		raw, err := readFirstLine(arg)
		if err != nil {
			return "", "version file: " + err.Error()
		}
		return applyMatch(f.VersionMatch, raw)
	case "buildlog":
		raw, warn := buildlogVersion(env, arg)
		if warn != "" {
			return "", warn
		}
		return raw, ""
	case "exec":
		raw, warn := execVersion(arg)
		if warn != "" {
			return "", warn
		}
		return applyMatch(f.VersionMatch, raw)
	default:
		return "", "bad version source " + strconv.Quote(spec) + " (want env:|file:|buildlog:|exec:)"
	}
}

func readFirstLine(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(data), "\n")
	return strings.TrimSpace(line), nil
}

func applyMatch(pattern, value string) (string, string) {
	value = strings.TrimSpace(value)
	if pattern == "" {
		if i := strings.IndexByte(value, '\n'); i >= 0 {
			return strings.TrimSpace(value[:i]), ""
		}
		return value, ""
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", "bad version_match: " + err.Error()
	}
	m := re.FindStringSubmatch(value)
	if m == nil {
		return "", "version_match found nothing"
	}
	if len(m) > 1 {
		return m[1], ""
	}
	return m[0], ""
}

func buildlogVersion(env map[string]string, name string) (string, string) {
	image := env["IMAGE_NAME"]
	if image == "" {
		return "", "IMAGE_NAME unset (no build log path)"
	}
	safe := strings.ReplaceAll(image, "/", "_")
	data, err := os.ReadFile("/container/build/" + safe + "/build.log")
	if err != nil {
		data, err = os.ReadFile("container/build/" + safe + "/build.log")
		if err != nil {
			return "", "build log unreadable"
		}
	}
	nameWords := strings.Fields(name)
	var last string
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.Contains(line, "ADD: "+name+" ") {
			continue
		}
		toks := strings.Fields(line)
		ai := -1
		for i, t := range toks {
			if t == "ADD:" {
				ai = i
				break
			}
		}
		if ai < 0 || ai+1+len(nameWords) >= len(toks) {
			continue
		}
		ver := toks[ai+1+len(nameWords)]
		if !strings.ContainsAny(ver, "0123456789") {
			continue
		}
		last = line
	}
	if last == "" {
		return "", "no ADD: " + name + " line in build log"
	}
	toks := strings.Fields(last)
	i := 0
	for i < len(toks) && toks[i] != "ADD:" {
		i++
	}
	if i < len(toks) {
		i++
	}
	i += len(nameWords)
	j := len(toks)
	if j > i && toks[j-1] == "|" {
		j--
	}
	if i >= j {
		return "", "no version token in " + strconv.Quote(last)
	}
	return toks[i], ""
}

func execVersion(spec string) (string, string) {
	args := SplitArgs(spec)
	if len(args) == 0 {
		return "", "empty exec version command"
	}
	path, err := exec.LookPath(args[0])
	if err != nil {
		return "", args[0] + ": not found"
	}
	ctx, cancel := context.WithTimeout(context.Background(), versionExecTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, args[1:]...).CombinedOutput()
	if err != nil {
		return "", "version command failed"
	}
	return strings.TrimSpace(string(out)), ""
}

func Banner(name, version string) string {
	if strings.TrimSpace(version) == "" {
		return "Starting " + name
	}
	return "Starting " + name + " " + strings.TrimSpace(version)
}

var translateLine = regexp.MustCompile(`^\s*([A-Z_][A-Z0-9_]*)\s*=\s*([^#]*?)#\s*([A-Z_][A-Z0-9_]*)`)

func applyTranslate(r *Resolved, translates []string, cur map[string]string) {
	for _, t := range translates {
		data, err := os.ReadFile(expand(t, cur))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			m := translateLine.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			src, def, dst := m[1], strings.TrimSpace(m[2]), m[3]
			val, present := cur[src]
			if !present {
				val = expand(def, cur)
			}
			if _, exists := cur[dst]; exists {
				continue
			}
			cur[dst] = val
			r.Env = append(r.Env, Pair{Key: dst, Value: val})
			if present {
				delete(cur, src)
				kept := r.Env[:0]
				for _, p := range r.Env {
					if p.Key != src {
						kept = append(kept, p)
					}
				}
				for i := len(kept); i < len(r.Env); i++ {
					r.Env[i] = Pair{}
				}
				r.Env = kept
			}
		}
	}
}

func resolveVersionExtra(r *Resolved, f File, env map[string]string) {
	if strings.TrimSpace(f.VersionExtra) == "" {
		return
	}
	ef := f
	ef.VersionFrom = f.VersionExtra
	val, w := ResolveVersion(ef, env)
	if w != "" {
		r.Warnings = append(r.Warnings, w)
		return
	}
	if val == "" {
		return
	}
	if kind, arg, _ := strings.Cut(strings.TrimSpace(f.VersionExtra), ":"); strings.EqualFold(strings.TrimSpace(kind), "buildlog") {
		val = strings.TrimSpace(arg) + " " + val
	}
	r.VersionExtra = val
}

func BannerExtra(name, version, extra string) string {
	line := Banner(name, version)
	if strings.TrimSpace(extra) != "" {
		line += " and " + strings.TrimSpace(extra)
	}
	return line
}

func lookupUserHome(name string) (string, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return "", err
	}
	return u.HomeDir, nil
}

func isUserName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r == '_' || r == '-' || r == '.' ||
			(r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
			return false
		}
	}
	return true
}
