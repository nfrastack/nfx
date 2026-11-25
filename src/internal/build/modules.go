// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// build-time checks IMAGE_MODULES validation

package build

import (
	"fmt"
	"strings"
)

type ModuleSpec struct {
	Raw     string
	Enable  bool
	Git     bool
	Name    string
	GitURL  string
	Ref     string
	Subpath string
}

func ParseModules(list string) ([]ModuleSpec, []error) {
	var specs []ModuleSpec
	var errs []error
	for _, entry := range strings.Split(list, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		spec, err := parseModuleEntry(entry)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		specs = append(specs, spec)
	}
	return specs, errs
}

func parseModuleEntry(entry string) (ModuleSpec, error) {
	spec := ModuleSpec{Raw: entry}
	switch {
	case strings.HasPrefix(entry, "+"):
		spec.Enable = true
		entry = strings.TrimPrefix(entry, "+")
	case strings.HasPrefix(entry, "-"):
		spec.Enable = false
		entry = strings.TrimPrefix(entry, "-")
	default:
		return spec, fmt.Errorf("entry %q: must start with + or -", spec.Raw)
	}
	if entry == "" {
		return spec, fmt.Errorf("entry %q: empty module name", spec.Raw)
	}
	if strings.HasPrefix(entry, "git:") {
		spec.Git = true
		rest := strings.TrimPrefix(entry, "git:")
		url := rest
		if i := strings.Index(rest, "#"); i >= 0 {
			url = rest[:i]
			ref := rest[i+1:]
			if j := strings.Index(ref, ":"); j >= 0 {
				spec.Subpath = ref[j+1:]
				ref = ref[:j]
			}
			spec.Ref = ref
		}
		if url == "" {
			return spec, fmt.Errorf("entry %q: empty git URL", spec.Raw)
		}
		if !strings.Contains(url, "://") && !strings.Contains(url, "@") {
			return spec, fmt.Errorf("entry %q: git URL %q looks invalid", spec.Raw, url)
		}
		if strings.Contains(spec.Subpath, "..") {
			return spec, fmt.Errorf("entry %q: subpath %q must not contain ..", spec.Raw, spec.Subpath)
		}
		if spec.Subpath != "" {
			spec.Name = normalizeName(base(spec.Subpath))
		} else {
			spec.Name = normalizeName(base(url))
		}
		if spec.Name == "" {
			return spec, fmt.Errorf("entry %q: cannot derive module name", spec.Raw)
		}
		spec.GitURL = url
		return spec, nil
	}
	if strings.ContainsAny(entry, "/ \t:") {
		return spec, fmt.Errorf("entry %q: plain module name must not contain /: or spaces", spec.Raw)
	}
	spec.Name = normalizeName(entry)
	if spec.Name == "" {
		return spec, fmt.Errorf("entry %q: empty module name", spec.Raw)
	}
	return spec, nil
}

func normalizeName(name string) string {
	name = strings.TrimSuffix(name, ".git")
	return strings.ReplaceAll(name, "-", "_")
}

func base(path string) string {
	path = strings.TrimSuffix(path, "/")
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i+1:]
	}
	return path
}
