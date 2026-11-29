package translation

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"eve-tran/internal/config"
	"eve-tran/internal/glossary"
	"eve-tran/internal/termbase"
	"github.com/cloudwego/eino/schema"
)

func TestDictionaryPromptCoversMoreThanTwentyMentions(t *testing.T) {
	docs := []termbase.Entry{}
	text := ""
	for i := 0; i < 72; i++ {
		name := fmt.Sprintf("DictionaryTerm%03d", i)
		docs = append(docs, termbase.Entry{Term: glossary.Term{ID: name, Names: map[string]string{"en": name}}, Table: "glossary"})
		text += name + ". "
	}
	index, err := termbase.New(context.Background(), docs)
	if err != nil {
		t.Fatal(err)
	}
	source := termbase.Engine{Glossary: index, Options: termbase.Defaults()}
	content, _ := json.Marshal(Result{Text: text, Action: UnchangedTarget, DetectedLanguages: []string{"en"}})
	cm := &fakeModel{responses: []*schema.Message{{Role: schema.Assistant, Content: string(content)}}}
	e := &Eino{model: cm, settings: config.Defaults().LLM}
	result, err := e.Translate(context.Background(), Request{Text: text, TargetLanguage: "en", Retriever: source}, nil)
	if err != nil || result.Text != text {
		t.Fatalf("dictionary translation: %v", err)
	}
	var payload struct {
		Dictionary termbase.Result `json:"terminology_matches"`
	}
	if err := json.Unmarshal([]byte(cm.inputs[0][1].Content), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Dictionary.Mentions) != 72 || payload.Dictionary.Truncated {
		t.Fatalf("automatic grounding truncated known mentions: %+v", payload.Dictionary)
	}
	if strings.Contains(cm.inputs[0][1].Content, `"glossary_candidates"`) {
		t.Fatal("dictionary context duplicated in flat payload")
	}
	source.Options.MaxCandidates = 20
	cm.responses = []*schema.Message{{Role: schema.Assistant, Content: string(content)}}
	result, err = e.Translate(context.Background(), Request{Text: text, TargetLanguage: "en", Retriever: source}, nil)
	if err != nil || len(result.RetrievalWarnings) == 0 {
		t.Fatal("retrieval truncation must be visible in the API result")
	}
}

func TestDictionaryToolReturnsTheSameGroupedLookup(t *testing.T) {
	index, err := termbase.New(context.Background(), []termbase.Entry{
		{Term: glossary.Term{ID: "raven", Source: "sde", Names: map[string]string{"en": "Raven", "zh": "乌鸦级"}}, Table: "types"},
	})
	if err != nil {
		t.Fatal(err)
	}
	source := termbase.Engine{Public: index, Options: termbase.Defaults()}
	cm := &fakeModel{responses: []*schema.Message{
		{Role: schema.Assistant, ToolCalls: []schema.ToolCall{{ID: "lookup", Type: "function", Function: schema.FunctionCall{Name: "search_terms", Arguments: `{"query":"Raven"}`}}}},
		{Role: schema.Assistant, Content: validResult},
	}}
	e := &Eino{model: cm, settings: config.Defaults().LLM}
	_, err = e.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh", Retriever: source}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cm.inputs) != 2 {
		t.Fatal("lookup tool did not execute")
	}
	content := cm.inputs[1][3].Content
	if !strings.Contains(content, `"mentions"`) || !strings.Contains(content, `"source_table":"types"`) || !strings.Contains(content, "乌鸦级") {
		t.Fatal("tool did not use grouped dictionary results with provenance")
	}
}
