package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"eve-tran/internal/config"
	"eve-tran/internal/translation"

	"gopkg.in/yaml.v3"
)

func TestMultipleScopesIsolationCachingAndReload(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Defaults()
	for name, zh := range map[string]string{"a": "甲舰", "b": "乙舰", "shared": "未授权共享舰", "private": "秘密舰"} {
		path := filepath.Join(dir, name+".csv")
		if err := os.WriteFile(path, []byte("id,en,zh,context\nsame,Raven,"+zh+","+name+" context\n"), 0600); err != nil {
			t.Fatal(err)
		}
		cfg.Glossaries[name] = path
	}
	key := func(id string, scopes []string) config.APIKey {
		hash := sha256.Sum256([]byte(id))
		return config.APIKey{ID: id, SHA256: hex.EncodeToString(hash[:]), Scopes: scopes}
	}
	cfg.APIKeys = []config.APIKey{key("ab", []string{"b", "a", "a"}), key("ba", []string{"a", "b"}), key("public", []string{}), key("a", []string{"a"})}
	path := filepath.Join(dir, "config.yaml")
	write := func() {
		data, err := yaml.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	store, err := New(context.Background(), path, func(context.Context, config.LLM) (translation.Translator, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	old := store.Current()
	if len(old.glossaryDictionaries) != 3 {
		t.Fatalf("scope sets not cached/deduplicated: %d", len(old.glossaryDictionaries))
	}
	check := func(snapshot *Snapshot, token string, want []string) {
		scopes, ok := snapshot.Authenticate(token)
		if !ok {
			t.Fatal("configured key rejected")
		}
		docs, err := snapshot.Searcher(scopes...).Search(context.Background(), "Raven", 20)
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, doc := range docs {
			got = append(got, doc.Glossary)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("token=%s glossaries=%v want=%v", token, got, want)
		}
	}
	check(old, "ab", []string{"a", "b"})
	check(old, "ba", []string{"a", "b"})
	check(old, "public", []string{})
	check(old, "a", []string{"a"})
	scopes, _ := old.Authenticate("ab")
	scopes[0] = "private"
	check(old, "ab", []string{"a", "b"})
	oldA := old.glossaryDictionaries[scopeSetKey([]string{"a"})]
	cfg.APIKeys[0] = key("ab", []string{"a"})
	write()
	if err := store.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	current := store.Current()
	check(current, "ab", []string{"a"})
	check(old, "ab", []string{"a", "b"}) // In-flight requests retain the old authorized snapshot.
	if current.glossaryDictionaries[scopeSetKey([]string{"a"})] != oldA {
		t.Fatal("unchanged scope-set index rebuilt")
	}
	cfg.APIKeys[0] = key("ab", []string{"does-not-exist"})
	write()
	if store.Reload(context.Background()) == nil || store.Current() != current {
		t.Fatal("invalid scope reload replaced active snapshot")
	}
}
