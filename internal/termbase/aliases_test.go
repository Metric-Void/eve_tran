package termbase

import (
	"context"
	"strings"
	"testing"

	"eve-tran/internal/glossary"
)

func TestAnySingleAliasFetchesItsWholeRecord(t *testing.T) {
	terms, err := glossary.Parse(strings.NewReader("en,zh,slang,context\nredbox,红框,\"red box, red-box, redboxed, red boxed\",已被对方主动攻击\nDPS,DPS,\"dps, damage per second, 秒伤, 输出位, 火力位\",秒伤或输出角色缩写\n"))
	if err != nil {
		t.Fatal(err)
	}
	entries := []Entry{}
	for _, term := range terms {
		term.Glossary = "imported"
		entries = append(entries, Entry{Term: term, Table: "glossary"})
	}
	e := engine(t, nil, entries)
	e.Options.Fuzzy = false
	for _, tc := range []struct{ query, want string }{
		{"red box", "redbox"}, {"red-box", "redbox"}, {"I got redboxed", "redbox"}, {"now red boxed", "redbox"},
		{"need damage per second", "DPS"}, {"秒伤不足", "DPS"}, {"输出位进组", "DPS"}, {"缺火力位", "DPS"}, {"dps", "DPS"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			result, err := e.Lookup(context.Background(), tc.query)
			docs := result.Terms()
			if err != nil || len(docs) != 1 || docs[0].Names["en"] != tc.want || len(docs[0].Slang) < 4 {
				t.Fatalf("single alias did not fetch the full record: %v %v", docs, err)
			}
			docs[0].Slang[0] = "mutated"
			next, err := e.Search(context.Background(), tc.query, 10)
			if err != nil || next[0].Slang[0] == "mutated" {
				t.Fatal("returned aliases mutated the shared name index")
			}
		})
	}
	for _, query := range []string{"damage", "red boxesXYZ"} {
		result, err := e.Lookup(context.Background(), query)
		if err != nil || len(result.Terms()) != 0 {
			t.Fatalf("alias was tokenized or ignored word boundaries: %q %+v %v", query, result, err)
		}
	}
}
