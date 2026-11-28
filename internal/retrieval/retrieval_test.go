package retrieval

import (
	"context"
	"reflect"
	"testing"

	"eve-tran/internal/glossary"
)

type fakeRanker struct{ calls int }

func (f *fakeRanker) Rerank(_ context.Context, _ string, docs []glossary.Term, n int) ([]glossary.Term, error) {
	f.calls++
	return []glossary.Term{docs[len(docs)-1]}, nil
}

func TestOptionalReranking(t *testing.T) {
	var limit int
	base := SearchFunc(func(_ context.Context, _ string, n int) ([]glossary.Term, error) {
		limit = n
		return []glossary.Term{{ID: "a"}, {ID: "b"}}, nil
	})
	service := Service{Base: base, CandidateLimit: 40, TopN: 20}
	docs, err := service.Search(context.Background(), "ship", 10)
	if err != nil || limit != 10 || docs[0].ID != "a" {
		t.Fatal("disabled reranking altered the normal path")
	}
	ranker := &fakeRanker{}
	service.Reranker = ranker
	docs, err = service.Search(context.Background(), "ship", 10)
	if err != nil || limit != 40 || ranker.calls != 1 || docs[0].ID != "b" {
		t.Fatal("configured reranking was not applied after candidate retrieval")
	}
}

func TestTokens(t *testing.T) {
	got := Tokens("Ｒａｖｅｎ 去吉他")
	want := []string{"raven", "他", "去", "去吉", "吉", "吉他"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v want %#v", got, want)
	}
}
