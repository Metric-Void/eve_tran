package postgres

import (
	"context"
	"encoding/json"

	"eve-tran/internal/sde"
	"eve-tran/internal/termbase"
)

// DictionaryEntries loads one pinned public generation. The same immutable
// name index is shared across callers; private glossary entries are separate.
func (s *Store) DictionaryEntries(ctx context.Context, generation string) ([]termbase.Entry, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT e.document_key,d.table_name,e.document
		FROM sde_dataset_tables d JOIN sde_documents e USING(table_key)
		WHERE d.generation=$1 ORDER BY e.document_key,d.table_name`, generation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []termbase.Entry{}
	for rows.Next() {
		var key, table string
		var raw []byte
		if err := rows.Scan(&key, &table, &raw); err != nil {
			return nil, err
		}
		var doc sde.Document
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
		out = append(out, termbase.Entry{Term: doc.Candidate(), Table: table})
	}
	return out, rows.Err()
}
