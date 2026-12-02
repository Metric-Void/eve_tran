// Package runtime builds immutable request snapshots and atomically activates reloads.
package runtime

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"eve-tran/internal/config"
	"eve-tran/internal/debugtrace"
	"eve-tran/internal/failurelog"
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
	scopes []string
}

type Snapshot struct {
	Server               config.Server
	Debug                config.Debug
	Logging              failurelog.Options
	Glossary             *glossary.Snapshot
	Translator           translation.Translator
	keys                 []credential
	database             *postgres.Store
	ranker               retrieval.Reranker
	sdeClient            *sde.Client
	sdeState             postgres.SDEState
	sdeTarget            postgres.SDEState
	retrievalSettings    termbase.Options
	publicDictionary     *termbase.Index
	glossaryDictionaries map[string]*termbase.Index
}

func scopeSetKey(scopes []string) string {
	data, _ := json.Marshal(glossary.NormalizeScopes(scopes))
	return string(data)
}

func (s *Snapshot) Searcher(scopes ...string) retrieval.Searcher {
	private := s.glossaryDictionaries[scopeSetKey(scopes)]
	return termbase.Engine{Public: s.publicDictionary, Glossary: private,
		Options: s.retrievalSettings, Reranker: s.ranker}
}

func (s *Snapshot) CheckDatabase(ctx context.Context) error {
	if s.database != nil {
		return s.database.Ping(ctx)
	}
	return nil
}

func (s *Snapshot) GroundingMode() string {
	if s.HasSDE() {
		return "dictionary_sde"
	}
	return "dictionary_glossary"
}

func (s *Snapshot) HasSDE() bool { return s.sdeState.Generation != "" }

func (s *Snapshot) AwaitingSDE() bool {
	return s.sdeClient != nil && !s.HasSDE() && s.sdeTarget.Generation == ""
}

func (s *Snapshot) TraceSecrets(ctx context.Context) {
	if source, ok := s.Translator.(interface{ TraceSecrets(context.Context) }); ok {
		source.TraceSecrets(ctx)
	}
	if source, ok := s.ranker.(interface{ TraceSecrets(context.Context) }); ok {
		source.TraceSecrets(ctx)
	}
}

func (s *Snapshot) TraceRequest(ctx context.Context, scopes []string) {
	s.TraceSecrets(ctx)
	debugtrace.Add(ctx, "request.snapshot", map[string]any{
		"scopes": scopes, "grounding": s.GroundingMode(), "glossary_generation": s.Glossary.Revision,
		"sde_generation": s.sdeState.Generation, "sde_release": s.sdeState.Release,
	})
}

func (s *Snapshot) DebugStatus(ctx context.Context, scopes []string) map[string]any {
	status := map[string]any{"scopes": scopes, "grounding": s.GroundingMode(),
		"glossary_generation": s.Glossary.Revision, "glossary_entries": len(s.Glossary.ForScopes(scopes)),
		"sde_release": s.sdeState.Release, "sde_pending_release": s.sdeTarget.Release,
		"awaiting_sde":     s.AwaitingSDE(),
		"provider_enabled": s.Translator != nil}
	status["retrieval"] = s.retrievalSettings
	status["logging"] = s.Logging
	status["dictionary_public_entries"] = s.publicDictionary.Len()
	if s.database != nil {
		status["database_ready"] = s.database.Ping(ctx) == nil
	} else {
		status["database_ready"] = false
	}
	if info, ok := s.Translator.(interface{ DebugInfo() any }); ok {
		status["translation"] = info.DebugInfo()
	}
	return status
}

func (s *Snapshot) Authenticate(token string) ([]string, bool) {
	// Configured digests are authoritative; do not silently reject a matching
	// key based on an undocumented minimum length. Keep the work bound.
	if len(token) == 0 || len(token) > 512 {
		return nil, false
	}
	digest := sha256.Sum256([]byte(token))
	for _, key := range s.keys {
		if subtle.ConstantTimeCompare(digest[:], key.digest) == 1 {
			return append([]string{}, key.scopes...), true
		}
	}
	return nil, false
}

type Store struct {
	path           string
	factory        Factory
	current        atomic.Pointer[Snapshot]
	mu             sync.Mutex
	database       *postgres.Store
	databaseConfig config.Database
	databaseHash   [32]byte
	sdeCancel      context.CancelFunc
	workers        sync.WaitGroup
	closed         bool
}

func New(ctx context.Context, path string, factory Factory) (*Store, error) {
	s := &Store{path: path, factory: factory}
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
	}
	next := &Snapshot{Server: cfg.Server, Debug: cfg.Debug, Logging: cfg.Logging, Glossary: terms, Translator: provider}
	next.retrievalSettings = cfg.Retrieval
	next.database = s.database
	next.sdeClient, next.sdeState = client, sdeState
	next.sdeTarget = sdeState
	// Avoid assigning a typed nil *rerank.Client to an interface.
	if ranker != nil {
		next.ranker = ranker
	}
	for _, key := range cfg.APIKeys {
		digest, _ := hex.DecodeString(key.SHA256) // Already validated by config.Load.
		next.keys = append(next.keys, credential{digest: digest, scopes: key.AssignedScopes()})
	}
	if err := next.prepareDictionaries(ctx, s.Current()); err != nil {
		return err
	}
	s.current.Store(next)
	s.databaseConfig, s.databaseHash = cfg.Database, databaseHash
	if s.sdeCancel != nil {
		s.sdeCancel()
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
	next.sdeState = state
	if err := next.prepareDictionaries(probe, current); err != nil {
		slog.Warn("dictionary build failed; retaining last-good search snapshot")
		return false
	}
	s.current.Store(&next)
	return result.Busy
}
