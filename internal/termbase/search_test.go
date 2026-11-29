package termbase

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"eve-tran/internal/glossary"
)

func entry(id, en, zh, table string) Entry {
	source := "sde"
	if table == "glossary" {
		source = ""
	}
	return Entry{glossary.Term{ID: id, Names: map[string]string{"en": en, "zh": zh}, Source: source, Context: "disambiguation context"}, table}
}
func engine(t *testing.T, public, private []Entry) Engine {
	t.Helper()
	p, err := New(context.Background(), public)
	if err != nil {
		t.Fatal(err)
	}
	g, err := New(context.Background(), private)
	if err != nil {
		t.Fatal(err)
	}
	return Engine{Public: p, Glossary: g, Options: Defaults()}
}
func TestExamplesWithoutDomainRules(t *testing.T) {
	e := engine(t, []Entry{entry("typhoon", "Typhoon", "台风级", "types"),
		entry("skin", "Typhoon Halcyon Dawn SKIN", "台风级寂静黎明涂装", "types"),
		entry("marauder", "Marauder", "掠夺舰", "groups"), entry("pochven", "Pochven", "波赫文", "mapRegions"),
		entry("a", "Absolution", "救赎级", "types"), entry("s", "Salvation", "拯救级", "types"),
		entry("v", "Vexor", "狂怒者级", "types"), entry("o", "Oracle", "预言级", "types"), entry("p", "Prophecy", "先知级", "types")},
		[]Entry{entry("user_pochven", "Pochven", "故土", "glossary")})
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"开着台风进故土 762掠夺不及吾", []string{"Typhoon", "Marauder", "Pochven"}},
		{"我要订一条救赎、10条拯救、100条狂怒，10条预言和10条先知。", []string{"Absolution", "Salvation", "Vexor", "Oracle", "Prophecy"}},
	} {
		r, err := e.Lookup(context.Background(), tc.text)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]bool{}
		for _, m := range r.Mentions {
			for _, c := range m.Candidates {
				found[c.Entry.Term.Names["en"]] = true
			}
		}
		for _, want := range tc.want {
			if !found[want] {
				t.Fatalf("missing %s in %+v", want, r)
			}
		}
	}
	r, err := e.Lookup(context.Background(), "台风级寂静黎明涂装")
	if err != nil || len(r.Mentions) != 1 || r.Mentions[0].Candidates[0].Entry.Term.ID != "skin" {
		t.Fatalf("explicit cosmetic: %+v %v", r, err)
	}
}
func TestLongInputCoverageAndBudgets(t *testing.T) {
	entries := []Entry{}
	text := ""
	for i := 0; i < 72; i++ {
		name := fmt.Sprintf("DictionaryTerm%03d", i)
		entries = append(entries, entry(name, name, "", "types"))
		text += "Please check " + name + ". "
	}
	e := engine(t, entries, nil)
	r, err := e.Lookup(context.Background(), text)
	if err != nil || len(r.Mentions) != 72 || r.Truncated {
		t.Fatalf("long-input coverage: mentions=%d truncated=%t err=%v", len(r.Mentions), r.Truncated, err)
	}
	e.Options.MaxCandidates = 20
	r, err = e.Lookup(context.Background(), text)
	if err != nil || !r.Truncated || r.OmittedMentions != 52 {
		t.Fatalf("missing explicit budget diagnostics: %+v %v", r, err)
	}
}
func TestBoundariesTyposAndScope(t *testing.T) {
	e := engine(t, []Entry{entry("raven", "Raven", "乌鸦级", "types"), entry("typhoon", "Typhoon", "台风级", "types")},
		[]Entry{entry("private", "AliceOnly", "私有词", "glossary")})
	r, err := e.Lookup(context.Background(), "Ravenous and Craven are not matches")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range r.Mentions {
		if strings.EqualFold(m.Text, "Raven") {
			t.Fatal("partial Latin word matched")
		}
	}
	r, err = e.Lookup(context.Background(), "Taking a Typhooon")
	if err != nil || len(r.Mentions) == 0 {
		t.Fatalf("typo not recovered: %+v %v", r, err)
	}
	r, err = e.Lookup(context.Background(), "AliceOnly")
	if err != nil || len(r.Mentions) != 1 {
		t.Fatalf("private dictionary unavailable: %+v %v", r, err)
	}
	other := engine(t, []Entry{entry("raven", "Raven", "乌鸦级", "types")}, nil)
	r, err = other.Lookup(context.Background(), "AliceOnly")
	if err != nil || len(r.Terms()) != 0 {
		t.Fatalf("private dictionary leaked: %+v %v", r, err)
	}
}
func TestContextIsNotAKeyAndResultCannotMutateIndex(t *testing.T) {
	doc := entry("ship", "Raven", "乌鸦级", "types")
	doc.Term.Context = "secret context token xylophone"
	e := engine(t, []Entry{doc}, nil)
	r, err := e.Lookup(context.Background(), "xylophone")
	if err != nil || len(r.Terms()) != 0 {
		t.Fatal("context used as name index")
	}
	r, _ = e.Lookup(context.Background(), "Raven")
	r.Mentions[0].Candidates[0].Entry.Term.Names["en"] = "mutated"
	next, _ := e.Lookup(context.Background(), "Raven")
	if next.Terms()[0].Names["en"] != "Raven" {
		t.Fatal("request mutated shared dictionary")
	}
}

func TestEquivalentNamesCanBridgeAnySharedLanguage(t *testing.T) {
	public := Entry{Term: glossary.Term{ID: "official", Source: "sde", Names: map[string]string{"fr": "Nom officiel", "zh": "官方名称"}}, Table: "types"}
	private := Entry{Term: glossary.Term{ID: "alias", Names: map[string]string{"fr": "Nom officiel", "zh": "玩家别名"}}, Table: "glossary"}
	e := engine(t, []Entry{public}, []Entry{private})
	r, err := e.Lookup(context.Background(), "玩家别名")
	if err != nil || len(r.Terms()) != 2 {
		t.Fatalf("non-English name bridge failed: %+v %v", r, err)
	}
}

func TestSubsequenceCompletionAndVisibleFuzzyBudget(t *testing.T) {
	e := engine(t, []Entry{entry("navy", "Maulus Navy Issue", "毛鲁斯级海军型", "types")}, nil)
	r, err := e.Lookup(context.Background(), "毛鲁斯海军")
	if err != nil || len(r.Mentions) == 0 || r.Mentions[0].Candidates[0].Method != "subsequence" {
		t.Fatalf("subsequence name lookup: %+v %v", r, err)
	}
	e.Options.MaxFuzzyComparisons = 1
	r, err = e.Lookup(context.Background(), "这是一个需要查询的长输入毛鲁斯海军")
	if err != nil || !r.Truncated {
		t.Fatal("fuzzy work budget exhaustion was hidden")
	}
}
func TestValidationAndCancellation(t *testing.T) {
	o := Defaults()
	o.MinPrefixRatio = 0
	if o.Validate() == nil {
		t.Fatal("invalid threshold accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := New(ctx, []Entry{entry("a", "a", "a", "types")}); err == nil {
		t.Fatal("cancelled build succeeded")
	}
}

func TestDescriptionBudgetNeverCrowdsOutKnownNames(t *testing.T) {
	docs := []Entry{}
	text := ""
	for at := 0; at < 12; at++ {
		name := fmt.Sprintf("Term%03d", at)
		doc := entry(name, name, "", "types")
		doc.Term.Context = strings.Repeat("descriptive context ", 40)
		docs = append(docs, doc)
		text += name + " / "
	}
	e := engine(t, docs, nil)
	e.Options.CandidatesPerMention = 1
	baseCost := 0
	for _, doc := range docs {
		doc.Term.Context = ""
		c := Candidate{Entry: doc, Score: 1, MatchedName: Normalize(doc.Term.Names["en"]), Method: "exact"}
		raw, _ := json.Marshal(c)
		baseCost += len([]rune(string(raw)))
	}
	e.Options.MaxPayloadRunes = baseCost + 12*10
	result, err := e.Lookup(context.Background(), text)
	if err != nil || len(result.Mentions) != 12 || result.Truncated || result.ShortenedContexts != 12 {
		t.Fatalf("context displaced required names: %+v %v", result, err)
	}
	actualCost := 0
	for _, m := range result.Mentions {
		raw, _ := json.Marshal(m.Candidates[0])
		actualCost += len([]rune(string(raw)))
	}
	if actualCost > e.Options.MaxPayloadRunes {
		t.Fatal("adaptive description allocation exceeded the payload budget")
	}
}

type contextRanker struct{ queries []string }

func (r *contextRanker) Rerank(_ context.Context, query string, docs []glossary.Term, _ int) ([]glossary.Term, error) {
	r.queries = append(r.queries, query)
	return docs[:1], nil
}
func TestRerankingIsLocalToAnAmbiguousMention(t *testing.T) {
	e := engine(t, []Entry{entry("bird", "Raven", "渡鸦", "types"), entry("ship", "Raven", "乌鸦级", "types"),
		entry("region", "Pochven", "波赫文", "mapRegions")}, nil)
	ranker := &contextRanker{}
	e.Reranker = ranker
	e.Options.RerankAmbiguous = true
	result, err := e.Lookup(context.Background(), "A Raven bird. Pochven.")
	if err != nil || len(result.Mentions) != 2 || len(ranker.queries) != 1 || !strings.Contains(ranker.queries[0], "Mention: raven") ||
		!strings.Contains(ranker.queries[0], "bird") {
		t.Fatalf("mention/context reranking: %+v %v %v", result, ranker.queries, err)
	}
}
