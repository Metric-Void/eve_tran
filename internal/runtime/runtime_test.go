package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"eve-tran/internal/config"
	"eve-tran/internal/translation"

	"gopkg.in/yaml.v3"
)

func TestAtomicReloadAndKeyRotation(t *testing.T) {
	dir := t.TempDir()
	path, words := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "words.csv")
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(words, []byte("id,en\nship,Raven\n"))
	cfg := config.Defaults()
	cfg.Glossaries["shared"] = "words.csv"
	setKey := func(token string) {
		digest := sha256.Sum256([]byte(token))
		cfg.APIKeys = []config.APIKey{{ID: "client", Scope: "shared", SHA256: hex.EncodeToString(digest[:])}}
		data, err := yaml.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		write(path, data)
	}
	oldToken, newToken := "old-client-token-32-characters-long", "new-client-token-32-characters-long"
	setKey(oldToken)
	factory := func(context.Context, config.LLM) (translation.Translator, error) { return nil, nil }
	store, err := New(context.Background(), path, factory)
	if err != nil {
		t.Fatal(err)
	}
	old := store.Current()
	if _, ok := old.Authenticate(oldToken); !ok {
		t.Fatal("initial key rejected")
	}
	setKey(newToken)
	write(words, []byte("id,en\nship,Raven\nship,duplicate\n"))
	if err := store.Reload(context.Background()); err == nil || store.Current() != old {
		t.Fatal("invalid glossary activated partial runtime")
	}
	if _, ok := store.Current().Authenticate(oldToken); !ok {
		t.Fatal("failed reload revoked the old key")
	}
	write(words, []byte("id,en\n"))
	if err := store.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Current().Authenticate(oldToken); ok {
		t.Fatal("old key remained valid after successful rotation")
	}
	if _, ok := store.Current().Authenticate(newToken); !ok {
		t.Fatal("new key rejected")
	}
	if len(store.Current().Glossary.ForScope("shared")) != 0 || len(old.Glossary.ForScope("shared")) != 1 {
		t.Fatal("deletions or old snapshot isolation failed")
	}
	cfg.Server.Address = "127.0.0.1:9999"
	setKey(newToken)
	current := store.Current()
	if err := store.Reload(context.Background()); err == nil || store.Current() != current {
		t.Fatal("listener change should require restart")
	}
}

func TestConcurrentSnapshots(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := New(context.Background(), path,
		func(context.Context, config.LLM) (translation.Translator, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	for i := 0; i < 8; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for j := 0; j < 30; j++ {
				s := store.Current()
				s.Authenticate("a-long-but-invalid-client-token")
				s.Glossary.ForScope("shared")
			}
		}()
	}
	for i := 0; i < 5; i++ {
		if err := store.Reload(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	workers.Wait()
}
