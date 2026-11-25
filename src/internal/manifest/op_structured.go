// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// Structured config ops: json_set, yaml_set, toml_set, xml_set.
// Dot-notation paths (a.b.c). Values auto-typed (bool/int/float/string)
// unless type: string|bool|int|float is given.

package manifest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"
)

func structValue(raw, typename string) interface{} {
	raw = strings.TrimSpace(raw)
	if strings.TrimSpace(typename) == "" && (strings.HasPrefix(raw, "[") || strings.HasPrefix(raw, "{")) {
		var v interface{}
		if json.Unmarshal([]byte(raw), &v) == nil {
			return v
		}
	}
	switch strings.ToLower(strings.TrimSpace(typename)) {
	case "string", "str":
		return raw
	case "bool", "boolean":
		return raw == "true" || raw == "True" || raw == "TRUE" || raw == "1"
	case "int", "integer":
		if i, err := strconv.Atoi(raw); err == nil {
			return i
		}
		return raw
	case "float", "number":
		if f, err := strconv.ParseFloat(raw, 64); err == nil {
			return f
		}
		return raw
	}
	if raw == "true" || raw == "false" {
		return raw == "true"
	}
	if strings.HasPrefix(raw, "[") || strings.HasPrefix(raw, "{") {
		var v interface{}
		if err := json.Unmarshal([]byte(raw), &v); err == nil {
			return v
		}
	}
	if i, err := strconv.Atoi(raw); err == nil {
		return i
	}
	if f, err := strconv.ParseFloat(raw, 64); err == nil {
		return f
	}
	return raw
}

func splitDotPath(path string) []string {
	var parts []string
	for _, p := range strings.Split(strings.TrimSpace(path), ".") {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	return parts
}

func setMapPath(m map[string]interface{}, path []string, value interface{}) {
	cur := m
	for i, k := range path {
		if i == len(path)-1 {
			cur[k] = value
			return
		}
		if nxt, ok := cur[k].(map[string]interface{}); ok {
			cur = nxt
		} else {
			nm := map[string]interface{}{}
			cur[k] = nm
			cur = nm
		}
	}
}

func (r *initRunner) opJSONSet(st *InitStep, env map[string]string) error {
	path := strings.TrimSpace(expand(st.Fields["file"], env))
	if path == "" {
		return fmt.Errorf("json_set: file is required")
	}
	keys := splitDotPath(expand(st.Fields["path"], env))
	if len(keys) == 0 {
		keys = splitDotPath(expand(st.Fields["key"], env))
	}
	if len(keys) == 0 {
		return fmt.Errorf("json_set: path (or key) is required")
	}
	val := structValue(expand(st.Fields["value"], env), expand(st.Fields["type"], env))
	m := map[string]interface{}{}
	if data, err := os.ReadFile(path); err == nil && len(bytesTrimSpace(data)) > 0 {
		_ = json.Unmarshal(data, &m)
		if m == nil {
			m = map[string]interface{}{}
		}
	}
	setMapPath(m, keys, val)
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(path, out, 0o644)
}

func (r *initRunner) opYAMLSet(st *InitStep, env map[string]string) error {
	path := strings.TrimSpace(expand(st.Fields["file"], env))
	if path == "" {
		return fmt.Errorf("yaml_set: file is required")
	}
	keys := splitDotPath(expand(st.Fields["path"], env))
	if len(keys) == 0 {
		keys = splitDotPath(expand(st.Fields["key"], env))
	}
	if len(keys) == 0 {
		return fmt.Errorf("yaml_set: path (or key) is required")
	}
	val := structValue(expand(st.Fields["value"], env), expand(st.Fields["type"], env))
	m := map[string]interface{}{}
	if data, err := os.ReadFile(path); err == nil && len(bytesTrimSpace(data)) > 0 {
		_ = yaml.Unmarshal(data, &m)
		if m == nil {
			m = map[string]interface{}{}
		}
	}
	setMapPath(m, keys, val)
	out, err := yaml.Marshal(m)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(path, out, 0o644)
}

func getMapPath(root map[string]interface{}, path []string) (interface{}, bool) {
	var cur interface{} = root
	for _, k := range path {
		switch node := cur.(type) {
		case map[string]interface{}:
			v, ok := node[k]
			if !ok {
				return nil, false
			}
			cur = v
		case map[interface{}]interface{}:
			v, ok := node[k]
			if !ok {
				return nil, false
			}
			cur = v
		default:
			return nil, false
		}
	}
	return cur, true
}

func scalarToString(v interface{}) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return val
	case bool:
		return strconv.FormatBool(val)
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(val), 'f', -1, 32)
	default:
		b, err := json.Marshal(val)
		if err != nil {
			return fmt.Sprint(val)
		}
		return string(b)
	}
}

func structuredGetString(data []byte, keys []string) (string, error) {
	root := map[string]interface{}{}
	if err := yaml.Unmarshal(data, &root); err != nil {
		if jerr := json.Unmarshal(data, &root); jerr != nil {
			return "", fmt.Errorf("parse config: %w", err)
		}
	}
	val, ok := getMapPath(root, keys)
	if !ok {
		return "", fmt.Errorf("key %q not found", strings.Join(keys, "."))
	}
	return strings.TrimSpace(scalarToString(val)), nil
}

func (r *initRunner) opGet(st *InitStep, env map[string]string) error {
	file := strings.TrimSpace(expand(st.Fields["file"], env))
	if file == "" {
		return fmt.Errorf("json_get: file is required")
	}
	keys := splitDotPath(expand(st.Fields["path"], env))
	if len(keys) == 0 {
		keys = splitDotPath(expand(st.Fields["key"], env))
	}
	if len(keys) == 0 {
		return fmt.Errorf("json_get: path (or key) is required")
	}
	outVar := strings.TrimSpace(expand(st.Fields["as"], env))
	if outVar == "" {
		outVar = strings.TrimSpace(expand(st.Fields["var"], env))
	}
	if outVar == "" {
		return fmt.Errorf("json_get: as (output variable) is required")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	out, err := structuredGetString(data, keys)
	if err != nil {
		return fmt.Errorf("json_get %s: %w", file, err)
	}
	env[outVar] = out
	r.logf("debug", "%s: json_get %s %s -> $%s", st.ID, file, strings.Join(keys, "."), outVar)
	return nil
}

func (r *initRunner) opTOMLSet(st *InitStep, env map[string]string) error {
	path := strings.TrimSpace(expand(st.Fields["file"], env))
	if path == "" {
		return fmt.Errorf("toml_set: file is required")
	}
	keys := splitDotPath(expand(st.Fields["path"], env))
	if len(keys) == 0 {
		keys = splitDotPath(expand(st.Fields["key"], env))
	}
	if len(keys) == 0 {
		return fmt.Errorf("toml_set: path (or key) is required")
	}
	val := structValue(expand(st.Fields["value"], env), expand(st.Fields["type"], env))
	m := map[string]interface{}{}
	if data, err := os.ReadFile(path); err == nil && len(bytesTrimSpace(data)) > 0 {
		_ = toml.Unmarshal(data, &m)
		if m == nil {
			m = map[string]interface{}{}
		}
	}
	setMapPath(m, keys, val)
	var sb strings.Builder
	if err := toml.NewEncoder(&sb).Encode(m); err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(path, []byte(sb.String()), 0o644)
}

func (r *initRunner) opXMLSet(st *InitStep, env map[string]string) error {
	path := strings.TrimSpace(expand(st.Fields["file"], env))
	if path == "" {
		return fmt.Errorf("xml_set: file is required")
	}
	keys := splitDotPath(expand(st.Fields["path"], env))
	if len(keys) == 0 {
		keys = splitDotPath(expand(st.Fields["key"], env))
	}
	if len(keys) == 0 {
		return fmt.Errorf("xml_set: path (or key) is required")
	}
	val := expand(st.Fields["value"], env)
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("xml_set: cannot read %s (create it first with write_file): %v", path, err)
	}
	content := string(data)
	last := keys[len(keys)-1]
	openTag := "<" + last + ">"
	closeTag := "</" + last + ">"
	escaped := strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(val, "&", "&amp;"), "<", "&lt;"), ">", "&gt;")
	if si := strings.Index(content, openTag); si >= 0 {
		rest := content[si+len(openTag):]
		if ei := strings.Index(rest, closeTag); ei >= 0 {
			content = content[:si+len(openTag)] + escaped + rest[ei:]
			return os.WriteFile(path, []byte(content), 0o644)
		}
	}
	idx := strings.LastIndex(content, "</")
	if idx < 0 {
		return fmt.Errorf("xml_set: no root element in %s", path)
	}
	indent := "  "
	if nl := strings.LastIndex(content[:idx], "\n"); nl >= 0 {
		prefix := content[nl+1 : idx]
		trimmed := strings.TrimLeft(prefix, " \t")
		indent = prefix[:len(prefix)-len(trimmed)]
		if indent == "" {
			indent = "  "
		}
	}
	content = content[:idx] + indent + openTag + escaped + closeTag + "\n" + content[idx:]
	return os.WriteFile(path, []byte(content), 0o644)
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

func deleteMapPath(m map[string]interface{}, path []string) bool {
	if len(path) == 0 {
		return false
	}
	cur := m
	for i, k := range path {
		if i == len(path)-1 {
			if _, ok := cur[k]; ok {
				delete(cur, k)
				return true
			}
			return false
		}
		nxt, ok := cur[k].(map[string]interface{})
		if !ok {
			return false
		}
		cur = nxt
	}
	return false
}

func (r *initRunner) opYAMLUnset(st *InitStep, env map[string]string) error {
	path := strings.TrimSpace(expand(st.Fields["file"], env))
	if path == "" {
		return fmt.Errorf("yaml_unset: file is required")
	}
	keys := splitDotPath(expand(st.Fields["path"], env))
	if len(keys) == 0 {
		keys = splitDotPath(expand(st.Fields["key"], env))
	}
	if len(keys) == 0 {
		return fmt.Errorf("yaml_unset: path (or key) is required")
	}
	m := map[string]interface{}{}
	if data, err := os.ReadFile(path); err != nil {
		return err
	} else if len(bytesTrimSpace(data)) > 0 {
		_ = yaml.Unmarshal(data, &m)
		if m == nil {
			return nil
		}
	} else {
		return nil
	}
	if !deleteMapPath(m, keys) {
		return nil
	}
	out, err := yaml.Marshal(m)
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o644)
}

func (r *initRunner) opJSONUnset(st *InitStep, env map[string]string) error {
	path := strings.TrimSpace(expand(st.Fields["file"], env))
	if path == "" {
		return fmt.Errorf("json_unset: file is required")
	}
	keys := splitDotPath(expand(st.Fields["path"], env))
	if len(keys) == 0 {
		keys = splitDotPath(expand(st.Fields["key"], env))
	}
	if len(keys) == 0 {
		return fmt.Errorf("json_unset: path (or key) is required")
	}
	m := map[string]interface{}{}
	if data, err := os.ReadFile(path); err != nil {
		return err
	} else if len(bytesTrimSpace(data)) > 0 {
		_ = json.Unmarshal(data, &m)
		if m == nil {
			return nil
		}
	} else {
		return nil
	}
	if !deleteMapPath(m, keys) {
		return nil
	}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	return os.WriteFile(path, out, 0o644)
}

func (r *initRunner) opTOMLUnset(st *InitStep, env map[string]string) error {
	path := strings.TrimSpace(expand(st.Fields["file"], env))
	if path == "" {
		return fmt.Errorf("toml_unset: file is required")
	}
	keys := splitDotPath(expand(st.Fields["path"], env))
	if len(keys) == 0 {
		keys = splitDotPath(expand(st.Fields["key"], env))
	}
	if len(keys) == 0 {
		return fmt.Errorf("toml_unset: path (or key) is required")
	}
	m := map[string]interface{}{}
	if data, err := os.ReadFile(path); err != nil {
		return err
	} else if len(bytesTrimSpace(data)) > 0 {
		_ = toml.Unmarshal(data, &m)
		if m == nil {
			return nil
		}
	} else {
		return nil
	}
	if !deleteMapPath(m, keys) {
		return nil
	}
	var sb strings.Builder
	if err := toml.NewEncoder(&sb).Encode(m); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(sb.String()), 0o644)
}

func (r *initRunner) opXMLUnset(st *InitStep, env map[string]string) error {
	path := strings.TrimSpace(expand(st.Fields["file"], env))
	if path == "" {
		return fmt.Errorf("xml_unset: file is required")
	}
	keys := splitDotPath(expand(st.Fields["path"], env))
	if len(keys) == 0 {
		keys = splitDotPath(expand(st.Fields["key"], env))
	}
	if len(keys) == 0 {
		return fmt.Errorf("xml_unset: path (or key) is required")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	content := string(data)
	last := keys[len(keys)-1]
	openTag := "<" + last + ">"
	closeTag := "</" + last + ">"
	si := strings.Index(content, openTag)
	if si < 0 {
		return nil
	}
	rest := content[si+len(openTag):]
	ei := strings.Index(rest, closeTag)
	if ei < 0 {
		return nil
	}
	fullEnd := si + len(openTag) + ei + len(closeTag)
	lineStart := si
	if ls := strings.LastIndex(content[:si], "\n"); ls >= 0 {
		lineStart = ls + 1
	}
	if fullEnd < len(content) && content[fullEnd] == '\n' {
		fullEnd++
	} else if lineStart > 0 {
		lineStart--
	}
	content = content[:lineStart] + content[fullEnd:]
	return os.WriteFile(path, []byte(content), 0o644)
}
