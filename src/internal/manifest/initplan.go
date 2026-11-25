// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// init manifests (init.nfx)
// reference in docs/manifest.md.

package manifest

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nfrastack/nfx/internal/license"
)

type InitFunc struct {
	Name   string
	Params []string
	Body   []*InitStep
}

type InitFile struct {
	Name        string
	Version     string
	Dir         string
	Description string
	EnableEnv   string
	PublishEnv  bool
	Prefix      string
	Aliases     []string
	Link        []string
	Funcs       []*InitFunc
	Run         string
	After       []string
	Before      []string
	Steps       []*InitStep
	Translate   []string
}

type FileGate struct {
	Path       string
	WantExists bool
}

type LoopSpec struct {
	Alt   bool
	From  string
	Key   string
	Pad   int
	Item  string
	Bound int
}

type InitStep struct {
	ID     string
	Op     string
	Fields map[string]string
	Parent *InitStep
	Func   string
	Lists  map[string][]string
	Has    map[string]bool
	After  []string
	Gates  []CondVar
	Files  []FileGate
	Loop   *LoopSpec
	Body   []*InitStep
}

const altLoopOp = "l\u043eop"

var opAliases = map[string]string{
	"ensure_lines": "ensure-lines",
}

var initOps = map[string]bool{
	"create_folder":   true,
	"render_template": true, "update_template": true,
	"transform_var": true, "translate_options": true, "translate": true,
	"sanity_var": true, "require": true,
	"wait_for_port": true, "wait_for_socket": true, "random": true,
	"check_service_initialized": true, "gate": true,
	"exec":       true,
	"stop":       true,
	"calc":       true,
	"write_file": true,
	"symlink":    true, "ln": true,
	"remove": true, "rm": true,
	"ensure-lines": true,
	"install":      true,
	"touch":        true,
	"htpasswd":     true,
	"user":         true,
	"service_stop": true,
	"custom_files": true, "custom_scripts": true,
	"loop": true, altLoopOp: true,
	"message": true,
	"call":    true,
	"wait":    true,
	"env":     true,
	"include": true,
	"ini":     true, "ini_unset": true,
	"json": true, "json_unset": true, "json_get": true,
	"yaml": true, "yaml_unset": true, "yml": true, "yml_unset": true,
	"toml": true, "toml_unset": true,
	"xml": true, "xml_unset": true,
}

var initExecOps = map[string]bool{
	"create_folder": true,
	"exec":          true, "stop": true, "calc": true, "require": true, "sanity_var": true,
	"transform_var": true, "transform": true,
	"env": true, "write_file": true,
	"render_template": true, "update_template": true,
	"translate": true, "symlink": true, "ln": true,
	"remove": true, "rm": true,
	"ensure-lines": true,
	"install":      true,
	"custom_files": true, "custom_scripts": true,
	"touch":        true,
	"htpasswd":     true,
	"user":         true,
	"service_stop": true,
	"call":         true,
	"wait":         true, "wait_for_port": true, "wait_for_socket": true, "random": true,
	"loop": true, altLoopOp: true,
	"message": true,
	"include": true,
	"ini":     true, "ini_unset": true,
	"json": true, "json_unset": true, "json_get": true,
	"yaml": true, "yaml_unset": true, "yml": true, "yml_unset": true,
	"toml": true, "toml_unset": true,
	"xml": true, "xml_unset": true,
}

func splitGateConds(cond string) []string {
	var out []string
	depth := 0
	start := 0
	for i := 0; i < len(cond); i++ {
		if cond[i] == '$' && i+1 < len(cond) && cond[i+1] == '{' {
			depth++
			i++
			continue
		}
		if cond[i] == '}' && depth > 0 {
			depth--
			continue
		}
		if cond[i] == ',' && depth == 0 {
			out = append(out, cond[start:i])
			start = i + 1
		}
	}
	out = append(out, cond[start:])
	return out
}

func ParseInit(data []byte) (*InitFile, error) {
	f := &InitFile{Steps: []*InitStep{}}
	byKey := map[string]*InitStep{}
	funcs := map[string]*InitFunc{}
	funcBodies := map[string]*InitStep{}
	var cur *InitStep
	var curFunc *InitFunc
	var curFresh bool
	var pendingGates []CondVar
	var pendingFiles []FileGate
	inInit := false
	flushPending := func() ([]CondVar, []FileGate) {
		g, fg := pendingGates, pendingFiles
		pendingGates, pendingFiles = nil, nil
		return g, fg
	}
	for ln, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") {
				return nil, fmt.Errorf("line %d: bad section %q (want [section])", ln+1, raw)
			}
			inner := strings.TrimSpace(line[1 : len(line)-1])
			lower := strings.ToLower(inner)
			switch {
			case lower == "init":
				inInit = true
				cur = nil
				continue
			case strings.HasPrefix(lower, "if:"):
				cond := strings.TrimSpace(inner[len("if:"):])
				if cond == "" {
					return nil, fmt.Errorf("line %d: empty condition", ln+1)
				}
				trailing := cur != nil && curFresh
				if strings.HasPrefix(strings.ToLower(cond), "file:") {
					rest := strings.TrimSpace(cond[len("file:"):])
					idx := strings.LastIndexByte(rest, '=')
					if idx < 0 {
						return nil, fmt.Errorf("line %d: bad file gate %q (want [if:file:PATH=exists|missing])", ln+1, raw)
					}
					path := strings.TrimSpace(rest[:idx])
					want := strings.TrimSpace(rest[idx+1:])
					var fg FileGate
					switch strings.ToLower(want) {
					case "exists":
						fg = FileGate{Path: path, WantExists: true}
					case "missing":
						fg = FileGate{Path: path, WantExists: false}
					default:
						return nil, fmt.Errorf("line %d: bad file gate %q (want exists|missing)", ln+1, raw)
					}
					if trailing {
						cur.Files = append(cur.Files, fg)
					} else {
						pendingFiles = append(pendingFiles, fg)
					}
					continue
				}
				for _, req := range splitGateConds(cond) {
					req = strings.TrimSpace(req)
					k, v, ok := strings.Cut(req, "=")
					kTrim := strings.TrimSpace(k)
					if strings.EqualFold(kTrim, "text") {
						vPreserved := v
						if strings.HasPrefix(vPreserved, " ") {
							vPreserved = vPreserved[1:]
						}
						vPreserved = strings.TrimSuffix(vPreserved, "\r")
						k, v = kTrim, vPreserved
					} else {
						k, v = strings.TrimSpace(k), stripInlineComment(strings.TrimSpace(v))
					}
					if !ok || k == "" {
						return nil, fmt.Errorf("line %d: bad condition %q (want [if:VAR=value,...] or [if:VAR!=value])", ln+1, raw)
					}
					neg := false
					if strings.HasSuffix(k, "!") {
						neg = true
						k = strings.TrimSpace(strings.TrimSuffix(k, "!"))
						if k == "" {
							return nil, fmt.Errorf("line %d: bad condition %q (want [if:VAR=value,...])", ln+1, raw)
						}
					}
					cv := CondVar{Var: k, Value: v, Neg: neg}
					if trailing {
						cur.Gates = append(cur.Gates, cv)
					} else {
						pendingGates = append(pendingGates, cv)
					}
				}
				continue
			case strings.HasPrefix(lower, "func."):
				rest := strings.TrimSpace(inner[len("func."):])
				if rest == "" || strings.HasSuffix(lower, ".body.") {
					return nil, fmt.Errorf("line %d: bad func section %q (want [func.NAME] or [func.NAME.body.ID])", ln+1, raw)
				}
				var hostFunc *InitFunc
				var hostStep *InitStep
				var bodyID string
				best := -1
				for lname, fn := range funcs {
					if prefix := lname + ".body."; strings.HasPrefix(strings.ToLower(rest), prefix) && len(lname) > best {
						hostFunc, bodyID, best = fn, rest[len(prefix):], len(lname)
					}
				}
				for path, bst := range funcBodies {
					if prefix := strings.ToLower(path) + ".body."; strings.HasPrefix(strings.ToLower(rest), prefix) && len(path) > best {
						hostStep, bodyID, best = bst, rest[len(prefix):], len(path)
						hostFunc = nil
					}
				}
				if hostFunc == nil && hostStep == nil {
					if strings.Contains(strings.ToLower(rest), ".body.") {
						return nil, fmt.Errorf("line %d: no such func for body %q (define the parent first)", ln+1, rest)
					}
					if _, dup := funcs[strings.ToLower(rest)]; dup {
						return nil, fmt.Errorf("line %d: duplicate func %q", ln+1, rest)
					}
					fn := &InitFunc{Name: rest}
					f.Funcs = append(f.Funcs, fn)
					funcs[strings.ToLower(rest)] = fn
					cur = nil
					curFunc = fn
					curFresh = false
					continue
				}
				if bodyID == "" {
					return nil, fmt.Errorf("line %d: empty body step id", ln+1)
				}
				if _, dup := byKey[rest]; dup {
					return nil, fmt.Errorf("line %d: duplicate step %q", ln+1, rest)
				}
				if _, dup := funcBodies[rest]; dup {
					return nil, fmt.Errorf("line %d: duplicate step %q", ln+1, rest)
				}
				st := &InitStep{
					ID:     rest,
					Fields: map[string]string{},
					Lists:  map[string][]string{},
					Has:    map[string]bool{},
				}
				g, fg := flushPending()
				st.Gates, st.Files = g, fg
				if hostStep != nil {
					st.Parent = hostStep
					st.Func = hostStep.Func
					hostStep.Body = append(hostStep.Body, st)
				} else {
					st.Func = hostFunc.Name
					hostFunc.Body = append(hostFunc.Body, st)
				}
				funcBodies[rest] = st
				cur = st
				curFunc = nil
				curFresh = true
				continue
			case strings.HasPrefix(lower, "step."):
				rest := inner[len("step."):]
				var parent *InitStep
				bodyID := ""
				best := -1
				for key, st := range byKey {
					prefix := key + ".body."
					if strings.HasPrefix(rest, prefix) && len(key) > best {
						parent = st
						bodyID = rest[len(prefix):]
						best = len(key)
					}
				}
				if parent != nil {
					if bodyID == "" {
						return nil, fmt.Errorf("line %d: empty body step id", ln+1)
					}
					st := &InitStep{
						ID:     parent.ID + ".body." + bodyID,
						Fields: map[string]string{},
						Lists:  map[string][]string{},
						Has:    map[string]bool{},
						Parent: parent,
					}
					g, fg := flushPending()
					st.Gates, st.Files = g, fg
					parent.Body = append(parent.Body, st)
					curFresh = true
					path := parentPath(parent) + ".body." + bodyID
					if _, dup := byKey[path]; dup {
						return nil, fmt.Errorf("line %d: duplicate step %q", ln+1, rest)
					}
					byKey[path] = st
					cur = st
					curFresh = true
					continue
				}
				id := rest
				if id == "" {
					return nil, fmt.Errorf("line %d: empty step id", ln+1)
				}
				if _, dup := byKey[id]; dup {
					return nil, fmt.Errorf("line %d: duplicate step %q", ln+1, id)
				}
				st := &InitStep{
					ID:     id,
					Fields: map[string]string{},
					Lists:  map[string][]string{},
					Has:    map[string]bool{},
				}
				g, fg := flushPending()
				st.Gates, st.Files = g, fg
				f.Steps = append(f.Steps, st)
				byKey[id] = st
				cur = st
				curFresh = true
				continue
			default:
				return nil, fmt.Errorf("line %d: unknown section %q", ln+1, raw)
			}
		}
		curFresh = false
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("line %d: bad line %q (want KEY=value)", ln+1, raw)
		}
		kTrim := strings.TrimSpace(k)
		if strings.EqualFold(kTrim, "text") {
			vPreserved := v
			if strings.HasPrefix(vPreserved, " ") {
				vPreserved = vPreserved[1:]
			}
			vPreserved = strings.TrimSuffix(vPreserved, "\r")
			k, v = kTrim, vPreserved
		} else {
			k, v = strings.TrimSpace(k), stripInlineComment(strings.TrimSpace(v))
		}
		if k == "" {
			return nil, fmt.Errorf("line %d: empty key", ln+1)
		}
		if cur == nil {
			if curFunc != nil {
				if strings.ToLower(k) != "param" {
					return nil, fmt.Errorf("line %d: only param: allowed directly under [func %s]", ln+1, curFunc.Name)
				}
				if strings.TrimSpace(v) == "" {
					return nil, fmt.Errorf("line %d: empty param name", ln+1)
				}
				curFunc.Params = append(curFunc.Params, strings.TrimSpace(v))
				continue
			}
			if !inInit {
				return nil, fmt.Errorf("line %d: entry outside any section", ln+1)
			}
			switch strings.ToLower(k) {
			case "name":
				f.Name = v
			case "manifest_version":
				f.Version = v
			case "dir":
				f.Dir = v
			case "run":
				f.Run = v
			case "after":
				f.After = append(f.After, v)
			case "before":
				f.Before = append(f.Before, v)
			case "translate":
				f.Translate = append(f.Translate, v)
			case "enable_env":
				f.EnableEnv = v
			case "publish_env":
				f.PublishEnv = isTrueWord(v)
			case "prefix":
				f.Prefix = v
			case "description":
				f.Description = v
			case "aliases":
				for _, a := range strings.Split(v, ",") {
					if a = strings.TrimSpace(a); a != "" {
						if !ValidPluginName(a) {
							return nil, fmt.Errorf("line %d: bad [init] alias %q", ln+1, a)
						}
						f.Aliases = append(f.Aliases, a)
					}
				}
			case "link":
				for _, l := range strings.Split(v, ",") {
					if l = strings.TrimSpace(l); l != "" {
						if !ValidPluginName(l) {
							return nil, fmt.Errorf("line %d: bad [init] link name %q", ln+1, l)
						}
						f.Link = append(f.Link, l)
					}
				}
			default:
				return nil, fmt.Errorf("line %d: unknown [init] key %q", ln+1, k)
			}
			continue
		}
		lk := strings.ToLower(k)
		if lk == "after" {
			cur.After = append(cur.After, v)
			continue
		}
		if lk == "text" || lk == "set" || lk == "match" {
			cur.Lists[lk] = append(cur.Lists[lk], v)
			cur.Has[lk] = true
			continue
		}
		if cur.Has[lk] {
			return nil, fmt.Errorf("line %d: duplicate key %q in step %q (only text/set/match/after repeat)", ln+1, k, cur.ID)
		}
		cur.Has[lk] = true
		if lk == "op" {
			if alias, ok := opAliases[v]; ok {
				v = alias
			}
			cur.Op = v
			continue
		}
		cur.Fields[lk] = v
	}
	if len(pendingGates) > 0 || len(pendingFiles) > 0 {
		return nil, fmt.Errorf("trailing [if:] gates with no following step")
	}
	return f, nil
}

func parentPath(st *InitStep) string {
	if st.Parent == nil {
		return st.ID
	}
	return parentPath(st.Parent) + ".body." + bodyLeaf(st.ID)
}

func bodyLeaf(id string) string {
	if i := strings.LastIndex(id, ".body."); i >= 0 {
		return id[i+len(".body."):]
	}
	return id
}

func ValidateInit(f *InitFile) error {
	if strings.TrimSpace(f.Version) != "1" {
		return fmt.Errorf("unsupported init manifest version %q (want 1)", f.Version)
	}
	switch strings.ToLower(strings.TrimSpace(f.Run)) {
	case "", "first", "parallel", "sequential":
	default:
		return fmt.Errorf("bad [init] run %q (want first|parallel|sequential)", f.Run)
	}
	ids := map[string]*InitStep{}
	var walk func(st *InitStep) error
	walk = func(st *InitStep) error {
		if _, dup := ids[st.ID]; dup {
			return fmt.Errorf("duplicate step id %q", st.ID)
		}
		ids[st.ID] = st
		op := strings.ToLower(st.Op)
		if st.Op == "" {
			return fmt.Errorf("step %q: missing op", st.ID)
		}
		if st.Op == "floop" {
			return fmt.Errorf("step %q: op floop renamed to loop", st.ID)
		}
		if !initOps[op] && st.Op != altLoopOp {
			return fmt.Errorf("step %q: unknown op %q", st.ID, st.Op)
		}
		if st.Op == altLoopOp {
			op = "loop"
		}
		switch strings.ToLower(st.OnFailField()) {
		case "", "exit", "warn":
		default:
			return fmt.Errorf("step %q: bad on-fail %q (want exit|warn)", st.ID, st.Fields["on-fail"])
		}
		if len(st.After) > 0 && (st.Parent != nil || st.Func != "") {
			return fmt.Errorf("step %q: after: not allowed in loop/func bodies (bodies run in lexical order)", st.ID)
		}
		switch strings.ToLower(st.OnItemFailField()) {
		case "", "abort", "skip":
		default:
			return fmt.Errorf("step %q: bad on-item-fail %q (want abort|skip)", st.ID, st.Fields["on-item-fail"])
		}
		if st.Has["on-item-fail"] && op != "loop" {
			return fmt.Errorf("step %q: on-item-fail only allowed on loop steps", st.ID)
		}
		if op == "loop" {
			spec, err := parseLoop(st)
			if err != nil {
				return fmt.Errorf("step %q: %v", st.ID, err)
			}
			st.Loop = spec
		} else if len(st.Body) > 0 {
			return fmt.Errorf("step %q: body steps only allowed under loop (op is %q)", st.ID, st.Op)
		}
		switch op {
		case "require", "sanity_var":
			if !st.Has["var"] {
				return fmt.Errorf("step %q: require needs var", st.ID)
			}
			if !st.Has["message"] {
				return fmt.Errorf("step %q: require needs message", st.ID)
			}
		case "transform_var", "transform":
			fv := strings.ToLower(strings.TrimSpace(st.Fields["from"]))
			isTonum := strings.HasPrefix(fv, "tonum_")
			if fv != "file" && fv != "env" && fv != "populate" && fv != "bool" && !isTonum {
				return fmt.Errorf("step %q: transform_var needs from file|env|populate|tonum_NN|bool", st.ID)
			}
			if fv == "populate" {
				if len(st.Lists["set"]) == 0 {
					return fmt.Errorf("step %q: transform_var populate needs repeatable set = DEST=SRC[|FB,..]", st.ID)
				}
				break
			}
			if !st.Has["vars"] {
				return fmt.Errorf("step %q: transform_var needs vars (comma list)", st.ID)
			}
		case "render_template":
			for _, k := range []string{"src", "dest"} {
				if !st.Has[k] {
					return fmt.Errorf("step %q: render_template needs src and dest (vars optional)", st.ID)
				}
			}
		case "update_template":
			for _, k := range []string{"files", "vars"} {
				if !st.Has[k] {
					return fmt.Errorf("step %q: update_template needs files, vars", st.ID)
				}
			}
		case "translate":
			if !st.Has["translate"] && !st.Has["file"] {
				return fmt.Errorf("step %q: translate needs a defaults file (translate = path or file = path)", st.ID)
			}
		case "wait":
			if !st.Has["type"] {
				return fmt.Errorf("step %q: wait needs type (tcp|http|file|dir|socket|mysql|pgsql)", st.ID)
			}
		case "remove", "rm":
			if !st.Has["path"] {
				return fmt.Errorf("step %q: remove needs path", st.ID)
			}
		case "ensure-lines":
			if !st.Has["file"] || len(st.Lists["text"]) == 0 {
				return fmt.Errorf("step %q: ensure-lines needs file + text", st.ID)
			}
		case "touch":
			if !st.Has["file"] {
				return fmt.Errorf("step %q: touch needs file", st.ID)
			}
		case "htpasswd":
			for _, k := range []string{"file", "user", "pass"} {
				if !st.Has[k] {
					return fmt.Errorf("step %q: htpasswd needs file, user, pass", st.ID)
				}
			}
		case "symlink", "ln":
			for _, k := range []string{"src", "dest"} {
				if !st.Has[k] {
					return fmt.Errorf("step %q: symlink needs src, dest", st.ID)
				}
			}
		case "install":
			for _, k := range []string{"src", "dest"} {
				if !st.Has[k] {
					return fmt.Errorf("step %q: install needs src, dest", st.ID)
				}
			}
		case "custom_files":
			for _, k := range []string{"src", "dest"} {
				if !st.Has[k] {
					return fmt.Errorf("step %q: custom_files needs src, dest", st.ID)
				}
			}
		case "custom_scripts":
			if !st.Has["dir"] {
				return fmt.Errorf("step %q: custom_scripts needs dir", st.ID)
			}
		case "env":
			if len(st.Lists["set"]) == 0 && !st.Has["file"] {
				return fmt.Errorf("step %q: env needs set = K=V and/or file = path", st.ID)
			}
			for _, set := range st.Lists["set"] {
				k, _, ok := strings.Cut(set, "=")
				if !ok || strings.TrimSpace(k) == "" {
					return fmt.Errorf("step %q: bad set %q (want K=V)", st.ID, set)
				}
			}
		case "write_file":
			if !st.Has["file"] {
				return fmt.Errorf("step %q: write needs file", st.ID)
			}
			if len(st.Lists["text"]) == 0 {
				return fmt.Errorf("step %q: write needs text", st.ID)
			}
		case "exec":
			if !st.Has["command"] {
				return fmt.Errorf("step %q: exec needs command", st.ID)
			}
		case "calc":
			if len(st.Lists["set"]) == 0 {
				return fmt.Errorf("step %q: calc needs repeatable set = VAR=EXPR", st.ID)
			}
			for _, kv := range st.Lists["set"] {
				k, v, ok := strings.Cut(kv, "=")
				if !ok || strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
					return fmt.Errorf("step %q: bad calc %q (want set = VAR=EXPR)", st.ID, kv)
				}
			}
		case "user":
			if !st.Has["user"] {
				return fmt.Errorf("step %q: user_ensure needs user", st.ID)
			}
		case "create_folder", "mkdir":
			if !st.Has["path"] {
				return fmt.Errorf("step %q: create_folder needs path", st.ID)
			}
		case "call":
			if !st.Has["func"] {
				return fmt.Errorf("step %q: call needs func", st.ID)
			}
			for _, set := range st.Lists["set"] {
				k, _, ok := strings.Cut(set, "=")
				if !ok || strings.TrimSpace(k) == "" {
					return fmt.Errorf("step %q: bad set %q (want K=V)", st.ID, set)
				}
			}
		}
		for _, b := range st.Body {
			if err := walk(b); err != nil {
				return err
			}
		}
		return nil
	}
	for _, st := range f.Steps {
		if err := walk(st); err != nil {
			return err
		}
	}
	top := map[string]bool{}
	for _, st := range f.Steps {
		top[st.ID] = true
	}
	for _, st := range f.Steps {
		for _, dep := range st.After {
			if !top[dep] {
				return fmt.Errorf("step %q: after target %q does not exist", st.ID, dep)
			}
		}
	}
	if err := checkInitCycles(f.Steps); err != nil {
		return err
	}
	for _, fn := range f.Funcs {
		for _, bst := range fn.Body {
			if err := walk(bst); err != nil {
				return err
			}
		}
	}
	if err := checkInitCalls(f); err != nil {
		return err
	}
	if len(f.Translate) > 0 {
		return fmt.Errorf("translate not yet implemented (remove translate or wait for a later pilot)")
	}
	return nil
}

func checkInitCalls(f *InitFile) error {
	byName := map[string]*InitFunc{}
	for _, fn := range f.Funcs {
		byName[strings.ToLower(fn.Name)] = fn
	}
	var calls []*InitStep
	var collect func(st *InitStep)
	collect = func(st *InitStep) {
		if strings.ToLower(st.Op) == "call" {
			calls = append(calls, st)
		}
		for _, b := range st.Body {
			collect(b)
		}
	}
	for _, st := range f.Steps {
		collect(st)
	}
	for _, fn := range f.Funcs {
		for _, bst := range fn.Body {
			collect(bst)
		}
	}
	for _, st := range calls {
		fn, ok := byName[strings.ToLower(strings.TrimSpace(st.Fields["func"]))]
		if !ok {
			continue
		}
		given := map[string]bool{}
		for _, set := range st.Lists["set"] {
			k, _, _ := strings.Cut(set, "=")
			given[strings.TrimSpace(k)] = true
		}
		want := map[string]bool{}
		for _, p := range fn.Params {
			want[p] = true
			if !given[p] {
				return fmt.Errorf("step %q: call of func %q missing param %q", st.ID, fn.Name, p)
			}
		}
		for g := range given {
			if !want[g] {
				return fmt.Errorf("step %q: call of func %q has unknown param %q", st.ID, fn.Name, g)
			}
		}
	}
	edges := map[string][]string{}
	var refs func(st *InitStep, into *[]string)
	refs = func(st *InitStep, into *[]string) {
		if strings.ToLower(st.Op) == "call" {
			*into = append(*into, strings.ToLower(strings.TrimSpace(st.Fields["func"])))
		}
		for _, b := range st.Body {
			refs(b, into)
		}
	}
	for _, fn := range f.Funcs {
		var out []string
		for _, bst := range fn.Body {
			refs(bst, &out)
		}
		edges[strings.ToLower(fn.Name)] = out
	}
	const (
		white = 0
		grey  = 1
		black = 2
	)
	color := map[string]int{}
	var visit func(name string, stack []string) error
	visit = func(name string, stack []string) error {
		color[name] = grey
		for _, next := range edges[name] {
			if color[next] == grey {
				return fmt.Errorf("func call cycle: %s -> %s", strings.Join(append(stack, name), " -> "), next)
			}
			if color[next] == white {
				if err := visit(next, append(stack, name)); err != nil {
					return err
				}
			}
		}
		color[name] = black
		return nil
	}
	for _, fn := range f.Funcs {
		if lname := strings.ToLower(fn.Name); color[lname] == white {
			if err := visit(lname, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func (st *InitStep) OnFailField() string {
	return st.Fields["on-fail"]
}

func (st *InitStep) OnItemFailField() string {
	return st.Fields["on-item-fail"]
}

func parseLoop(st *InitStep) (*LoopSpec, error) {
	spec := &LoopSpec{Alt: st.Op == altLoopOp}
	from, ok := st.Fields["from"], st.Has["from"]
	if !ok || strings.TrimSpace(from) == "" {
		return nil, fmt.Errorf("loop needs from (env-prefix:PREFIX or list:EXPR)")
	}
	spec.From = from
	lower := strings.ToLower(from)
	switch {
	case strings.HasPrefix(lower, "files:"):
		if strings.TrimSpace(from[len("files:"):]) == "" {
			return nil, fmt.Errorf("loop from files: needs a glob")
		}
		if st.Has["key"] {
			return nil, fmt.Errorf("loop from files: takes no key")
		}
	case strings.HasPrefix(lower, "dirs:"):
		if strings.TrimSpace(from[len("dirs:"):]) == "" {
			return nil, fmt.Errorf("loop from dirs: needs a glob")
		}
		if st.Has["key"] {
			return nil, fmt.Errorf("loop from dirs: takes no key")
		}
	case strings.HasPrefix(lower, "env-prefix:"):
		prefix := strings.TrimSuffix(strings.TrimSpace(from[len("env-prefix:"):]), "_")
		if prefix == "" {
			return nil, fmt.Errorf("loop from env-prefix: needs a PREFIX")
		}
		if !st.Has["key"] || strings.TrimSpace(st.Fields["key"]) == "" {
			return nil, fmt.Errorf("loop from env-prefix: needs key (existence suffix)")
		}
		spec.Key = st.Fields["key"]
	case strings.HasPrefix(lower, "list:"):
		if st.Has["key"] {
			return nil, fmt.Errorf("loop from list: takes no key")
		}
	case strings.HasPrefix(lower, "lines:"):
		if strings.TrimSpace(from[len("lines:"):]) == "" {
			return nil, fmt.Errorf("loop from lines: needs a path")
		}
	case strings.HasPrefix(lower, "scan:"):
		pat := strings.TrimSpace(from[len("scan:"):])
		if pat == "" {
			return nil, fmt.Errorf("loop from scan: needs a regexp")
		}
		if _, err := regexp.Compile(pat); err != nil {
			return nil, fmt.Errorf("loop from scan: bad regexp %q", pat)
		}
		if st.Has["key"] {
			spec.Key = st.Fields["key"]
		}
	default:
		return nil, fmt.Errorf("loop from must be env-prefix:PREFIX, list:EXPR, files:GLOB, dirs:GLOB, lines:PATH, or scan:REGEXP")
	}
	pad := 2
	if st.Has["pad"] {
		n, err := strconv.Atoi(strings.TrimSpace(st.Fields["pad"]))
		if err != nil || n < 0 || n > 3 {
			return nil, fmt.Errorf("loop pad must be 0..3")
		}
		pad = n
	}
	spec.Pad = pad
	switch pad {
	case 0:
		spec.Bound = 99
	case 1:
		spec.Bound = 9
	case 2:
		spec.Bound = 99
	default:
		spec.Bound = 999
	}
	item := "ITEM"
	if st.Has["item"] {
		item = strings.TrimSpace(st.Fields["item"])
		if item == "" {
			return nil, fmt.Errorf("loop item must be non-empty")
		}
	}
	spec.Item = item
	return spec, nil
}

func checkInitCycles(steps []*InitStep) error {
	const (
		white = 0
		gray  = 1
		black = 2
	)
	color := map[string]int{}
	byID := map[string]*InitStep{}
	for _, st := range steps {
		byID[st.ID] = st
	}
	var visit func(st *InitStep, stack []string) error
	visit = func(st *InitStep, stack []string) error {
		color[st.ID] = gray
		stack = append(stack, st.ID)
		for _, dep := range st.After {
			switch color[dep] {
			case gray:
				return fmt.Errorf("after: dependency cycle: %s -> %s", strings.Join(stack, " -> "), dep)
			case white:
				if err := visit(byID[dep], stack); err != nil {
					return err
				}
			}
		}
		color[st.ID] = black
		return nil
	}
	for _, st := range steps {
		if color[st.ID] == white {
			if err := visit(st, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func OrderInit(steps []*InitStep) []*InitStep {
	indeg := map[string]int{}
	deps := map[string][]string{}
	byID := map[string]*InitStep{}
	for _, st := range steps {
		byID[st.ID] = st
	}
	for _, st := range steps {
		seen := map[string]bool{}
		for _, dep := range st.After {
			if byID[dep] == nil || seen[dep] {
				continue
			}
			seen[dep] = true
			indeg[st.ID]++
			deps[dep] = append(deps[dep], st.ID)
		}
	}
	var ready []*InitStep
	for _, st := range steps {
		if indeg[st.ID] == 0 {
			ready = append(ready, st)
		}
	}
	var out []*InitStep
	for len(ready) > 0 {
		st := ready[0]
		ready = ready[1:]
		out = append(out, st)
		for _, next := range deps[st.ID] {
			indeg[next]--
			if indeg[next] == 0 {
				ready = insertInitOrdered(ready, byID[next], steps)
			}
		}
	}
	return out
}

func insertInitOrdered(ready []*InitStep, st *InitStep, fileOrder []*InitStep) []*InitStep {
	pos := map[string]int{}
	for i, s := range fileOrder {
		pos[s.ID] = i
	}
	i := 0
	for i < len(ready) && pos[ready[i].ID] < pos[st.ID] {
		i++
	}
	ready = append(ready, nil)
	copy(ready[i+1:], ready[i:])
	ready[i] = st
	return ready
}

type LoopItem struct {
	Index  string
	Num    int
	Values map[string]string
}

func EnumerateLoop(spec *LoopSpec, env map[string]string) []LoopItem {
	lower := strings.ToLower(spec.From)
	if strings.HasPrefix(lower, "scan:") {
		pat := strings.TrimSpace(expand(spec.From[len("scan:"):], env))
		rx, err := regexp.Compile("(?i)" + pat)
		if err != nil {
			return nil
		}
		var out []LoopItem
		if spec.Key != "" {
			key := strings.ToUpper(spec.Key)
			seen := map[string]bool{}
			for k := range env {
				uk := strings.ToUpper(k)
				if !rx.MatchString(k) || !strings.HasSuffix(uk, "_"+key) {
					continue
				}
				idx := k[:len(k)-len(key)-1]
				if seen[idx] {
					continue
				}
				seen[idx] = true
				vals := map[string]string{}
				pfx := strings.ToUpper(idx) + "_"
				for kk, vv := range env {
					if strings.HasPrefix(strings.ToUpper(kk), pfx) {
						vals[strings.ToUpper(kk[len(pfx):])] = vv
					}
				}
				out = append(out, LoopItem{Index: idx, Values: vals})
			}
			sort.Slice(out, func(i, j int) bool { return out[i].Index < out[j].Index })
			for i := range out {
				out[i].Num = i + 1
			}
			return out
		}
		for k, v := range env {
			if rx.MatchString(k) {
				out = append(out, LoopItem{Index: k, Values: map[string]string{"VALUE": v}})
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Index < out[j].Index })
		for i := range out {
			out[i].Num = i + 1
		}
		return out
	}
	if strings.HasPrefix(lower, "dirs:") {
		pattern := strings.TrimSpace(expand(spec.From[len("dirs:"):], env))
		matches, _ := filepath.Glob(pattern)
		var out []LoopItem
		for _, m := range matches {
			fi, err := os.Stat(m)
			if err != nil || !fi.IsDir() {
				continue
			}
			out = append(out, LoopItem{Index: m, Num: len(out) + 1, Values: map[string]string{}})
		}
		return out
	}
	if strings.HasPrefix(lower, "files:") {
		pattern := strings.TrimSpace(expand(spec.From[len("files:"):], env))
		matches, _ := filepath.Glob(pattern)
		var out []LoopItem
		for _, m := range matches {
			fi, err := os.Stat(m)
			if err != nil || fi.IsDir() {
				continue
			}
			out = append(out, LoopItem{Index: m, Num: len(out) + 1, Values: map[string]string{}})
		}
		return out
	}
	if strings.HasPrefix(lower, "lines:") {
		path := strings.TrimSpace(expand(spec.From[len("lines:"):], env))
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		var out []LoopItem
		for _, ln := range strings.Split(string(data), "\n") {
			ln = strings.TrimSpace(ln)
			if ln == "" || strings.HasPrefix(ln, "#") {
				continue
			}
			out = append(out, LoopItem{Index: ln, Num: len(out) + 1, Values: map[string]string{}})
		}
		return out
	}
	if strings.HasPrefix(lower, "list:") {
		expr := expand(strings.TrimSpace(spec.From[len("list:"):]), env)
		var out []LoopItem
		for _, w := range strings.FieldsFunc(expr, func(r rune) bool {
			return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == ','
		}) {
			if w == "" {
				continue
			}
			out = append(out, LoopItem{Index: w, Num: len(out) + 1, Values: map[string]string{}})
		}
		return out
	}
	prefix := strings.TrimSuffix(strings.TrimSpace(spec.From[len("env-prefix:"):]), "_")
	var out []LoopItem
	for i := 1; i <= spec.Bound; i++ {
		var idx string
		if spec.Pad == 0 {
			idx = strconv.Itoa(i)
		} else {
			idx = fmt.Sprintf("%0*d", spec.Pad, i)
		}
		forms := []string{idx}
		for _, f := range []string{strconv.Itoa(i), fmt.Sprintf("%02d", i)} {
			if f != idx {
				forms = append(forms, f)
			}
		}
		found := false
		for _, f := range forms {
			if v, ok := lookupEnv(env, prefix+"_"+f+"_"+spec.Key); ok && strings.TrimSpace(v) != "" {
				found = true
				break
			}
		}
		if !found {
			continue
		}
		vals := map[string]string{}
		for fi := len(forms) - 1; fi >= 0; fi-- {
			pfx := prefix + "_" + forms[fi] + "_"
			for k, val := range env {
				if len(k) > len(pfx) && strings.HasPrefix(strings.ToUpper(k), strings.ToUpper(pfx)) {
					vals[strings.ToUpper(k[len(pfx):])] = val
				}
			}
		}
		out = append(out, LoopItem{Index: idx, Num: i, Values: vals})
	}
	return out
}

func OverlayLoop(base map[string]string, ns string, item LoopItem) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	upper := strings.ToUpper(ns)
	out["ITEM"] = item.Index
	out["ITEM.INDEX"] = strconv.Itoa(item.Num)
	for suffix, v := range item.Values {
		out["ITEM."+suffix] = v
	}
	if upper != "ITEM" {
		out[upper] = item.Index
		out[upper+".INDEX"] = strconv.Itoa(item.Num)
		for suffix, v := range item.Values {
			out[upper+"."+suffix] = v
		}
	}
	return out
}

var initCommonFields = map[string]bool{
	"name": true, "on-fail": true, "on-item-fail": true,
	"run-as": true, "quiet": true, "timeout": true,
	"announce": true, "info": true, "prefix": true,
}

var initOpFields = map[string][]string{
	"create_folder":     {"mode", "owner", "path"},
	"mkdir":             {"mode", "owner", "path"},
	"exec":              {"as", "background", "capture", "capture-stderr", "capture-take", "command", "dir", "prefix", "stdin"},
	"write_file":        {"append", "as", "file", "mode", "owner", "text"},
	"install":           {"as", "dest", "mode", "owner", "src"},
	"copy":              {"as", "dest", "owner", "src"},
	"touch":             {"as", "file", "mode", "owner"},
	"remove":            {"path", "recursive"},
	"rm":                {"path", "recursive"},
	"symlink":           {"dest", "src"},
	"ln":                {"dest", "src"},
	"render_template":   {"dest", "mode", "newline", "src", "vars"},
	"update_template":   {"files", "newline", "vars"},
	"transform_var":     {"from", "vars", "mandatory", "set", "fallback", "as", "case"},
	"transform":         {"from", "vars", "mandatory", "set", "fallback", "as", "case"},
	"translate":         {"file", "translate"},
	"translate_options": {"file", "translate"},
	"htpasswd":          {"file", "pass", "plain", "user"},
	"ensure-lines":      {"file", "match", "text"},
	"ini":               {"file", "key", "section", "value"},
	"ini_unset":         {"file", "key", "path", "section"},
	"wait":              {"type", "interval", "retries", "host", "port", "url", "path", "user", "pass"},
	"wait_for_port":     {"type", "interval", "retries", "host", "port", "url", "path", "user", "pass"},
	"wait_for_socket":   {"type", "interval", "retries", "host", "port", "url", "path", "user", "pass"},
	"service_stop":      {"name"},
	"random":            {"kind", "length", "var"},
	"require":           {"message", "var"},
	"sanity_var":        {"message", "var"},
	"env":               {"file", "set"},
	"json_get":          {"as", "file", "key", "path", "var"},
	"message":           {"level", "message", "text"},
	"user":              {"user", "uid", "gid", "group", "groups", "home", "shell", "system", "no-home"},
	"call":              {"func", "set"},
	"include":           {"file"},
	"loop":              {"from", "item", "vars", "key", "pad", "on-item-fail"},
	"calc":              {"set"},
	"custom_files":      {"as", "dest", "owner", "src"},
	"custom_scripts":    {"dir"},
}

func FieldWarnings(f *InitFile) []string {
	var warns []string
	var walk func(st *InitStep)
	walk = func(st *InitStep) {
		op := strings.ToLower(strings.TrimSpace(st.Op))
		if op == altLoopOp {
			op = "loop"
		}
		if known, checked := initOpFields[op]; checked {
			allowed := map[string]bool{}
			for k := range initCommonFields {
				allowed[k] = true
			}
			for _, k := range known {
				allowed[k] = true
			}
			for k := range st.Fields {
				if !allowed[k] {
					warns = append(warns, fmt.Sprintf("step %q: field %q is not read by op %q", st.ID, k, op))
				}
			}
			for k := range st.Lists {
				if !allowed[k] {
					warns = append(warns, fmt.Sprintf("step %q: field %q is not read by op %q", st.ID, k, op))
				}
			}
		}
		for _, b := range st.Body {
			walk(b)
		}
	}
	for _, st := range f.Steps {
		walk(st)
	}
	for _, fn := range f.Funcs {
		for _, st := range fn.Body {
			walk(st)
		}
	}
	return warns
}

func CheckFields(f *InitFile) error {
	warns := FieldWarnings(f)
	if len(warns) == 0 {
		return nil
	}
	if isTrueWord(os.Getenv("NFX_MANIFEST_STRICT")) {
		return fmt.Errorf("%s", strings.Join(warns, "; "))
	}
	for _, w := range warns {
		fmt.Fprintf(os.Stderr, "[manifest] warning: %s\n", w)
	}
	return nil
}

func LoadDefaults(data []byte, env map[string]string, protected map[string]bool) (notes []string, sources []string, advReq bool, err error) {
	type caseFrame struct {
		word    string
		matched bool
		active  bool
	}
	var cases []caseFrame
	inCase := func() bool { return len(cases) > 0 }
	for ln, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if !inCase() && strings.HasPrefix(line, "case ") && strings.HasSuffix(line, " in") {
			word := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "case "), " in"))
			cases = append(cases, caseFrame{word: stripQuotes(expand(word, env))})
			notes = append(notes, fmt.Sprintf("line %d: case %q entered (shell-sourced branches evaluated)", ln+1, cases[len(cases)-1].word))
			continue
		}
		if inCase() {
			top := &cases[len(cases)-1]
			if line == "esac" || strings.HasPrefix(line, "esac ") || strings.HasPrefix(line, "esac;") {
				cases = cases[:len(cases)-1]
				continue
			}
			if strings.HasPrefix(line, "case ") && strings.HasSuffix(line, " in") {
				word := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "case "), " in"))
				cases = append(cases, caseFrame{word: stripQuotes(expand(word, env))})
				notes = append(notes, fmt.Sprintf("line %d: nested case %q entered", ln+1, cases[len(cases)-1].word))
				continue
			}
			if !strings.Contains(line, "=") && strings.HasSuffix(strings.TrimSpace(line), ")") {
				pat := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(line), ")"))
				top.active = false
				if !top.matched {
					for _, alt := range strings.Split(pat, "|") {
						if ok, _ := pathMatch(strings.TrimSpace(alt), top.word); ok {
							top.matched, top.active = true, true
							break
						}
					}
				}
				notes = append(notes, fmt.Sprintf("line %d: case branch %q %s", ln+1, pat, map[string]string{"true": "taken", "false": "skipped"}[fmt.Sprint(top.active)]))
				continue
			}
			if line == ";;" || (!strings.Contains(line, "=") && strings.HasSuffix(line, ";;")) || line == ":" {
				top.active = false
				continue
			}
			if !top.active {
				notes = append(notes, fmt.Sprintf("line %d: case branch body skipped (shell-sourced): %.40q", ln+1, line))
				continue
			}
		}
		if line == "get_defaults_advanced" {
			advReq = true
			notes = append(notes, fmt.Sprintf("line %d: advanced companions will be considered (shell parity)", ln+1))
			continue
		}
		if isShellFlowLine(line) {
			if src, ok := sourceTarget(line, env); ok {
				sources = append(sources, src)
				notes = append(notes, fmt.Sprintf("line %d: sourcing %s (shell parity)", ln+1, src))
			} else {
				notes = append(notes, fmt.Sprintf("line %d: shell construct skipped (shell-sourced): %.40q", ln+1, line))
			}
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(line[len("export "):])
		}
		if strings.HasPrefix(line, "set_env ") {
			if k, v, ok := splitSetEnv(strings.TrimSpace(line[len("set_env "):])); ok {
				if protected[k] {
					notes = append(notes, fmt.Sprintf("line %d: kept explicit %s (container env wins)", ln+1, k))
				} else {
					env[k] = stripQuotes(expand(v, env))
				}
			} else {
				notes = append(notes, fmt.Sprintf("line %d: bad set_env (skipped): %.40q", ln+1, line))
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			notes = append(notes, fmt.Sprintf("line %d: command line skipped (shell-sourced): %.40q", ln+1, line))
			continue
		}
		k = strings.TrimSpace(k)
		if k == "" || strings.ContainsAny(k, " \t") {
			return notes, nil, false, fmt.Errorf("defaults line %d: bad key %q", ln+1, k)
		}
		if shouldDeferDefault(k, strings.TrimSpace(v), env) {
			notes = append(notes, fmt.Sprintf("line %d: deferred %s (waiting on unset reference)", ln+1, k))
			continue
		}
		if protected[k] {
			notes = append(notes, fmt.Sprintf("line %d: kept explicit %s (container env wins)", ln+1, k))
			continue
		}
		ev := expand(stripInlineComment(strings.TrimSpace(v)), env)
		if strings.Contains(ev, "$(") || strings.Contains(ev, "`") {
			notes = append(notes, fmt.Sprintf("line %d: %s uses command substitution (shell-sourced)", ln+1, k))
			continue
		}
		env[k] = stripQuotes(ev)
	}
	return notes, sources, advReq, nil
}

func sourceTarget(line string, env map[string]string) (string, bool) {
	rest := ""
	if strings.HasPrefix(line, "source ") {
		rest = strings.TrimSpace(line[len("source "):])
	} else if strings.HasPrefix(line, ". ") {
		rest = strings.TrimSpace(line[len(". "):])
	} else {
		return "", false
	}
	if i := strings.IndexAny(rest, " \t"); i >= 0 {
		rest = rest[:i]
	}
	p := expand(rest, env)
	p = strings.ReplaceAll(strings.ReplaceAll(p, `"`, ""), "'", "")
	if !filepath.IsAbs(p) || strings.Contains(p, "$(") || strings.Contains(p, "`") {
		return "", false
	}
	p = filepath.Clean(p)
	if fi, err := os.Stat(p); err != nil || fi.IsDir() {
		return "", false
	}
	return p, true
}

func isShellFlowLine(line string) bool {
	for _, kw := range []string{"if ", "elif ", "then", "else", "fi",
		"case ", "esac", "for ", "while ", "until ", "select ",
		"do", "done", "source ", ". ", "export ",
		"set ", "eval ", "exec ", "return ", "exit ", "shift"} {
		if kw == "do" || kw == "done" || kw == "then" || kw == "else" || kw == "fi" || kw == "esac" {
			if line == kw {
				return true
			}
			continue
		}
		if strings.HasPrefix(line, kw) {
			return true
		}
	}
	if strings.HasSuffix(line, "\\") || strings.HasSuffix(line, " then") || strings.HasSuffix(line, " do") {
		return true
	}
	if line == ":" || line == ";;" {
		return true
	}
	if !strings.Contains(line, "=") && strings.HasSuffix(line, ";;") {
		return true
	}
	if !strings.Contains(line, "=") && strings.HasSuffix(strings.TrimSpace(line), ")") {
		return true
	}
	return false
}

func LoadDefaultsDirs(dirs []string, env map[string]string) (warns, notes []string, advanced bool) {
	explicit := map[string]bool{}
	for k := range env {
		explicit[k] = true
	}
	ent, lwarns := license.LoadEntitlements()
	for pass := 0; ; pass++ {
		before := snapshotEnv(env)
		w, n, adv := loadDefaultsDirsOnce(dirs, env, explicit, ent)
		if adv {
			advanced = true
		}
		if pass == 0 || !equalEnv(before, env) {
			warns, notes = w, n
		}
		if pass >= 7 || equalEnv(before, env) {
			return append(lwarns, warns...), notes, advanced
		}
	}
}

func snapshotEnv(env map[string]string) map[string]string {
	out := make(map[string]string, len(env))
	for k, v := range env {
		out[k] = v
	}
	return out
}

func equalEnv(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func loadDefaultsDirsOnce(dirs []string, env map[string]string, protected map[string]bool, ent license.Entitlements) (warns, notes []string, advanced bool) {
	adv := false
	visited := map[string]bool{}
	for _, dir := range dirs {
		warns, notes, adv = loadDefaultsDir(dir, env, warns, notes, adv, visited, protected, ent)
	}
	return warns, notes, adv
}

var backendEnableEnv = map[string]string{
	"vpn":        "CONTAINER_ENABLE_VPN",
	"monitoring": "CONTAINER_ENABLE_MONITORING",
	"logging":    "CONTAINER_ENABLE_LOGSHIPPING",
	"secrets":    "CONTAINER_ENABLE_SECRETS",
	"messaging":  "CONTAINER_ENABLE_MESSAGING",
	"scheduling": "CONTAINER_ENABLE_SCHEDULING",
	"firewall":   "CONTAINER_ENABLE_FIREWALL",
}

func loadDefaultsDir(dir string, env map[string]string, warns, notes []string, adv bool, visited, protected map[string]bool, ent license.Entitlements) ([]string, []string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		notes = append(notes, fmt.Sprintf("%s: %v (skipped)", dir, err))
		return warns, notes, adv
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if e.IsDir() {
			if strings.HasPrefix(e.Name(), "_") {
				continue
			}
			if req, ok := backendEnableEnv[e.Name()]; ok {
				if v, ok := env[req]; !ok || !isTrueWord(v) {
					notes = append(notes, fmt.Sprintf("%s: skipped (requires %s=true)", e.Name(), req))
					continue
				}
			}
			warns, notes, adv = loadDefaultsDir(dir+"/"+e.Name(), env, warns, notes, adv, visited, protected, ent)
			continue
		}
		if strings.HasSuffix(e.Name(), ".age") || strings.Contains(e.Name(), ".enc") {
			continue
		}
		warns, notes, adv = loadOneFile(dir, e.Name(), env, warns, notes, adv, false, visited, 0, protected, ent)
	}
	return warns, notes, adv
}

func shouldDeferDefault(key, raw string, env map[string]string) bool {
	t := strings.TrimSpace(raw)
	if !strings.HasPrefix(t, "${") {
		return false
	}
	rest := t[2:]
	if strings.HasPrefix(rest, key+":-") || strings.HasPrefix(rest, key+":=") {
	} else if strings.HasPrefix(rest, key+"-") {
	} else {
		return false
	}
	for _, r := range collectRefs(t) {
		if r == key {
			continue
		}
		if _, ok := env[r]; !ok {
			return true
		}
	}
	return false
}

func collectRefs(s string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(n string) {
		if n != "" && validName(n) && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for i := 0; i < len(s); i++ {
		if s[i] != '$' || i+1 >= len(s) {
			continue
		}
		if s[i+1] == '{' {
			j := i + 2
			for j < len(s) && (s[j] == '_' || s[j] == '.' || s[j] == '-' || ('0' <= s[j] && s[j] <= '9') || ('a' <= s[j] && s[j] <= 'z') || ('A' <= s[j] && s[j] <= 'Z')) {
				j++
			}
			add(s[i+2 : j])
		} else if isNameStart(s[i+1]) {
			j := i + 1
			for j < len(s) && isNameChar(s[j]) {
				j++
			}
			add(s[i+1 : j])
		}
	}
	return out
}

func splitSetEnv(rest string) (string, string, bool) {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "", "", false
	}
	i := strings.IndexByte(rest, '=')
	if i <= 0 {
		return "", "", false
	}
	name := rest[:i]
	v := strings.TrimSpace(rest[i+1:])
	if strings.HasPrefix(v, `"`) {
		end := strings.IndexByte(v[1:], '"')
		if end < 0 {
			return "", "", false
		}
		return name, v[1 : 1+end], true
	}
	if strings.HasPrefix(v, `'`) {
		end := strings.IndexByte(v[1:], '\'')
		if end < 0 {
			return "", "", false
		}
		return name, v[1 : 1+end], true
	}
	if j := strings.IndexAny(v, " \t"); j >= 0 {
		v = v[:j]
	}
	return name, v, true
}

func loadOneFile(dir, name string, env map[string]string, warns, notes []string, adv, isAdv bool, visited map[string]bool, depth int, protected map[string]bool, ent license.Entitlements) ([]string, []string, bool) {
	if isAdv {
		adv = true
	}
	p := filepath.Clean(filepath.Join(dir, name))
	if visited[p] {
		return warns, notes, adv
	}
	visited[p] = true
	data, err := os.ReadFile(p)
	if err != nil {
		return append(warns, fmt.Sprintf("%s: %v", name, err)), notes, adv
	}
	ns, srcs, fileAdvReq, err := LoadDefaults(data, env, protected)
	if err != nil {
		return append(warns, fmt.Sprintf("%s: %v", name, err)), notes, adv
	}
	for _, n := range ns {
		notes = append(notes, fmt.Sprintf("%s: %s", name, n))
	}
	if depth < 8 {
		for _, s := range srcs {
			warns, notes, adv = loadOneFile(filepath.Dir(s), filepath.Base(s), env, warns, notes, adv, false, visited, depth+1, protected, ent)
		}
		base := strings.TrimSuffix(name, filepath.Ext(name))
		advPath := filepath.Join(dir, "_"+base, base+".advanced")
		plainPath := filepath.Join(dir, "_"+base, base)
		if _, err := os.Stat(advPath); err == nil {
			if !ent.Advanced {
				if license.HasKeys() {
					warns = append(warns, fmt.Sprintf("%s: licensed companion config skipped (license does not grant access)", name))
				}
			} else {
				warns, notes, adv = loadOneFile(filepath.Dir(advPath), filepath.Base(advPath), env, warns, notes, adv, true, visited, depth+1, protected, ent)
			}
		} else if _, err := os.Stat(plainPath); err == nil {
			warns, notes, adv = loadOneFile(filepath.Dir(plainPath), filepath.Base(plainPath), env, warns, notes, adv, false, visited, depth+1, protected, ent)
		}
		_ = fileAdvReq
	} else if len(srcs) > 0 {
		notes = append(notes, fmt.Sprintf("%s: source depth cap hit, %d file(s) skipped", name, len(srcs)))
	}
	return warns, notes, adv
}

func ParseInitTimeout(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	return time.ParseDuration(s)
}

func InitEnableEnv(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	inInit := false
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if strings.HasPrefix(line, "[") {
			inInit = strings.EqualFold(strings.Trim(line, "[]"), "init")
			continue
		}
		if !inInit {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			if strings.EqualFold(strings.TrimSpace(k), "enable_env") {
				return strings.TrimSpace(v)
			}
		}
		if strings.HasPrefix(line, "[step") {
			break
		}
	}
	return ""
}

func parseFileMode(s string) (os.FileMode, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "0o")
	s = strings.TrimPrefix(s, "0O")
	if s == "" {
		return 0, fmt.Errorf("empty mode")
	}
	var m uint64
	var err error
	if strings.HasPrefix(s, "0") && len(s) > 1 {
		m, err = strconv.ParseUint(s[1:], 8, 32)
	} else if len(s) <= 4 {
		m, err = strconv.ParseUint(s, 8, 32)
	} else {
		m, err = strconv.ParseUint(s, 0, 32)
	}
	if err != nil {
		return 0, err
	}
	return os.FileMode(m), nil
}
