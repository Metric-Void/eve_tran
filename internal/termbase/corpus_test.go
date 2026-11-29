package termbase

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// Run explicitly against an ignored, read-only corpus export. No DB connection,
// provider credentials or live model calls are needed by this evaluator.
func TestRealCorpusEvaluation(t *testing.T) {
	path := os.Getenv("EVE_TRAN_DICTIONARY_CORPUS")
	if path == "" {
		t.Skip("set EVE_TRAN_DICTIONARY_CORPUS to a termbase.py corpus export")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var entries []Entry
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatal(err)
	}
	public, private := []Entry{}, []Entry{}
	for _, entry := range entries {
		if entry.Table == "glossary" {
			private = append(private, entry)
		} else {
			public = append(public, entry)
		}
	}
	started := time.Now()
	e := engine(t, public, private)
	runtime.GC()
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	t.Logf("entries=%d build=%s heap_mb=%d", len(entries), time.Since(started), memory.HeapAlloc/(1<<20))
	data, err = os.ReadFile(filepath.Join("..", "..", "experiments", "retrieval", "termbase_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases struct {
		Cases []struct {
			ID, Text string
			Expected []struct {
				Mention, EN string
				Tables      []string
			}
		} `json:"reference_cases"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases.Cases {
		started := time.Now()
		result, err := e.Lookup(context.Background(), tc.Text)
		if err != nil {
			t.Fatal(err)
		}
		covered := 0
		for _, target := range tc.Expected {
			found := false
			for _, m := range result.Mentions {
				for _, candidate := range m.Candidates {
					for _, table := range target.Tables {
						if candidate.Entry.Table == table && candidate.Entry.Term.Names["en"] == target.EN {
							found = true
						}
					}
				}
			}
			if found {
				covered++
			} else {
				t.Logf("%s missing=%s (%s)", tc.ID, target.Mention, target.EN)
			}
		}
		t.Logf("%s coverage=%d/%d mentions=%d candidates=%d fuzzy_comparisons=%d truncated=%t lookup=%s",
			tc.ID, covered, len(tc.Expected), len(result.Mentions), len(result.Terms()), result.FuzzyComparisons, result.Truncated, time.Since(started))
		for _, m := range result.Mentions {
			names := []string{}
			for _, c := range m.Candidates {
				names = append(names, c.Entry.Table+":"+c.Entry.Term.Names["en"])
			}
			t.Logf("  span=%s candidates=%v", m.Text, names)
		}
		if tc.ID != "small_ship_fleet" && covered != len(tc.Expected) {
			t.Errorf("dictionary regression: %s", tc.ID)
		}
	}
}
