package config

import (
	"math"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestSamplingYAMLAndValidation(t *testing.T) {
	for _, input := range []string{"{}", "temperature: 0\ntop_p: 0\ntop_k: 0\n"} {
		cfg := Defaults().LLM
		if err := yaml.Unmarshal([]byte(input), &cfg); err != nil {
			t.Fatal(err)
		}
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		if input == "{}" && (cfg.Temperature != nil || cfg.TopP != nil || cfg.TopK != nil) {
			t.Fatal("omitted controls must preserve defaults")
		}
		if input != "{}" && (cfg.Temperature == nil || *cfg.Temperature != 0 || cfg.TopP == nil || cfg.TopK == nil) {
			t.Fatal("explicit zeros lost")
		}
	}
	for _, test := range []struct {
		field string
		value float64
	}{
		{"temperature", -1}, {"temperature", 2.1}, {"temperature", math.NaN()}, {"temperature", math.Inf(1)},
		{"top_p", -1}, {"top_p", 1.1}, {"top_p", math.NaN()},
	} {
		cfg := Defaults().LLM
		if test.field == "temperature" {
			cfg.Temperature = &test.value
		} else {
			cfg.TopP = &test.value
		}
		if err := cfg.Validate(); err == nil {
			t.Errorf("invalid %s accepted", test.field)
		}
	}
	cfg := Defaults().LLM
	negative := -1
	cfg.TopK = &negative
	if err := cfg.Validate(); err == nil {
		t.Fatal("negative top_k accepted")
	}
	for _, name := range []string{"temperature", "top_p", "top_k"} {
		cfg := Defaults().LLM
		value, k := 0.5, 40
		switch name {
		case "temperature":
			cfg.Temperature = &value
		case "top_p":
			cfg.TopP = &value
		case "top_k":
			cfg.TopK = &k
		}
		cfg.ExtraBody = map[string]any{name: value}
		if err := cfg.Validate(); err == nil {
			t.Fatalf("duplicate %s accepted", name)
		}
	}
}
