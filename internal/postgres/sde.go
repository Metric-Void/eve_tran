package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"eve-tran/internal/glossary"
	"eve-tran/internal/retrieval"
	"eve-tran/internal/sde"

	"github.com/jackc/pgx/v5"
)

type SDEState struct {
	Generation string
	Release    string
	ETag       string
}

type SDESyncResult struct {
	SDEState
	UpdatedTables    int
	ReusedTables     int
	DownloadedTables int
	Records          int
	Documents        int
	NotModified      bool
	Busy             bool
}

func (s *Store) ActiveSDE(ctx context.Context, source string) (SDEState, error) {
	var state SDEState
	err := s.pool.QueryRow(ctx, `SELECT d.generation,d.release,d.manifest_etag
		FROM sde_active a JOIN sde_datasets d USING(generation) WHERE a.source_id=$1`, source).
		Scan(&state.Generation, &state.Release, &state.ETag)
	if errors.Is(err, pgx.ErrNoRows) {
		return state, nil
	}
	return state, err
}

func digest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:])
}

// SyncSDE stages translation-only records, not a replica of EVE's entity graph.
// The session lock elects one synchronizer; the transaction activates all changed
// tables together or leaves the complete last-good dataset untouched.
func (s *Store) SyncSDE(ctx context.Context, client *sde.Client) (SDESyncResult, error) {
	connection, err := s.pool.Acquire(ctx)
	if err != nil {
		return SDESyncResult{}, err
	}
	defer connection.Release()
	var locked bool
	if err := connection.QueryRow(ctx, `SELECT pg_try_advisory_lock(736294020,hashtext(current_schema()))`).Scan(&locked); err != nil {
		return SDESyncResult{}, err
	}
	if !locked {
		return SDESyncResult{Busy: true}, nil
	}
	defer func() {
		unlock, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := connection.Exec(unlock, `SELECT pg_advisory_unlock(736294020,hashtext(current_schema()))`); err != nil {
			_ = connection.Conn().Close(unlock)
		}
	}()
	state, err := s.ActiveSDE(ctx, client.SourceID())
	if err != nil {
		return SDESyncResult{}, err
	}
	etag := state.ETag
	for attempt := 0; attempt < 2; attempt++ {
		manifest, nextETag, changed, err := client.FetchManifest(ctx, etag)
		if err != nil {
			return SDESyncResult{}, err
		}
		if !changed {
			if state.Generation == "" {
				return SDESyncResult{}, errors.New("SDE 304 has no active dataset")
			}
			_, err = connection.Exec(ctx, `UPDATE sde_active SET checked_at=now() WHERE source_id=$1`, client.SourceID())
			return SDESyncResult{SDEState: state, NotModified: true}, err
		}
		result, err := s.stageSDE(ctx, connection, client, manifest, nextETag)
		if errors.Is(err, sde.ErrReleaseExpired) && attempt == 0 {
			etag = ""
			continue
		}
		return result, err
	}
	return SDESyncResult{}, errors.New("SDE release expired during bounded synchronization retry")
}

type tablePlan struct {
	name, key          string
	reuse              bool
	records, documents int
}

func (s *Store) stageSDE(ctx context.Context, connection interface {
	Begin(context.Context) (pgx.Tx, error)
}, client *sde.Client, manifest sde.Manifest, etag string) (SDESyncResult, error) {
	tx, err := connection.Begin(ctx)
	if err != nil {
		return SDESyncResult{}, err
	}
	defer tx.Rollback(context.Background())
	result := SDESyncResult{SDEState: SDEState{Release: manifest.Release, ETag: etag}}
	selected := client.Tables()
	plans, tableKeys := []tablePlan{}, map[string]string{}
	download, references := map[string]bool{}, map[string]bool{}
	for _, table := range selected {
		// A parent-name update changes derived context even if the child's own
		// table version is unchanged. Include dependency versions in the cache key.
		parts := []string{client.SourceID(), table, manifest.Tables[table].Version, sde.NormalizerVersion}
		for _, parent := range sde.Dependencies(table, selected) {
			parts = append(parts, parent, manifest.Tables[parent].Version)
		}
		plan := tablePlan{name: table, key: digest(parts...)}
		tableKeys[table] = plan.key
		err := tx.QueryRow(ctx, `SELECT record_count,document_count FROM sde_tables WHERE table_key=$1`,
			plan.key).Scan(&plan.records, &plan.documents)
		switch {
		case err == nil:
			plan.reuse = true
		case errors.Is(err, pgx.ErrNoRows):
			download[table] = true
			for _, parent := range sde.Dependencies(table, selected) {
				download[parent], references[parent] = true, true
			}
		default:
			return SDESyncResult{}, err
		}
		plans = append(plans, plan)
	}
	// Only compact parent name/link summaries live here, for this transaction.
	// No source IDs or relations are persisted to PostgreSQL.
	dictionary := sde.Dictionary{}
	for _, plan := range plans {
		if plan.reuse {
			result.ReusedTables++
			result.Records += plan.records
			result.Documents += plan.documents
			if !download[plan.name] {
				continue
			}
		} else if _, err := tx.Exec(ctx, `INSERT INTO sde_tables(table_key,source_id,table_name,version)
			VALUES($1,$2,$3,$4)`, plan.key, client.SourceID(), plan.name, manifest.Tables[plan.name].Version); err != nil {
			return SDESyncResult{}, err
		}
		rows := make([][]any, 0, 250)
		seen := map[string]bool{}
		documents := 0
		flush := func() error {
			if len(rows) == 0 {
				return nil
			}
			_, err := tx.CopyFrom(ctx, pgx.Identifier{"sde_documents"},
				[]string{"table_key", "document_key", "document", "tokens"}, pgx.CopyFromRows(rows))
			rows = rows[:0]
			return err
		}
		records, schemaHash, err := client.StreamTable(ctx, manifest, plan.name, func(record sde.Record) error {
			if references[plan.name] {
				dictionary.Remember(plan.name, record)
			}
			if plan.reuse || !record.Searchable {
				return nil
			}
			doc := sde.Flatten(plan.name, record, dictionary)
			key := doc.Key()
			if seen[key] {
				return nil // Identical translation records do not need duplicate game identities.
			}
			seen[key] = true
			data, err := json.Marshal(doc)
			if err != nil {
				return err
			}
			names := make([]string, 0, len(doc.Names))
			for _, name := range doc.Names {
				names = append(names, name)
			}
			sort.Strings(names)
			// Put localized names before context so the bounded lexical tokenizer
			// cannot discard names in favor of a long description.
			rows = append(rows, []any{plan.key, key, data, retrieval.Tokens(strings.Join(names, " ") + " " + doc.Context)})
			documents++
			if len(rows) == cap(rows) {
				return flush()
			}
			return nil
		})
		if err != nil {
			return SDESyncResult{}, fmt.Errorf("SDE table %s could not be staged: %w", plan.name, err)
		}
		result.DownloadedTables++
		if plan.reuse {
			if records != plan.records {
				return SDESyncResult{}, errors.New("SDE reference table changed without a version update")
			}
			continue
		}
		if err := flush(); err != nil {
			return SDESyncResult{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE sde_tables SET record_count=$2,document_count=$3,schema_hash=$4 WHERE table_key=$1`,
			plan.key, records, documents, schemaHash); err != nil {
			return SDESyncResult{}, err
		}
		result.Records += records
		result.Documents += documents
		result.UpdatedTables++
	}
	parts := []string{client.SourceID(), manifest.Release}
	if result.Documents == 0 {
		return SDESyncResult{}, errors.New("SDE selection contains no usable translation records")
	}
	for _, table := range selected {
		parts = append(parts, table, tableKeys[table])
	}
	result.Generation = digest(parts...)
	if _, err := tx.Exec(ctx, `INSERT INTO sde_datasets(generation,source_id,release,build_number,manifest_etag)
		VALUES($1,$2,$3,$4,$5) ON CONFLICT(generation)
		DO UPDATE SET manifest_etag=EXCLUDED.manifest_etag`,
		result.Generation, client.SourceID(), manifest.Release, manifest.BuildNumber, etag); err != nil {
		return SDESyncResult{}, err
	}
	for _, table := range selected {
		if _, err := tx.Exec(ctx, `INSERT INTO sde_dataset_tables(generation,table_name,table_key)
			VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, result.Generation, table, tableKeys[table]); err != nil {
			return SDESyncResult{}, err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO sde_active(source_id,generation) VALUES($1,$2)
		ON CONFLICT(source_id) DO UPDATE SET generation=EXCLUDED.generation,checked_at=now()`,
		client.SourceID(), result.Generation); err != nil {
		return SDESyncResult{}, err
	}
	return result, tx.Commit(ctx)
}

func (s *Store) SearchSDE(ctx context.Context, generation, query string, limit int) ([]glossary.Term, error) {
	if limit <= 0 {
		return []glossary.Term{}, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT e.document FROM sde_dataset_tables d
		JOIN sde_documents e USING(table_key)
		WHERE d.generation=$1 AND e.tokens && $2::text[]
			AND (NOT EXISTS(SELECT 1 FROM unnest($2::text[]) q WHERE char_length(q)>=2)
				OR EXISTS(SELECT 1 FROM unnest(e.tokens) t WHERE t=ANY($2) AND char_length(t)>=2))
		ORDER BY (SELECT COALESCE(max(CASE
			WHEN char_length(n.value)>=2 AND strpos(lower($3::text),lower(n.value))>0 THEN 1000000+char_length(n.value)
			WHEN strpos(n.value,'级')>2 AND strpos(lower($3::text),lower(left(n.value,strpos(n.value,'级')-1)))>0 THEN strpos(n.value,'级')-1
			WHEN strpos(n.value,'舰')>2 AND strpos(lower($3::text),lower(left(n.value,strpos(n.value,'舰')-1)))>0 THEN strpos(n.value,'舰')-1
			ELSE 0 END),0) FROM jsonb_each_text(e.document->'names') n) DESC,
			cardinality(ARRAY(SELECT token FROM (SELECT unnest(e.tokens) INTERSECT SELECT unnest($2::text[])) matched(token) WHERE char_length(token)>=2)) DESC,
			char_length((e.document->'names')::text),e.document_key LIMIT $4`,
		generation, retrieval.Tokens(query), query, min(limit, 128))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []glossary.Term{}
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var doc sde.Document
		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, err
		}
		out = append(out, doc.Candidate())
	}
	return out, rows.Err()
}

func (s *Store) Grounded(ctx context.Context, glossaryGeneration, scope, sdeGeneration, query string, limit int) ([]glossary.Term, error) {
	custom, err := s.Search(ctx, glossaryGeneration, scope, query, limit, nil)
	if err != nil {
		return nil, err
	}
	official, err := s.SearchSDE(ctx, sdeGeneration, query, limit)
	if err != nil {
		return nil, err
	}
	lists := [][]glossary.Term{custom, official}
	mentions := append(append([]glossary.Term{}, custom...), official...)
	for _, anchor := range retrieval.AnchorQueries(query, mentions, 3)[1:] {
		expandedCustom, err := s.Search(ctx, glossaryGeneration, scope, anchor, limit, nil)
		if err != nil {
			return nil, err
		}
		expandedOfficial, err := s.SearchSDE(ctx, sdeGeneration, anchor, limit)
		if err != nil {
			return nil, err
		}
		lists = append(lists, expandedCustom, expandedOfficial)
	}
	return retrieval.FuseContext(ctx, query, limit, lists...), nil
}

// Do not merge senses just because a name overlaps: Raven-the-bird and Raven-the-
// ship need separate contexts. The model chooses the applicable sense and honors
// applicable user terminology. No canonical game-ID link is required.
func mergeGrounding(custom, official []glossary.Term, query string, limit int) []glossary.Term {
	out := []glossary.Term{}
	for i := 0; i < max(len(custom), len(official)); i++ {
		if i < len(custom) {
			out = append(out, custom[i])
		}
		if i < len(official) {
			out = append(out, official[i])
		}
	}
	exact := map[string]bool{}
	for _, term := range glossary.Search(out, query, len(out)) {
		exact[term.ID] = true
	}
	sort.SliceStable(out, func(i, j int) bool {
		return exact[out[i].ID] && !exact[out[j].ID]
	})
	return out[:min(max(limit, 0), len(out))]
}
