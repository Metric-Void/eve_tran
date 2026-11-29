package runtime

import (
	"context"
	"fmt"
	"log/slog"

	"eve-tran/internal/termbase"
)

func (s *Snapshot) prepareDictionaries(ctx context.Context, old *Snapshot) error {
	if s.retrievalSettings.Mode != "dictionary" {
		return nil
	}
	if old != nil && old.publicDictionary != nil && old.sdeState.Generation == s.sdeState.Generation {
		s.publicDictionary = old.publicDictionary
	} else if s.database != nil && s.sdeState.Generation != "" {
		entries, err := s.database.DictionaryEntries(ctx, s.sdeState.Generation)
		if err != nil {
			return fmt.Errorf("could not read public dictionary entries")
		}
		index, err := termbase.New(ctx, entries)
		if err != nil {
			return fmt.Errorf("could not build public dictionary")
		}
		s.publicDictionary = index
		slog.Info("public dictionary activated", "entries", index.Len(), "sde_generation", s.sdeState.Generation)
	}
	if old != nil && old.Glossary.Revision == s.Glossary.Revision && old.glossaryDictionaries != nil {
		// Keys may have introduced a new scope even when CSV data is unchanged.
		s.glossaryDictionaries = make(map[string]*termbase.Index, len(old.glossaryDictionaries))
		for scope, index := range old.glossaryDictionaries {
			s.glossaryDictionaries[scope] = index
		}
	} else {
		s.glossaryDictionaries = map[string]*termbase.Index{}
	}
	scopes := map[string]bool{"shared": true}
	for _, key := range s.keys {
		scopes[key.scope] = true
	}
	for scope := range scopes {
		if s.glossaryDictionaries[scope] != nil {
			continue
		}
		entries := []termbase.Entry{}
		for _, term := range s.Glossary.ForScope(scope) {
			entries = append(entries, termbase.Entry{Term: term, Table: "glossary"})
		}
		index, err := termbase.New(ctx, entries)
		if err != nil {
			return fmt.Errorf("could not build scoped dictionary")
		}
		s.glossaryDictionaries[scope] = index
	}
	return nil
}
