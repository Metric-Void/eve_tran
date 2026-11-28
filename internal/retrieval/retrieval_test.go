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

func TestFusionPreservesHomonymsAndExactSlang(t *testing.T) {
	ship := glossary.Term{ID: "ship", Names: map[string]string{"en": "Raven", "zh": "乌鸦级"}, Context: "Caldari battleship"}
	bird := glossary.Term{ID: "bird", Names: map[string]string{"en": "Raven", "zh": "渡鸦"}, Context: "Bird"}
	cyno := glossary.Term{ID: "cyno", Names: map[string]string{"en": "Cynosural field"}, Slang: "开cyno", Context: "Informal fleet activation command"}
	official := glossary.Term{ID: "ship", Source: "sde", Names: map[string]string{"en": "Raven"}, Context: "Official battleship sense"}
	docs := Fuse("Raven", 10, []glossary.Term{ship, bird}, []glossary.Term{official}, []glossary.Term{cyno, ship})
	if len(docs) != 4 || docs[0].ID != "ship" || docs[0].Source == "sde" {
		t.Fatalf("exact boost/dedup/source identities: %#v", docs)
	}
	foundBird, foundOfficial := false, false
	for _, doc := range docs {
		foundBird = foundBird || doc.ID == "bird"
		foundOfficial = foundOfficial || doc.Source == "sde"
	}
	if !foundBird || !foundOfficial {
		t.Fatal("overlapping names/IDs collapsed distinct senses")
	}
	docs = Fuse("请开cyno", 1, []glossary.Term{cyno}, []glossary.Term{ship, bird})
	if len(docs) != 1 || docs[0].ID != "cyno" {
		t.Fatal("mixed-language slang exact candidate was lost")
	}
}
