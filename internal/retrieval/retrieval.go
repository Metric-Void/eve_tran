// Package retrieval defines the search and reranking contracts shared by the
// dictionary engine, translator, and optional reranking provider.
package retrieval

import (
	"context"

	"eve-tran/internal/glossary"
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
