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

func TestExplicitScopesAndCopies(t *testing.T) {
	s := &Snapshot{scopes: map[string][]Term{
		"shared": {{ID: "ship", Names: map[string]string{"en": "Raven", "zh": "乌鸦级"}}},
		"alice":  {{ID: "ship", Names: map[string]string{"zh": "乌鸦"}, Context: "Alice's preference"}},
		"bob":    {{ID: "private", Names: map[string]string{"en": "Secret"}}},
	}}
	alice := s.ForScopes([]string{"shared", "alice", "alice"})
	if len(alice) != 2 || alice[0].Names["en"] != "" || alice[0].Names["zh"] != "乌鸦" || alice[1].Names["en"] != "Raven" || alice[0].Glossary != "alice" || alice[1].Glossary != "shared" {
		t.Fatalf("cross-glossary duplicate was overwritten/merged: %#v", alice)
	}
	alice[0].Names["en"] = "mutated"
	if s.ForScope("alice")[0].Names["en"] != "" {
		t.Fatal("request mutated snapshot")
	}
	if len(s.ForScope("unknown")) != 0 || len(s.ForScopes(nil)) != 0 {
		t.Fatal("implicit glossary access")
	}
	for _, term := range s.ForScope("alice") {
		if term.ID == "private" {
			t.Fatal("cross-scope leakage")
		}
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

func TestSlangIsOptionalAndLanguageAgnostic(t *testing.T) {
	terms, err := Parse(strings.NewReader("id,en,zh,slang,context\ncyno,cyno,诱导,开cyno,Use only in informal activation commands\n"))
	if err != nil || len(terms[0].Slang) != 1 || terms[0].Slang[0] != "开cyno" {
		t.Fatalf("mixed-language slang was not preserved: %#v %v", terms, err)
	}
	if terms[0].Context == "" {
		t.Fatal("slang must retain context for model judgment")
	}
	legacy, err := Parse(strings.NewReader("id,en\nship,Raven\n"))
	if err != nil || len(legacy[0].Slang) != 0 {
		t.Fatal("existing tables without slang must remain valid")
	}
}

func TestIDsAreOptionalAndIndependentOfCSVOrdering(t *testing.T) {
	first, err := Parse(strings.NewReader("en,zh,slang,context\nRaven,乌鸦级,乌鸦,Ship\nInterdictor,轻型拦截舰,轻拦,Fleet role\n"))
	if err != nil || len(first) != 2 {
		t.Fatalf("ID-free CSV: %v %v", first, err)
	}
	reordered, err := Parse(strings.NewReader("context,slang,zh,en,id\nFleet role,轻拦,轻型拦截舰,Interdictor,\nShip,乌鸦,乌鸦级,Raven,\n"))
	if err != nil {
		t.Fatal(err)
	}
	if first[0].ID == "" || first[0].ID != reordered[1].ID ||
		first[1].ID == "" || first[1].ID != reordered[0].ID || first[0].ID == first[1].ID {
		t.Fatal("internal identity depends on row/column order or optional blank ID cells")
	}
}

func TestAutomaticIDsPreserveDistinctAliasesAndSenses(t *testing.T) {
	rows, err := Parse(strings.NewReader("en,slang,context\nRaven,,Ship\nRaven,,Bird\nInterdictor,轻拦,Fleet role\nInterdictor,Dictor,Fleet role\n"))
	if err != nil || len(rows) != 4 {
		t.Fatalf("different senses/aliases were collapsed: %v %v", rows, err)
	}
	seen := map[string]bool{}
	for _, row := range rows {
		if seen[row.ID] {
			t.Fatal("distinct entries share an automatic identity")
		}
		seen[row.ID] = true
	}
	if _, err := Parse(strings.NewReader("en,context\nRaven,Ship\nRaven,Ship\n")); err == nil {
		t.Fatal("identical repeated rows should report a duplicate, not create row-number identities")
	}
	legacy, err := Parse(strings.NewReader("id,en\nship,Raven\n"))
	if err != nil || legacy[0].ID != "ship" {
		t.Fatal("explicit legacy identity was not preserved")
	}
}
