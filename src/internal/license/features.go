// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package license

//go:generate go run ../../cmd/features-gen -schema features.yaml -out features_gen.go

import (
	"sort"
	"strings"
)

type Feature string

const (
	FeatureLoopUnlimited      Feature = "base.loop.unlimited"
	FeatureLogrotateRetention Feature = "base.logrotate.retention"
	FeatureProcessHelper      Feature = "base.process.helper"
	FeatureProcessRunaway     Feature = "base.process.runaway"
	FeatureMetrics            Feature = "base.metrics"
	FeatureScheduling         Feature = "base.scheduling"
	FeatureCustomScripts      Feature = "base.custom.scripts"
	FeatureCustomFiles        Feature = "base.custom.files"

	FeatureNginxTLS         Feature = "nginx.tls"
	FeatureNginxAuth        Feature = "nginx.auth"
	FeatureNginxCache       Feature = "nginx.cache"
	FeatureNginxCompression Feature = "nginx.compression"
	FeatureNginxDDoS        Feature = "nginx.ddos"
	FeatureNginxTuning      Feature = "nginx.tuning"

	FeatureClamAVTuning   Feature = "clamav.tuning"
	FeatureUnboundTuning  Feature = "unbound.tuning"
	FeatureMeiliSearchTLS Feature = "meilisearch.tls"
	FeatureMeiliTuning    Feature = "meilisearch.tuning"
)

type FeatureInfo struct {
	ID      Feature
	Summary string
	Images  []string
}

func Features() []FeatureInfo {
	out := append([]FeatureInfo(nil), featureCatalog...)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func LookupFeature(id string) (FeatureInfo, bool) {
	want := strings.ToLower(strings.TrimSpace(id))
	for _, f := range featureCatalog {
		if string(f.ID) == want {
			return f, true
		}
	}
	return FeatureInfo{}, false
}

func (f Feature) Family() string {
	s := string(f)
	if i := strings.IndexByte(s, '.'); i > 0 {
		return s[:i]
	}
	return s
}

func (e Entitlements) Allows(f Feature) bool {
	if !e.Advanced {
		return false
	}
	want := strings.ToLower(strings.TrimSpace(string(f)))
	if want == "" {
		return true
	}
	if e.Features["*"] || e.Features[want] {
		return true
	}
	if fam := Feature(want).Family(); fam != want && e.Features[fam+".*"] {
		return true
	}
	for _, t := range e.TiersSeen {
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "enterprise", "unlimited":
			return true
		}
	}
	return false
}

func (e Entitlements) AllowsAny(fs ...Feature) bool {
	for _, f := range fs {
		if e.Allows(f) {
			return true
		}
	}
	return false
}
