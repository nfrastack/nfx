// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package license

import "testing"

func ent(features []string, tiers ...string) Entitlements {
	e := Entitlements{Advanced: true, Features: map[string]bool{}, TiersSeen: tiers}
	for _, f := range features {
		e.Features[f] = true
	}
	return e
}

func TestFeatureAllows(t *testing.T) {
	cases := []struct {
		name string
		e    Entitlements
		f    Feature
		want bool
	}{
		{"no license", Entitlements{Features: map[string]bool{}}, FeatureLoopUnlimited, false},
		{"wildcard", ent([]string{"*"}), FeatureLoopUnlimited, true},
		{"exact", ent([]string{"base.loop.unlimited"}), FeatureLoopUnlimited, true},
		{"other feature", ent([]string{"nginx.tls"}), FeatureLoopUnlimited, false},
		{"family wildcard", ent([]string{"base.*"}), FeatureLoopUnlimited, true},
		{"family wildcard misses", ent([]string{"nginx.*"}), FeatureLoopUnlimited, false},
		{"enterprise tier", ent(nil, "enterprise"), FeatureNginxTLS, true},
		{"supporter tier no features", ent(nil, "supporter"), FeatureNginxTLS, false},
	}
	for _, c := range cases {
		if got := c.e.Allows(c.f); got != c.want {
			t.Errorf("%s: Allows(%s) = %v, want %v", c.name, c.f, got, c.want)
		}
	}
}

func TestFeatureAllowsAny(t *testing.T) {
	e := ent([]string{"nginx.cache"})
	if !e.AllowsAny(FeatureNginxTLS, FeatureNginxCache) {
		t.Fatal("want true when any feature is granted")
	}
	if e.AllowsAny(FeatureNginxTLS, FeatureNginxAuth) {
		t.Fatal("want false when none are granted")
	}
}

func TestFeatureCatalog(t *testing.T) {
	seen := map[Feature]bool{}
	for _, f := range Features() {
		if seen[f.ID] {
			t.Errorf("duplicate feature id %s", f.ID)
		}
		seen[f.ID] = true
		if f.Summary == "" {
			t.Errorf("%s has no summary", f.ID)
		}
		if _, ok := LookupFeature(string(f.ID)); !ok {
			t.Errorf("%s not resolvable", f.ID)
		}
	}
	if _, ok := LookupFeature("nope.nope"); ok {
		t.Error("unknown feature resolved")
	}
}

func TestFeatureFamily(t *testing.T) {
	if got := FeatureNginxTLS.Family(); got != "nginx" {
		t.Errorf("Family() = %q, want nginx", got)
	}
}
