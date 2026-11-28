// Package retrieval composes scoped candidate search and optional reranking.
package retrieval

import (
	"context"
	"sort"
	"strings"
	"unicode"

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
	if s.Reranker == nil {
		return s.Base.Search(ctx, query, limit)
	}
	docs, err := s.Base.Search(ctx, query, s.CandidateLimit)
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	return s.Reranker.Rerank(ctx, query, docs, min(limit, s.TopN))
}

func Memory(terms []glossary.Term) Searcher {
	return SearchFunc(func(ctx context.Context, query string, limit int) ([]glossary.Term, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return glossary.Search(terms, query, limit), nil
	})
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
