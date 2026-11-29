// Package runtime builds immutable request snapshots and atomically activates reloads.
package runtime

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"eve-tran/internal/config"
	"eve-tran/internal/debugtrace"
	"eve-tran/internal/embedding"
	"eve-tran/internal/glossary"
	"eve-tran/internal/postgres"
	"eve-tran/internal/rerank"
	"eve-tran/internal/retrieval"
	"eve-tran/internal/sde"
	"eve-tran/internal/termbase"
	"eve-tran/internal/translation"
)

type Factory func(context.Context, config.LLM) (translation.Translator, error)

type credential struct {
	digest []byte
	scope  string
}

type Snapshot struct {
	Server               config.Server
	Debug                config.Debug
	Glossary             *glossary.Snapshot
	Translator           translation.Translator
	keys                 []credential
	database             *postgres.Store
	ranker               retrieval.Reranker
	rerank               config.Rerank
	sdeClient            *sde.Client
	sdeState             postgres.SDEState
	sdeTarget            postgres.SDEState
	embedder             *embedding.Client
	embeddingSettings    config.Embedding
	index                postgres.EmbeddingState
	retrievalSettings    termbase.Options
	publicDictionary     *termbase.Index
	glossaryDictionaries map[string]*termbase.Index
}

func (s *Snapshot) Searcher(scope string) retrieval.Searcher {
	if s.retrievalSettings.Mode == "dictionary" {
		private := s.glossaryDictionaries[scope]
		if private == nil {
			private = s.glossaryDictionaries["shared"]
		}
		return termbase.Engine{Public: s.publicDictionary, Glossary: private,
			Options: s.retrievalSettings, Reranker: s.ranker}
	}
	var base retrieval.Searcher
	if s.embedder != nil {
		base = retrieval.SearchFunc(func(ctx context.Context, query string, limit int) ([]glossary.Term, error) {
			if limit <= 0 || strings.TrimSpace(query) == "" {
				return []glossary.Term{}, nil
			}
			if !s.index.Complete {
				return nil, errors.New("embedding index is awaiting initial indexing")
			}
			lexical, err := s.database.Grounded(ctx, s.Glossary.Revision, scope, s.sdeState.Generation, query, limit)
			if err != nil {
				return nil, err
			}
			queries := retrieval.AnchorQueries(query, lexical, 3)
			vectors, err := s.embedder.Queries(ctx, queries)
			if err != nil {
				return nil, err
			}
			debugtrace.Add(ctx, "retrieval.query_anchors", map[string]any{"queries": queries})
			return s.database.HybridSearchMulti(ctx, s.index.ID, scope, query, vectors, limit)
		})
	} else if s.database != nil && s.sdeState.Generation != "" {
		base = retrieval.SearchFunc(func(ctx context.Context, query string, limit int) ([]glossary.Term, error) {
			return s.database.Grounded(ctx, s.Glossary.Revision, scope, s.sdeState.Generation, query, limit)
		})
	} else if s.database != nil {
		base = s.database.Scoped(s.Glossary.Revision, scope)
	} else {
		base = retrieval.Memory(s.Glossary.ForScope(scope))
	}
	return retrieval.Service{
		Base: base, Reranker: s.ranker, CandidateLimit: s.rerank.CandidateLimit, TopN: s.rerank.TopN,
	}
}

func (s *Snapshot) CheckDatabase(ctx context.Context) error {
	if s.database != nil {
		return s.database.Ping(ctx)
	}
	return nil
}

func (s *Snapshot) GroundingMode() string {
	if s.retrievalSettings.Mode == "dictionary" {
		if s.HasSDE() {
			return "dictionary_sde"
		}
		return "dictionary_glossary"
	}
	if s.HasEmbeddings() {
		if s.HasSDE() {
			return "hybrid_sde_database"
		}
		return "hybrid_glossary_database"
	}
	if s.HasSDE() {
		return "sde_database"
	}
	if s.database != nil {
		return "glossary_database"
	}
	return "glossary_only"
}

func (s *Snapshot) HasSDE() bool { return s.sdeState.Generation != "" }

func (s *Snapshot) AwaitingSDE() bool {
	return s.sdeClient != nil && !s.HasSDE() && s.sdeTarget.Generation == ""
}

func (s *Snapshot) HasEmbeddings() bool { return s.embedder != nil && s.index.Complete }

func (s *Snapshot) AwaitingEmbeddings() bool {
	return s.retrievalSettings.Mode != "dictionary" && s.embedder != nil && !s.index.Complete
}

func (s *Snapshot) TraceSecrets(ctx context.Context) {
	if source, ok := s.Translator.(interface{ TraceSecrets(context.Context) }); ok {
		source.TraceSecrets(ctx)
	}
	if s.embedder != nil {
		s.embedder.TraceSecrets(ctx)
	}
	if source, ok := s.ranker.(interface{ TraceSecrets(context.Context) }); ok {
		source.TraceSecrets(ctx)
	}
}

func (s *Snapshot) TraceRequest(ctx context.Context, scope string) {
	s.TraceSecrets(ctx)
	debugtrace.Add(ctx, "request.snapshot", map[string]any{
		"scope": scope, "grounding": s.GroundingMode(), "glossary_generation": s.Glossary.Revision,
		"sde_generation": s.sdeState.Generation, "sde_release": s.sdeState.Release,
		"embedding_index": s.index.ID,
	})
}

func (s *Snapshot) DebugStatus(ctx context.Context, scope string) map[string]any {
	status := map[string]any{"scope": scope, "grounding": s.GroundingMode(),
		"glossary_generation": s.Glossary.Revision, "glossary_entries": len(s.Glossary.ForScope(scope)),
		"sde_release": s.sdeState.Release, "sde_pending_release": s.sdeTarget.Release,
		"awaiting_sde": s.AwaitingSDE(), "awaiting_embeddings": s.AwaitingEmbeddings(),
		"provider_enabled": s.Translator != nil}
	status["embedding"] = map[string]any{"model": s.embeddingSettings.Model, "dimensions": s.embeddingSettings.Dimensions, "enabled": s.embedder != nil}
	status["retrieval"] = s.retrievalSettings
	status["dictionary_public_entries"] = s.publicDictionary.Len()
	if s.database != nil {
		status["database_ready"] = s.database.Ping(ctx) == nil
	} else {
		status["database_ready"] = false
	}
	if info, ok := s.Translator.(interface{ DebugInfo() any }); ok {
		status["translation"] = info.DebugInfo()
	}
	if s.embedder != nil {
		status["embedding_profile"] = s.embedder.Profile()
		state, err := s.database.EmbeddingIndex(ctx, s.embedder.Profile().ID, s.Glossary.Revision, s.sdeTarget.Generation)
		if err == nil {
			status["embedding_target_index"] = state
			if counts, err := s.database.EmbeddingCounts(ctx, state.ID, scope); err == nil {
				status["embedding_progress"] = counts
			}
		}
	}
	return status
}

func (s *Snapshot) Authenticate(token string) (string, bool) {
	// Configured digests are authoritative; do not silently reject a matching
	// key based on an undocumented minimum length. Keep the work bound.
	if len(token) == 0 || len(token) > 512 {
		return "", false
	}
	digest := sha256.Sum256([]byte(token))
	for _, key := range s.keys {
		if subtle.ConstantTimeCompare(digest[:], key.digest) == 1 {
			return key.scope, true
		}
	}
	return "", false
}

type Store struct {
	path            string
	factory         Factory
	current         atomic.Pointer[Snapshot]
	mu              sync.Mutex
	database        *postgres.Store
	databaseConfig  config.Database
	databaseHash    [32]byte
	sdeCancel       context.CancelFunc
	embeddingCancel context.CancelFunc
	indexWake       chan struct{}
	workers         sync.WaitGroup
	closed          bool
}

func New(ctx context.Context, path string, factory Factory) (*Store, error) {
	s := &Store{path: path, factory: factory, indexWake: make(chan struct{}, 1)}
	if err := s.Reload(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Current() *Snapshot { return s.current.Load() }

// Close is called after HTTP shutdown, never while requests still use snapshots.
func (s *Store) Close() {
	s.mu.Lock()
	s.closed = true
	if s.sdeCancel != nil {
		s.sdeCancel()
	}
	if s.embeddingCancel != nil {
		s.embeddingCancel()
	}
	s.mu.Unlock()
	s.workers.Wait()
	if s.database != nil {
		s.database.Close()
	}
}

func (s *Store) Reload(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("runtime is closed")
	}
	cfg, err := config.Load(s.path)
	if err != nil {
		return err
	}
	if old := s.Current(); old != nil && old.Server.Address != cfg.Server.Address {
		return errors.New("listener address changed; restart required")
	}
	if old := s.Current(); old != nil && (old.Debug.Enabled != cfg.Debug.Enabled || old.Debug.Address != cfg.Debug.Address ||
		old.Debug.AllowNonLoopback != cfg.Debug.AllowNonLoopback) {
		return errors.New("debug listener changed; restart required")
	}
	dsn := ""
	var client *sde.Client
	if cfg.SDE.Enabled {
		client, err = sde.NewClient(cfg.SDE.Options())
		if err != nil {
			return err
		}
	}
	var sdeState postgres.SDEState
	if cfg.Database.Enabled {
		dsn = os.Getenv(cfg.Database.URLEnv)
		if dsn == "" {
			return errors.New("database connection environment variable is empty")
		}
	}
	databaseHash := sha256.Sum256([]byte(dsn))
	if s.Current() != nil && (cfg.Database != s.databaseConfig || databaseHash != s.databaseHash) {
		return errors.New("database configuration changed; restart required")
	}
	terms, err := glossary.Load(cfg.Glossaries)
	if err != nil {
		return err
	}
	provider, err := s.factory(ctx, cfg.LLM)
	if err != nil {
		return err
	}
	if cfg.LLM.Enabled && provider == nil {
		return errors.New("enabled provider could not be prepared")
	}
	ranker, err := rerank.New(cfg.Rerank)
	if err != nil {
		return err
	}
	embedder, err := embedding.New(cfg.Embedding)
	if err != nil {
		return err
	}
	var index postgres.EmbeddingState
	if cfg.Database.Enabled {
		if s.database == nil {
			s.database, err = postgres.OpenWithTimeouts(ctx, dsn, cfg.Database.ConnectTimeout, cfg.Database.MigrationTimeout)
			if err != nil {
				return err
			}
		}
		dbctx, cancel := context.WithTimeout(ctx, cfg.Database.ConnectTimeout)
		defer cancel()
		scopes := make([]string, 0, len(cfg.Glossaries))
		for scope := range cfg.Glossaries {
			scopes = append(scopes, scope)
		}
		if err := s.database.Import(dbctx, terms, scopes); err != nil {
			return errors.New("could not materialize glossary generation")
		}
		if client != nil {
			sdeState, err = s.database.ActiveSDE(dbctx, client.SourceID())
			if err != nil {
				return errors.New("could not load SDE generation")
			}
		}
		if embedder != nil {
			index, err = s.database.EmbeddingIndex(dbctx, embedder.Profile().ID, terms.Revision, sdeState.Generation)
			if err != nil {
				return errors.New("could not load embedding index")
			}
		}
	}
	next := &Snapshot{Server: cfg.Server, Debug: cfg.Debug, Glossary: terms, Translator: provider}
	next.retrievalSettings = cfg.Retrieval
	next.database, next.rerank = s.database, cfg.Rerank
	next.sdeClient, next.sdeState = client, sdeState
	next.sdeTarget, next.embedder, next.index = sdeState, embedder, index
	next.embeddingSettings = cfg.Embedding
	// A compatible previous complete pair can serve while a newer SDE generation
	// is being indexed. Never mix new documents with an old vector manifest.
	if old := s.Current(); old != nil && cfg.Retrieval.Mode != "dictionary" && embedder != nil && !index.Complete &&
		old.HasEmbeddings() && old.embedder.Profile().ID == embedder.Profile().ID &&
		old.Glossary.Revision == terms.Revision &&
		((client == nil && old.sdeClient == nil) ||
			(client != nil && old.sdeClient != nil && client.SourceID() == old.sdeClient.SourceID())) {
		next.index, next.sdeState = old.index, old.sdeState
	}
	// Avoid assigning a typed nil *rerank.Client to an interface.
	if ranker != nil {
		next.ranker = ranker
	}
	for _, key := range cfg.APIKeys {
		digest, _ := hex.DecodeString(key.SHA256) // Already validated by config.Load.
		next.keys = append(next.keys, credential{digest: digest, scope: key.Scope})
	}
	if err := next.prepareDictionaries(ctx, s.Current()); err != nil {
		return err
	}
	s.current.Store(next)
	s.databaseConfig, s.databaseHash = cfg.Database, databaseHash
	if s.sdeCancel != nil {
		s.sdeCancel()
	}
	if s.embeddingCancel != nil {
		s.embeddingCancel()
	}
	if embedder != nil {
		workerCtx, cancel := context.WithCancel(context.Background())
		s.embeddingCancel = cancel
		s.workers.Add(1)
		go func() {
			defer s.workers.Done()
			for {
				pending := s.refreshEmbeddings(workerCtx, embedder, cfg.Embedding)
				delay := cfg.Embedding.PollInterval
				if pending {
					delay = min(delay, 5*time.Second)
				}
				timer := time.NewTimer(delay)
				select {
				case <-workerCtx.Done():
					timer.Stop()
					return
				case <-s.indexWake:
					timer.Stop()
				case <-timer.C:
				}
			}
		}()
	}
	if client != nil {
		workerCtx, cancel := context.WithCancel(context.Background())
		s.sdeCancel = cancel
		s.workers.Add(1)
		go func() {
			defer s.workers.Done()
			for {
				busy := s.refreshSDE(workerCtx, client, cfg.SDE.SyncTimeout)
				delay := cfg.SDE.PollInterval
				if busy {
					// Recheck promptly after another replica/reloaded worker
					// finishes; empty replicas should not wait a full hour.
					delay = min(delay, 5*time.Second)
				}
				timer := time.NewTimer(delay)
				select {
				case <-workerCtx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}()
	}
	return nil
}

func (s *Store) refreshSDE(ctx context.Context, client *sde.Client, timeout time.Duration) bool {
	probe, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := s.database.SyncSDE(probe, client)
	if err != nil {
		if ctx.Err() == nil {
			// Upstream bodies/URLs and credentials never enter logs.
			slog.Warn("SDE synchronization failed; retaining last-good translation data")
		}
		return false
	}
	state := result.SDEState
	if result.Busy {
		// Another replica may have activated a generation since our last check.
		state, err = s.database.ActiveSDE(probe, client.SourceID())
		if err != nil {
			return true
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.Current()
	if s.closed || ctx.Err() != nil || current.sdeClient != client || state.Generation == "" {
		return result.Busy
	}
	next := *current
	next.sdeTarget = state
	if next.embedder == nil || next.retrievalSettings.Mode == "dictionary" {
		next.sdeState = state
	}
	if err := next.prepareDictionaries(probe, current); err != nil {
		slog.Warn("dictionary build failed; retaining last-good search snapshot")
		return false
	}
	s.current.Store(&next)
	select {
	case s.indexWake <- struct{}{}:
	default:
	}
	return result.Busy
}

func (s *Store) refreshEmbeddings(ctx context.Context, client *embedding.Client, cfg config.Embedding) bool {
	captured := s.Current()
	if captured.embedder != client || captured.AwaitingSDE() || ctx.Err() != nil {
		return false
	}
	probe, cancel := context.WithTimeout(ctx, cfg.IndexTimeout)
	defer cancel()
	target := captured.sdeTarget
	progress, err := s.database.IndexEmbeddings(probe, client, captured.Glossary.Revision, target.Generation, cfg.MaxBatches)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("embedding indexing failed; retaining complete search generation")
		}
		return false
	}
	state := progress.EmbeddingState
	if progress.Busy {
		state, err = s.database.EmbeddingIndex(probe, client.Profile().ID, captured.Glossary.Revision, target.Generation)
		if err != nil {
			return true
		}
	}
	if !state.Complete {
		return progress.Busy || progress.Pending
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.Current()
	if s.closed || ctx.Err() != nil || current.embedder != client ||
		current.Glossary.Revision != captured.Glossary.Revision || current.sdeTarget.Generation != target.Generation {
		return false
	}
	next := *current
	next.index = state
	if next.retrievalSettings.Mode != "dictionary" {
		next.sdeState = target
	}
	s.current.Store(&next)
	if current.index.ID != state.ID || !current.index.Complete {
		slog.Info("complete embedding index activated", "index_id", state.ID)
	}
	return false
}
