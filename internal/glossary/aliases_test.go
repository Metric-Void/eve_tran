package glossary

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestCSVSlangIsAnIndependentAliasList(t *testing.T) {
	terms, err := Parse(strings.NewReader("en,zh,slang,context\nDPS,DPS,\" dps, damage per second, 秒伤, 输出位, 火力位, dps, , \",roles\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := Aliases{"dps", "damage per second", "秒伤", "输出位", "火力位"}
	if !reflect.DeepEqual(terms[0].Slang, want) {
		t.Fatalf("aliases=%v", terms[0].Slang)
	}
	raw, err := json.Marshal(terms[0])
	if err != nil || !strings.Contains(string(raw), `"slang":[`) {
		t.Fatalf("payload aliases not an array: %s %v", raw, err)
	}
	other, err := Parse(strings.NewReader("en,zh,slang,context\nDPS,DPS,\"火力位, 输出位, 秒伤, damage per second, dps\",roles\n"))
	if err != nil || terms[0].ID != other[0].ID {
		t.Fatal("alias ordering changed opaque storage identity")
	}
	if _, err := Parse(strings.NewReader("en,slang\nDPS,\"a, b\"\nDPS,\"b,a,a\"\n")); err == nil {
		t.Fatal("equivalent duplicate rows were accepted")
	}
}

func TestHistoricalScalarSlangAndStableSingleAliasIDs(t *testing.T) {
	for _, raw := range []string{`" a, b, a, "`, `["a"," b ","a",""]`} {
		var aliases Aliases
		if err := json.Unmarshal([]byte(raw), &aliases); err != nil || !reflect.DeepEqual(aliases, Aliases{"a", "b"}) {
			t.Fatalf("legacy/current decoding %s: %v %v", raw, aliases, err)
		}
	}
	for _, raw := range []string{`123`, `{}`, `["a",null]`, `[true]`} {
		var aliases Aliases
		if err := json.Unmarshal([]byte(raw), &aliases); err == nil {
			t.Errorf("accepted invalid alias list %s", raw)
		}
	}
	for _, slang := range []string{"", "开cyno"} {
		terms, err := Parse(strings.NewReader("en,slang\ncyno," + slang + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		raw := `{"id":"","names":{"en":"cyno"},"entity_ref":"","policy":"prefer","context":"","slang":` + string(mustJSON(t, slang)) + `}`
		hash := sha256.Sum256(append([]byte("glossary-auto-id-v1\x00"), []byte(raw)...))
		if terms[0].ID != "auto-"+hex.EncodeToString(hash[:]) {
			t.Fatalf("unchanged legacy row ID changed for %q", slang)
		}
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestAliasesCannotMutateSnapshot(t *testing.T) {
	s := &Snapshot{scopes: map[string][]Term{"a": {{ID: "row", Names: map[string]string{"en": "DPS"}, Slang: Aliases{"damage per second"}}}}}
	copy := s.ForScope("a")
	copy[0].Slang[0] = "mutated"
	if s.ForScope("a")[0].Slang[0] != "damage per second" {
		t.Fatal("alias slice mutated immutable snapshot")
	}
}
