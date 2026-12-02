package config

import (
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestExplicitKeyScopes(t *testing.T) {
	for _, tc := range []struct {
		name, assignment string
		bad              bool
		want             []string
	}{
		{"multiple", "scopes: [b, a, b]", false, []string{"a", "b"}},
		{"public_only", "scopes: []", false, []string{}},
		{"legacy_single", "scope: a", false, []string{"a"}},
		{"no_implicit_shared", "scope: shared", true, nil},
		{"missing", "", true, nil},
		{"unknown", "scopes: [private]", true, nil},
		{"both", "scope: a\n    scopes: [b]", true, nil},
		{"both_empty", "scope: a\n    scopes: []", true, nil},
		{"invalid", "scopes: ['../a']", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Defaults()
			raw := "glossaries: {a: a.csv, b: b.csv}\napi_keys:\n  - id: test\n    sha256: " + strings.Repeat("a", 64) + "\n    " + tc.assignment + "\n"
			if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
				t.Fatal(err)
			}
			err := cfg.Validate()
			if (err != nil) != tc.bad {
				t.Fatalf("validation=%v expected error=%t", err, tc.bad)
			}
			if !tc.bad {
				if got := cfg.APIKeys[0].AssignedScopes(); !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("scopes=%v want %v", got, tc.want)
				}
				encoded, err := yaml.Marshal(cfg)
				if err != nil {
					t.Fatal(err)
				}
				var decoded Config
				if err := yaml.Unmarshal(encoded, &decoded); err != nil {
					t.Fatal(err)
				}
				if err := decoded.Validate(); err != nil {
					t.Fatalf("scope marshal round trip: %v", err)
				}
			}
		})
	}
}
