package termbase

import (
	"context"
	"testing"
)

func TestShortExplicitGlossaryMatchesInContext(t *testing.T) {
	e := engine(t, []Entry{entry("public-needle", "Needle", "针", "types")},
		[]Entry{entry("filament", "filament", "针", "glossary"), entry("ore", "ore", "矿", "glossary"), entry("x", "X-ray", "x", "glossary")})
	e.Options.Fuzzy = false
	for _, tc := range []struct{ text, id string }{
		{"自行吉他买船捏针前往乌特拉", "filament"},
		{"今晚拉矿回家", "ore"},
		{"use x here", "x"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			result, err := e.Lookup(context.Background(), tc.text)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, term := range result.Terms() {
				if term.ID == tc.id {
					found = true
				}
			}
			if !found {
				t.Fatalf("explicit short glossary term omitted: %+v", result)
			}
		})
	}
	publicOnly := e
	publicOnly.Glossary = nil
	result, err := publicOnly.Lookup(context.Background(), "捏针出发")
	if err != nil || len(result.Mentions) != 0 {
		t.Fatalf("lower glossary threshold leaked into public dictionary: %+v %v", result, err)
	}
	result, err = e.Lookup(context.Background(), "taxi")
	if err != nil || len(result.Mentions) != 0 {
		t.Fatalf("Latin single-letter match ignored word boundaries: %+v %v", result, err)
	}
	e.Options.MinGlossaryRunes = 2
	result, err = e.Lookup(context.Background(), "捏针出发")
	if err != nil || len(result.Mentions) != 0 {
		t.Fatalf("configurable short-name cutoff ignored: %+v %v", result, err)
	}
	result, err = e.Lookup(context.Background(), "针")
	if err != nil || len(result.Mentions) != 1 {
		t.Fatalf("explicit whole-query lookup should still work: %+v %v", result, err)
	}
}
