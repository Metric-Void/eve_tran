package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"eve-tran/internal/debugtrace"
	"eve-tran/internal/embedding"
	"eve-tran/internal/glossary"
	"eve-tran/internal/retrieval"
	"eve-tran/internal/sde"

	"github.com/jackc/pgx/v5"
	pgvector "github.com/pgvector/pgvector-go"
)

type EmbeddingState struct {
	ID       string
	Complete bool
}

type EmbeddingProgress struct {
	EmbeddingState
	Busy, Pending     bool
	Batches, Embedded int
}

func (s *Store) EmbeddingCounts(ctx context.Context, indexID, scope string) (map[string]int, error) {
	var total, ready int
	err := s.pool.QueryRow(ctx, `SELECT count(*),count(c.content_hash)
		FROM embedding_index_documents m JOIN embedding_indexes i USING(index_id)
		LEFT JOIN embedding_cache c ON c.profile=i.profile AND c.scope=m.scope AND c.content_hash=m.content_hash
		WHERE m.index_id=$1 AND (m.source='sde' OR m.scope=$2)`, indexID, scope).Scan(&total, &ready)
	return map[string]int{"documents": total, "embedded": ready, "pending": total - ready}, err
}

func embeddingIndexID(profile, glossaryGeneration, sdeGeneration string) string {
	return digest("embedding-index-v1", profile, glossaryGeneration, sdeGeneration)
}

func (s *Store) EmbeddingIndex(ctx context.Context, profile, glossaryGeneration, sdeGeneration string) (EmbeddingState, error) {
	state := EmbeddingState{ID: embeddingIndexID(profile, glossaryGeneration, sdeGeneration)}
	err := s.pool.QueryRow(ctx, `SELECT complete FROM embedding_indexes WHERE index_id=$1`, state.ID).Scan(&state.Complete)
	if errors.Is(err, pgx.ErrNoRows) {
		return state, nil
	}
	return state, err
}

// IndexEmbeddings resumes an immutable document manifest. Each successful batch
// is committed independently for reuse after cancellation/restart. Readers never
// use the index until all manifest entries have matching cached vectors.
func (s *Store) IndexEmbeddings(ctx context.Context, client *embedding.Client, glossaryGeneration, sdeGeneration string, maxBatches int) (EmbeddingProgress, error) {
	if client == nil || maxBatches < 1 || maxBatches > 1000 {
		return EmbeddingProgress{}, errors.New("invalid embedding indexing budget")
	}
	connection, err := s.pool.Acquire(ctx)
	if err != nil {
		return EmbeddingProgress{}, err
	}
	defer connection.Release()
	var locked bool
	if err := connection.QueryRow(ctx, `SELECT pg_try_advisory_lock(736294021,hashtext(current_schema()))`).Scan(&locked); err != nil {
		return EmbeddingProgress{}, err
	}
	if !locked {
		return EmbeddingProgress{Busy: true}, nil
	}
	defer func() {
		unlock, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := connection.Exec(unlock, `SELECT pg_advisory_unlock(736294021,hashtext(current_schema()))`); err != nil {
			_ = connection.Conn().Close(unlock)
		}
	}()
	profile := client.Profile()
	result := EmbeddingProgress{EmbeddingState: EmbeddingState{ID: embeddingIndexID(profile.ID, glossaryGeneration, sdeGeneration)}}
	err = connection.QueryRow(ctx, `SELECT complete FROM embedding_indexes WHERE index_id=$1`, result.ID).Scan(&result.Complete)
	if err == nil && result.Complete {
		return result, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return result, err
	}
	tx, err := connection.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `INSERT INTO embedding_profiles(profile,model,dimensions,preprocessing)
		VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, profile.ID, profile.Model, profile.Dimensions, profile.Preprocessing); err != nil {
		return result, err
	}
	created, err := tx.Exec(ctx, `INSERT INTO embedding_indexes(index_id,profile,glossary_generation,sde_generation)
		VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, result.ID, profile.ID, glossaryGeneration, sdeGeneration)
	if err != nil {
		return result, err
	}
	if created.RowsAffected() != 0 {
		if sdeGeneration != "" {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM sde_datasets WHERE generation=$1)`, sdeGeneration).Scan(&exists); err != nil || !exists {
				return result, errors.New("embedding index requires an existing SDE generation")
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO embedding_index_documents(index_id,source,scope,document_id,content_hash)
			SELECT $1,'glossary',scope,document_id,content_hash FROM glossary_documents WHERE generation=$2`,
			result.ID, glossaryGeneration); err != nil {
			return result, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO embedding_index_documents(index_id,source,scope,document_id,content_hash)
			SELECT DISTINCT $1,'sde','','sde:'||e.document_key,e.document_key FROM sde_dataset_tables d
			JOIN sde_documents e USING(table_key) WHERE d.generation=$2 ON CONFLICT DO NOTHING`,
			result.ID, sdeGeneration); err != nil {
			return result, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return result, err
	}
	// Count unique scoped vector inputs, not manifest rows: multiple documents
	// can share a cached vector. Use the locked connection, not another pool slot.
	var total, done int
	if err := connection.QueryRow(ctx, `SELECT count(*),count(c.content_hash)
		FROM (SELECT DISTINCT scope,content_hash FROM embedding_index_documents WHERE index_id=$1) m
		LEFT JOIN embedding_cache c ON c.profile=$2 AND c.scope=m.scope AND c.content_hash=m.content_hash`,
		result.ID, profile.ID).Scan(&total, &done); err != nil {
		return result, err
	}
	started, cached := time.Now(), done
	logProgress := func(message string, processing int, warn bool) {
		args := []any{"index_id", result.ID, "total", total, "done", done,
			"processing", processing, "remaining", total - done - processing,
			"cached", cached, "embedded_this_pass", result.Embedded,
			"batches", result.Batches, "elapsed_ms", time.Since(started).Milliseconds()}
		if warn {
			slog.WarnContext(ctx, message, args...)
		} else {
			slog.InfoContext(ctx, message, args...)
		}
	}
	logProgress("embedding indexing started", 0, false)
	finished := false
	defer func() {
		if !finished {
			// Failed/cancelled batches are not committed and remain pending.
			logProgress("embedding indexing interrupted; uncommitted inputs remain pending", 0, true)
		}
	}()
	// Each provider request contains at most one scope. In particular, private
	// user records never share a request or cache key with another user's records.
	for batch := 0; batch < maxBatches; batch++ {
		var scope string
		err := connection.QueryRow(ctx, `SELECT m.scope FROM embedding_index_documents m
			WHERE m.index_id=$1 AND NOT EXISTS(SELECT 1 FROM embedding_cache c
				WHERE c.profile=$2 AND c.scope=m.scope AND c.content_hash=m.content_hash)
			ORDER BY m.scope LIMIT 1`, result.ID, profile.ID).Scan(&scope)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return result, err
		}
		rows, err := connection.Query(ctx, `SELECT DISTINCT ON(m.content_hash) m.content_hash,m.source,
			CASE WHEN m.source='glossary' THEN
				(SELECT g.document FROM glossary_documents g WHERE g.generation=$3 AND g.scope=m.scope AND g.document_id=m.document_id)
			ELSE (SELECT e.document FROM sde_dataset_tables d JOIN sde_documents e USING(table_key)
				WHERE d.generation=$4 AND e.document_key=substring(m.document_id FROM 5) LIMIT 1) END
			FROM embedding_index_documents m
			WHERE m.index_id=$1 AND m.scope=$5 AND NOT EXISTS(SELECT 1 FROM embedding_cache c
				WHERE c.profile=$2 AND c.scope=m.scope AND c.content_hash=m.content_hash)
			ORDER BY m.content_hash,m.source,m.document_id LIMIT $6`,
			result.ID, profile.ID, glossaryGeneration, sdeGeneration, scope, client.BatchSize())
		if err != nil {
			return result, err
		}
		var hashes, texts []string
		for rows.Next() {
			var hash, source string
			var raw []byte
			if err := rows.Scan(&hash, &source, &raw); err != nil {
				rows.Close()
				return result, err
			}
			var term glossary.Term
			if source == "sde" {
				var doc sde.Document
				if err := json.Unmarshal(raw, &doc); err != nil {
					rows.Close()
					return result, errors.New("invalid official embedding document")
				}
				term = doc.Candidate()
			} else if err := json.Unmarshal(raw, &term); err != nil {
				rows.Close()
				return result, errors.New("invalid glossary embedding document")
			}
			hashes, texts = append(hashes, hash), append(texts, client.DocumentText(term))
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return result, err
		}
		if len(texts) == 0 {
			return result, errors.New("embedding manifest has an unresolved document")
		}
		logProgress("embedding batch processing", len(texts), false)
		vectors, err := client.Vectors(ctx, texts)
		if err != nil {
			return result, err
		}
		batchTx, err := connection.Begin(ctx)
		if err != nil {
			return result, err
		}
		for i, vector := range vectors {
			_, err = batchTx.Exec(ctx, `INSERT INTO embedding_cache(profile,scope,content_hash,embedding)
				VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, profile.ID, scope, hashes[i], pgvector.NewVector(vector))
			if err != nil {
				break
			}
		}
		if err != nil {
			_ = batchTx.Rollback(context.Background())
			return result, err
		}
		if err := batchTx.Commit(ctx); err != nil {
			return result, err
		}
		result.Batches++
		result.Embedded += len(vectors)
		done += len(vectors)
		logProgress("embedding batch committed", 0, false)
	}
	_, err = connection.Exec(ctx, `UPDATE embedding_indexes i SET complete=true,completed_at=now()
		WHERE i.index_id=$1 AND NOT i.complete AND NOT EXISTS(
			SELECT 1 FROM embedding_index_documents m WHERE m.index_id=i.index_id AND NOT EXISTS(
				SELECT 1 FROM embedding_cache c WHERE c.profile=i.profile AND c.scope=m.scope AND c.content_hash=m.content_hash))`, result.ID)
	if err != nil {
		return result, err
	}
	err = connection.QueryRow(ctx, `SELECT complete FROM embedding_indexes WHERE index_id=$1`, result.ID).Scan(&result.Complete)
	result.Pending = !result.Complete
	if err == nil {
		finished = true
		if result.Complete {
			logProgress("embedding indexing complete", 0, false)
		} else {
			logProgress("embedding indexing paused at batch budget; will resume", 0, false)
		}
	}
	return result, err
}

// HybridSearch authorizes and pins document membership before cosine ranking.
// Cache entries alone cannot authorize a document or expose another scope.
func (s *Store) HybridSearch(ctx context.Context, indexID, scope, query string, vector []float32, limit int) ([]glossary.Term, error) {
	return s.HybridSearchMulti(ctx, indexID, scope, query, [][]float32{vector}, limit)
}

func (s *Store) HybridSearchMulti(ctx context.Context, indexID, scope, query string, vectors [][]float32, limit int) ([]glossary.Term, error) {
	if len(vectors) == 0 || len(vectors) > 8 {
		return nil, errors.New("hybrid search requires between one and eight query vectors")
	}
	if limit <= 0 {
		return []glossary.Term{}, nil
	}
	for _, vector := range vectors {
		if err := validateVector(vector); err != nil {
			return nil, err
		}
	}
	limit = min(limit, 128)
	var profile, glossaryGeneration, sdeGeneration string
	var dimensions int
	err := s.pool.QueryRow(ctx, `SELECT i.profile,i.glossary_generation,i.sde_generation,p.dimensions
		FROM embedding_indexes i JOIN embedding_profiles p USING(profile)
		WHERE i.index_id=$1 AND i.complete`, indexID).
		Scan(&profile, &glossaryGeneration, &sdeGeneration, &dimensions)
	if err != nil {
		return nil, errors.New("complete compatible embedding index is unavailable")
	}
	for _, vector := range vectors {
		if dimensions != len(vector) {
			return nil, errors.New("complete compatible embedding index is unavailable")
		}
	}
	lexical, err := s.Grounded(ctx, glossaryGeneration, scope, sdeGeneration, query, limit)
	if err != nil {
		return nil, err
	}
	lists := [][]glossary.Term{lexical}
	allScores := []map[string]any{}
	for queryIndex, vector := range vectors {
		rows, err := s.pool.Query(ctx, `WITH authorized AS MATERIALIZED(
			SELECT m.source,m.scope,m.document_id,c.embedding FROM embedding_index_documents m
			JOIN embedding_cache c ON c.profile=$2 AND c.scope=m.scope AND c.content_hash=m.content_hash
			WHERE m.index_id=$1 AND (m.source='sde' OR m.scope=$3)
		)
		SELECT a.source,CASE WHEN a.source='glossary' THEN
			(SELECT g.document FROM glossary_documents g WHERE g.generation=$4 AND g.scope=a.scope AND g.document_id=a.document_id)
		ELSE (SELECT e.document FROM sde_dataset_tables d JOIN sde_documents e USING(table_key)
			WHERE d.generation=$5 AND e.document_key=substring(a.document_id FROM 5) LIMIT 1) END,
			1 - (a.embedding <=> $6) AS cosine_similarity
		FROM authorized a ORDER BY a.embedding <=> $6,a.source,a.document_id LIMIT $7`,
			indexID, profile, scope, glossaryGeneration, sdeGeneration, pgvector.NewVector(vector), limit)
		if err != nil {
			return nil, err
		}
		dense := []glossary.Term{}
		scores := []map[string]any{}
		for rows.Next() {
			var source string
			var raw []byte
			var similarity float64
			if err := rows.Scan(&source, &raw, &similarity); err != nil {
				rows.Close()
				return nil, err
			}
			var term glossary.Term
			if source == "sde" {
				var doc sde.Document
				if err := json.Unmarshal(raw, &doc); err != nil {
					rows.Close()
					return nil, err
				}
				term = doc.Candidate()
			} else if err := json.Unmarshal(raw, &term); err != nil {
				rows.Close()
				return nil, err
			}
			dense = append(dense, term)
			if debugtrace.Enabled(ctx) {
				scores = append(scores, map[string]any{"document": term, "cosine_similarity": similarity})
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		lists = append(lists, dense)
		allScores = append(allScores, map[string]any{"query_index": queryIndex, "documents": scores})
	}
	debugtrace.Add(ctx, "retrieval.hybrid", map[string]any{"index": indexID, "scope": scope, "lexical": lexical, "semantic_queries": allScores})
	return retrieval.FuseContext(ctx, query, limit, lists...), nil
}
