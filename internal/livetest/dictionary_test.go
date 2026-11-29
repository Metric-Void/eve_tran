package livetest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eve-tran/internal/config"
	"eve-tran/internal/termbase"
	"eve-tran/internal/translation"
	"gopkg.in/yaml.v3"
)

// Explicitly gated, one bounded configured-provider call. No database writes,
// embedding client, rerank client, indexing worker or production CSV mutation.
func TestDictionaryAliasLiveSmoke(t *testing.T) {
	path := os.Getenv("EVE_TRAN_DICTIONARY_LIVE_CONFIG")
	corpus := os.Getenv("EVE_TRAN_DICTIONARY_CORPUS")
	if path == "" || corpus == "" {
		t.Skip("set dictionary live config and exported corpus explicitly")
	}
	if err := config.LoadDotEnv(path); err != nil {
		t.Fatal("could not load provider environment")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("could not read live configuration")
	}
	cfg := config.Defaults()
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatal("invalid live YAML")
	}
	if cfg.LLM.APIKeyFile != "" && !filepath.IsAbs(cfg.LLM.APIKeyFile) {
		cfg.LLM.APIKeyFile = filepath.Join(filepath.Dir(path), cfg.LLM.APIKeyFile)
	}
	cfg.LLM.MaxToolRounds, cfg.LLM.MaxToolCalls = 0, 0
	cfg.LLM.OutputRepairAttempts = 0
	data, err = os.ReadFile(corpus)
	if err != nil {
		t.Fatal("could not read corpus export")
	}
	var entries []termbase.Entry
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(filepath.Join("..", "..", "experiments", "retrieval", "termbase_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases   []struct{ ID, Text string } `json:"reference_cases"`
		Aliases []struct {
			Alias, EN string
			Tables    []string
		} `json:"alias_ablation_only"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	public, private := []termbase.Entry{}, []termbase.Entry{}
	for _, e := range entries {
		if e.Table == "glossary" {
			private = append(private, e)
		} else {
			public = append(public, e)
		}
	}
	for _, alias := range fixture.Aliases {
		added := false
		for _, entry := range public {
			for _, table := range alias.Tables {
				if !added && entry.Table == table && entry.Term.Names["en"] == alias.EN {
					entry.Term.ID = "fixture-alias-" + alias.Alias
					entry.Term.Source = ""
					entry.Term.Names = map[string]string{"en": alias.EN, "zh": alias.Alias}
					entry.Term.Context = "Explicit alias supplied for this isolated experiment. " + entry.Term.Context
					entry.Table = "glossary"
					private = append(private, entry)
					added = true
				}
			}
		}
		if !added {
			t.Fatal("alias fixture target missing from corpus")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	pub, err := termbase.New(ctx, public)
	if err != nil {
		t.Fatal(err)
	}
	pri, err := termbase.New(ctx, private)
	if err != nil {
		t.Fatal(err)
	}
	engine := termbase.Engine{Public: pub, Glossary: pri, Options: termbase.Defaults()}
	provider, err := translation.New(ctx, cfg.LLM)
	if err != nil {
		t.Fatal(err)
	}
	var source string
	for _, c := range fixture.Cases {
		if c.ID == "small_ship_fleet" {
			source = c.Text
		}
	}
	result, err := provider.Translate(ctx, translation.Request{Text: source, TargetLanguage: "en", Retriever: engine}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("explicit-alias fixture translation: %s", result.Text)
	lower := strings.ToLower(result.Text)
	for _, name := range []string{"pochven", "vengeance", "jaguar", "interdict", "maulus", "navy"} {
		if !strings.Contains(lower, name) {
			t.Errorf("explicit alias fixture lost target %s", name)
		}
	}
}
