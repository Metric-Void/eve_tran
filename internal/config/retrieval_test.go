package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDictionaryDefaultsAndYAMLThresholds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("retrieval:\n  min_prefix_ratio: 0.7\n  candidates_per_mention: 5\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil || cfg.Retrieval.MinPrefixRatio != 0.7 || cfg.Retrieval.CandidatesPerMention != 5 || cfg.Retrieval.MaxCandidates != 256 {
		t.Fatalf("dictionary config/defaults: %+v %v", cfg.Retrieval, err)
	}
	if err := os.WriteFile(path, []byte("retrieval:\n  max_fuzzy_comparisons: -1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("negative dictionary work budget accepted")
	}
}

func TestMigrationDeadlineIsIndependentAndValidated(t *testing.T) {
	cfg := Defaults()
	if cfg.Database.MigrationTimeout <= cfg.Database.ConnectTimeout {
		t.Fatal("backfill shares the short connection deadline")
	}
	cfg.Database.MigrationTimeout = 0
	if cfg.Validate() == nil {
		t.Fatal("zero migration budget accepted")
	}
}

func TestRemovedRetrievalSettingsAreRejected(t *testing.T) {
	for _, source := range []string{
		"embedding:\n  enabled: false\n",
		"retrieval:\n  mode: dictionary\n",
		"retrieval:\n  mode: hybrid\n",
		"rerank:\n  candidate_limit: 40\n",
		"rerank:\n  top_n: 20\n",
	} {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil {
			t.Errorf("obsolete setting silently accepted: %s", source)
		}
	}
}
