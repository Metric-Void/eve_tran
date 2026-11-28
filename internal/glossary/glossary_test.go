package glossary

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCSV(t *testing.T) {
	input := "\ufeff\"id\",\"en\",\"fr\",\"zh\",\"context\"\n" +
		"\"raven\",\"Raven\",\"\",\"乌鸦级\",\"Ship, not \"\"bird\"\"\"\n"
	terms, err := Parse(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(terms) != 1 || terms[0].Names["zh"] != "乌鸦级" ||
		terms[0].Context != `Ship, not "bird"` || terms[0].Policy != "prefer" {
		t.Fatalf("unexpected parse: %#v", terms)
	}
	if _, ok := terms[0].Names["fr"]; ok {
		t.Fatal("blank cell should be absent")
	}
}

func TestInvalidCSV(t *testing.T) {
	for _, input := range []string{
		"id,en,en\none,a,b\n",
		"id,en,notes\none,a,b\n",
		"id,en\none,a\none,b\n",
		"id,en\none,\n",
		"id,en\n,a\n",
		"id,en\none,a,extra\n",
		"id,en,context\none,a,\"line\nbreak\"\n",
		"id,en,policy\none,a,force\n",
		"id,en,EN\none,a,b\n",
		"id,en\none,\xff\n",
	} {
		if _, err := Parse(strings.NewReader(input)); err == nil {
			t.Errorf("accepted invalid CSV %q", input)
		}
	}
}

func TestScopedFallbackAndCopies(t *testing.T) {
	s := &Snapshot{scopes: map[string][]Term{
		"shared": {{ID: "ship", Names: map[string]string{"en": "Raven", "zh": "乌鸦级"}}},
		"alice":  {{ID: "ship", Names: map[string]string{"zh": "乌鸦"}, Context: "Alice's preference"}},
		"bob":    {{ID: "private", Names: map[string]string{"en": "Secret"}}},
	}}
	alice := s.ForScope("alice")
	if len(alice) != 1 || alice[0].Names["en"] != "Raven" || alice[0].Names["zh"] != "乌鸦" {
		t.Fatalf("missing scoped fallback: %#v", alice)
	}
	alice[0].Names["en"] = "mutated"
	if s.ForScope("alice")[0].Names["en"] != "Raven" {
		t.Fatal("request mutated snapshot")
	}
	if len(Search(s.ForScope("alice"), "Secret", 10)) != 0 {
		t.Fatal("cross-scope leakage")
	}
}

func TestSearchBoundariesAndCJK(t *testing.T) {
	terms := []Term{
		{ID: "ship", Names: map[string]string{"en": "Raven", "zh": "乌鸦级"}},
		{ID: "navy", Names: map[string]string{"en": "Raven Navy Issue"}},
	}
	for _, test := range []struct {
		query string
		count int
	}{
		{"Ravenous", 0}, {"Craven", 0}, {"Raven's fitting", 1},
		{"今晚开Raven去吉他", 1}, {"今晚开乌鸦级", 1}, {"Ｒａｖｅｎ", 1},
		{"Raven Navy Issue", 2},
	} {
		if hits := Search(terms, test.query, 10); len(hits) != test.count {
			t.Errorf("%q: got %d hits, want %d", test.query, len(hits), test.count)
		}
	}
	if hits := Search(terms, "Raven Navy Issue", 1); len(hits) != 1 || hits[0].ID != "navy" {
		t.Fatal("longest match should rank first")
	}
}

func TestSurfaceMatchBaseShipsAndNoisyCJKAliases(t *testing.T) {
	terms := []Term{
		{ID: "skin", Names: map[string]string{"en": "Typhoon Halcyon Dawn SKIN", "zh": "台风级寂静黎明涂装"}},
		{ID: "typhoon", Names: map[string]string{"en": "Typhoon", "zh": "台风级"}},
		{ID: "marauder", Names: map[string]string{"en": "Marauder", "zh": "掠夺舰"}},
		{ID: "soil", Names: map[string]string{"en": "Soil", "ja": "土", "zh": "土壤"}},
		{ID: "single", Names: map[string]string{"zh": "土"}},
	}
	hits := Search(terms, "开着台风进故土 762掠夺不及吾", 10)
	if len(hits) != 3 || (hits[0].ID != "typhoon" && hits[1].ID != "typhoon") ||
		(hits[0].ID != "marauder" && hits[1].ID != "marauder") || hits[2].ID != "skin" {
		t.Fatalf("base entity matching/noise suppression: %#v", hits)
	}
	hits = Search(terms, "台风级寂静黎明涂装", 2)
	if len(hits) != 2 || hits[0].ID != "skin" {
		t.Fatal("an exact cosmetic variant must outrank its base ship")
	}
	if hits := Search(terms, "土", 10); len(hits) != 2 {
		t.Fatal("an explicit one-character query should retain exact one-character names")
	}
}

func TestLoadRevisionAndDeletion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "terms.csv")
	if err := os.WriteFile(path, []byte("id,en\none,Raven\n"), 0600); err != nil {
		t.Fatal(err)
	}
	first, err := Load(map[string]string{"shared": path})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("id,en\n"), 0600); err != nil {
		t.Fatal(err)
	}
	next, err := Load(map[string]string{"shared": path})
	if err != nil {
		t.Fatal(err)
	}
	if next.Revision == first.Revision || len(next.ForScope("shared")) != 0 {
		t.Fatal("deletion was not reflected")
	}
	if len(first.ForScope("shared")) != 1 {
		t.Fatal("old snapshot changed")
	}
}

func TestSlangIsOptionalLanguageAgnosticAndSearchable(t *testing.T) {
	terms, err := Parse(strings.NewReader("id,en,zh,slang,context\ncyno,cyno,诱导,开cyno,Use only in informal activation commands\n"))
	if err != nil || terms[0].Slang != "开cyno" {
		t.Fatalf("mixed-language slang was not preserved: %#v %v", terms, err)
	}
	if hits := Search(terms, "现在开cyno", 10); len(hits) != 1 || hits[0].Context == "" {
		t.Fatal("slang lookup must include the context for model judgment")
	}
	legacy, err := Parse(strings.NewReader("id,en\nship,Raven\n"))
	if err != nil || legacy[0].Slang != "" {
		t.Fatal("existing tables without slang must remain valid")
	}
}
