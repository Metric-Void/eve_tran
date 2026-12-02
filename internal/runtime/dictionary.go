package runtime

import (
	"context"
	"fmt"
	"log/slog"

	"eve-tran/internal/termbase"
)

func (s *Snapshot) prepareDictionaries(ctx context.Context, old *Snapshot) error {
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
	s.glossaryDictionaries = map[string]*termbase.Index{}
	for _, key := range s.keys {
		cacheKey := scopeSetKey(key.scopes)
		if s.glossaryDictionaries[cacheKey] != nil {
			continue
		}
		if old != nil && old.Glossary.Revision == s.Glossary.Revision && old.glossaryDictionaries[cacheKey] != nil {
			s.glossaryDictionaries[cacheKey] = old.glossaryDictionaries[cacheKey]
			continue
		}
		entries := []termbase.Entry{}
		for _, term := range s.Glossary.ForScopes(key.scopes) {
			entries = append(entries, termbase.Entry{Term: term, Table: "glossary"})
		}
		index, err := termbase.New(ctx, entries)
		if err != nil {
			return fmt.Errorf("could not build scoped dictionary")
		}
		s.glossaryDictionaries[cacheKey] = index
	}
	return nil
}
