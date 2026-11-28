// Package retrieval composes scoped candidate search and optional reranking.
package retrieval

import (
	"context"
	"sort"
	"strings"
	"time"
	"unicode"

	"eve-tran/internal/debugtrace"
	"eve-tran/internal/glossary"

	"golang.org/x/text/unicode/norm"
)

type Searcher interface {
	Search(context.Context, string, int) ([]glossary.Term, error)
}

type SearchFunc func(context.Context, string, int) ([]glossary.Term, error)

func (f SearchFunc) Search(ctx context.Context, query string, limit int) ([]glossary.Term, error) {
	return f(ctx, query, limit)
}

type Reranker interface {
	Rerank(context.Context, string, []glossary.Term, int) ([]glossary.Term, error)
}

type Service struct {
	Base           Searcher
	Reranker       Reranker
	CandidateLimit int
	TopN           int
}

func (s Service) Search(ctx context.Context, query string, limit int) ([]glossary.Term, error) {
	if limit <= 0 {
		return []glossary.Term{}, nil
	}
	start := time.Now()
	candidateLimit := limit
	if s.Reranker != nil {
		candidateLimit = s.CandidateLimit
	}
	docs, err := s.Base.Search(ctx, query, candidateLimit)
	debugtrace.Add(ctx, "retrieval.candidates", map[string]any{"query": query, "limit": candidateLimit, "documents": docs, "failed": err != nil, "duration_ms": time.Since(start).Milliseconds()})
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	if s.Reranker != nil {
		docs, err = s.Reranker.Rerank(ctx, query, docs, min(limit, s.TopN))
	}
	debugtrace.Add(ctx, "retrieval.result", map[string]any{"query": query, "documents": docs, "reranked": s.Reranker != nil, "failed": err != nil, "duration_ms": time.Since(start).Milliseconds()})
	return docs, err
}

func Memory(terms []glossary.Term) Searcher {
	return SearchFunc(func(ctx context.Context, query string, limit int) ([]glossary.Term, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return glossary.Search(terms, query, limit), nil
	})
}

// Fuse combines lexical/dense ranks without merging distinct senses. Exact
// surface matches remain candidates with a large boost, not substitutions.
func Fuse(query string, limit int, lists ...[]glossary.Term) []glossary.Term {
	return FuseContext(context.Background(), query, limit, lists...)
}

func FuseContext(ctx context.Context, query string, limit int, lists ...[]glossary.Term) []glossary.Term {
	key := func(term glossary.Term) string {
		if term.Source == "sde" {
			return "sde\x00" + term.ID
		}
		return "glossary\x00" + term.ID
	}
	docs, scores := map[string]glossary.Term{}, map[string]float64{}
	for _, list := range lists {
		seen := map[string]bool{}
		for rank, term := range list {
			k := key(term)
			if !seen[k] {
				docs[k], seen[k] = term, true
				scores[k] += 1 / float64(60+rank)
			}
		}
	}
	all := make([]glossary.Term, 0, len(docs))
	for _, term := range docs {
		all = append(all, term)
	}
	for _, term := range glossary.Search(all, query, len(all)) {
		scores[key(term)] += 1
	}
	sort.Slice(all, func(i, j int) bool {
		if scores[key(all[i])] == scores[key(all[j])] {
			return key(all[i]) < key(all[j])
		}
		return scores[key(all[i])] > scores[key(all[j])]
	})
	all = all[:min(max(limit, 0), len(all))]
	if debugtrace.Enabled(ctx) {
		ranks := []map[string]any{}
		for i, term := range all {
			ranks = append(ranks, map[string]any{"rank": i + 1, "document": term, "fusion_score": scores[key(term)]})
		}
		debugtrace.Add(ctx, "retrieval.fusion", map[string]any{"query": query, "ranked": ranks})
	}
	return all
}

// Tokens combines ordinary words with CJK unigrams/bigrams. It is a bounded
// lexical candidate generator, not a complete language-specific segmenter.
func Tokens(text string) []string {
	runes := []rune(strings.ToLower(norm.NFKC.String(text)))
	seen := map[string]bool{}
	var word []rune
	add := func(value string) {
		if value != "" && len(seen) < 512 {
			seen[value] = true
		}
	}
	flush := func() {
		add(string(word))
		word = word[:0]
	}
	isCJK := func(r rune) bool {
		return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
	}
	for i, r := range runes {
		switch {
		case isCJK(r):
			flush()
			add(string(r))
			if i+1 < len(runes) && isCJK(runes[i+1]) {
				add(string(runes[i : i+2]))
			}
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			word = append(word, r)
		default:
			flush()
		}
	}
	flush()
	out := make([]string, 0, len(seen))
	for token := range seen {
		out = append(out, token)
	}
	sort.Strings(out)
	return out
}
