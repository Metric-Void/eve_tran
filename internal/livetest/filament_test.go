package livetest

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eve-tran/internal/config"
	"eve-tran/internal/glossary"
	"eve-tran/internal/termbase"
	"eve-tran/internal/translation"

	"github.com/joho/godotenv"
	"gopkg.in/yaml.v3"
)

func TestShortGlossaryTranslationLiveRegression(t *testing.T) {
	path, corpus, csvPath := os.Getenv("EVE_TRAN_SHORT_GLOSSARY_LIVE_CONFIG"), os.Getenv("EVE_TRAN_DICTIONARY_CORPUS"), os.Getenv("EVE_TRAN_SHORT_GLOSSARY_CSV")
	if path == "" || corpus == "" || csvPath == "" {
		t.Skip("set explicit short-glossary live config, corpus and CSV; real generations/searches can incur charges")
	}
	if env := os.Getenv("EVE_TRAN_TOOL_FORMAT_ENV_FILE"); env != "" {
		if godotenv.Load(env) != nil {
			t.Fatal("could not load configured provider environment")
		}
	}
	cfg := config.Defaults()
	data, err := os.ReadFile(path)
	if err != nil || yaml.Unmarshal(data, &cfg) != nil {
		t.Fatal("could not read live config")
	}
	if cfg.LLM.Driver != "openrouter" || strings.TrimRight(cfg.LLM.BaseURL, "/") != "https://openrouter.ai/api/v1" {
		t.Fatal("requires official OpenRouter endpoint")
	}
	if cfg.LLM.APIKeyFile != "" && !filepath.IsAbs(cfg.LLM.APIKeyFile) {
		cfg.LLM.APIKeyFile = filepath.Join(filepath.Dir(path), cfg.LLM.APIKeyFile)
	}
	key, err := config.Secret(cfg.LLM.APIKeyEnv, cfg.LLM.APIKeyFile, true)
	if err != nil {
		t.Fatal("configured credential unavailable")
	}
	data, err = os.ReadFile(corpus)
	if err != nil {
		t.Fatal("could not read corpus")
	}
	var entries []termbase.Entry
	if json.Unmarshal(data, &entries) != nil {
		t.Fatal("could not decode corpus")
	}
	public := []termbase.Entry{}
	for _, entry := range entries {
		if entry.Table != "glossary" {
			public = append(public, entry)
		}
	}
	file, err := os.Open(csvPath)
	if err != nil {
		t.Fatal("could not read selected glossary")
	}
	terms, err := glossary.Parse(file)
	_ = file.Close()
	if err != nil {
		t.Fatal("could not parse selected glossary")
	}
	private := make([]termbase.Entry, 0, len(terms))
	for _, term := range terms {
		private = append(private, termbase.Entry{Term: term, Table: "glossary"})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pub, err := termbase.New(ctx, public)
	if err != nil {
		t.Fatal(err)
	}
	pri, err := termbase.New(ctx, private)
	if err != nil {
		t.Fatal(err)
	}
	engine := termbase.Engine{Public: pub, Glossary: pri, Options: cfg.Retrieval}
	const marker = "⟦STAR_1229ef691248424788c99f70c58d4be4_0⟧"
	source := "晚上八点乌特拉盾抗台风集合，配置查看加入频道：WF台风故土队\n自行吉他买船捏针前往乌特拉\n\n[查看舰队](" + marker + ")"
	matches, err := engine.Lookup(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, mention := range matches.Mentions {
		for _, candidate := range mention.Candidates {
			if mention.Text == "针" && strings.EqualFold(candidate.Entry.Term.Names["en"], "filament") {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("actual CSV filament mapping missing from upfront retrieval")
	}
	total := 0
	stop := false
	reports := []map[string]any{}
	for _, enabled := range []bool{false, true} {
		name := "without_web"
		if enabled {
			name = "with_web"
		}
		t.Run(name, func(t *testing.T) {
			llm := cfg.LLM
			llm.ExtraBody = cloneMatrixExtras(llm.ExtraBody)
			llm.ServerTools.Enabled = enabled
			if llm.MaxOutputTokens < 0 || llm.MaxOutputTokens > 4096 {
				llm.MaxOutputTokens = 4096
			}
			wire := &matrixTransport{total: &total, stop: &stop}
			provider, err := translation.NewWithTransport(ctx, llm, wire)
			var result translation.Result
			if err == nil {
				result, err = provider.Translate(ctx, translation.Request{Text: source, TargetLanguage: "en", Retriever: engine}, nil)
			}
			report := map[string]any{"case": name, "model": llm.Model, "requests": wire.records, "result": result, "upfront_filament_found": found}
			if err != nil {
				report["error"] = strings.ReplaceAll(err.Error(), key, "[REDACTED]")
			}
			reports = append(reports, report)
			if path := os.Getenv("EVE_TRAN_TOOL_FORMAT_REPORT"); path != "" {
				data, _ := json.MarshalIndent(reports, "", "  ")
				data = bytes.ReplaceAll(data, []byte(key), []byte("[REDACTED]"))
				if os.WriteFile(path, data, 0600) != nil {
					t.Error("could not save private regression report")
				}
			}
			if err != nil {
				t.Fatalf("bounded live translation failed: %s", strings.ReplaceAll(err.Error(), key, "[REDACTED]"))
			}
			lower := strings.ToLower(result.Text)
			if !strings.Contains(lower, "filament") || strings.Contains(lower, "jump clone") || strings.Contains(lower, "skill injector") || !strings.Contains(result.Text, marker) {
				t.Fatalf("filament/protected-content regression: %q", result.Text)
			}
			t.Logf("web=%t requests=%d translation=%q", enabled, len(wire.records), result.Text)
		})
	}
}
