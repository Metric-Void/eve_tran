package termbase

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"eve-tran/internal/glossary"
)

type incompleteScopeRanker struct{}

func (incompleteScopeRanker) Rerank(_ context.Context, _ string, docs []glossary.Term, _ int) ([]glossary.Term, error) {
	return docs[len(docs)-1:], nil
}

func TestAllGlossaryAlternativesSurviveIDsCapsAndReranking(t *testing.T) {
	entries := []Entry{}
	for at := 0; at < 5; at++ {
		e := entry("same-id", "Raven", fmt.Sprintf("译名%d", at), "glossary")
		e.Term.Glossary = fmt.Sprintf("dictionary-%d", at)
		e.Term.Context = strings.Repeat("long context ", 100)
		entries = append(entries, e)
	}
	e := engine(t, nil, entries)
	e.Options.CandidatesPerMention = 1
	e.Options.RerankAmbiguous = true
	e.Reranker = incompleteScopeRanker{}
	result, err := e.Lookup(context.Background(), "Raven")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Terms()) != 5 || len(result.Mentions) != 1 || len(result.Mentions[0].Candidates) != 5 {
		t.Fatalf("authored alternatives were overwritten/dropped: %+v", result)
	}
	seen := map[string]bool{}
	for _, doc := range result.Terms() {
		seen[doc.Glossary] = true
	}
	if len(seen) != 5 {
		t.Fatal("missing provenance")
	}
	e.Options.MaxCandidates = 2
	result, err = e.Lookup(context.Background(), "Raven")
	if err != nil || len(result.Terms()) != 2 || !result.Truncated || result.OmittedCandidates != 3 || len(result.Warnings) == 0 {
		t.Fatalf("global limit silently dropped glossary alternatives: %+v %v", result, err)
	}
}
