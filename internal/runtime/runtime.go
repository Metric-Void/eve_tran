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
	"sync"
	"sync/atomic"
	"time"

	"eve-tran/internal/config"
	"eve-tran/internal/glossary"
	"eve-tran/internal/postgres"
	"eve-tran/internal/rerank"
	"eve-tran/internal/retrieval"
	"eve-tran/internal/sde"
	"eve-tran/internal/translation"
)

type Factory func(context.Context, config.LLM) (translation.Translator, error)

type credential struct {
	digest []byte
	scope  string
}

type Snapshot struct {
	Server     config.Server
	Glossary   *glossary.Snapshot
	Translator translation.Translator
	keys       []credential
	database   *postgres.Store
	ranker     retrieval.Reranker
	rerank     config.Rerank
	sdeClient  *sde.Client
	sdeState   postgres.SDEState
}

func (s *Snapshot) Searcher(scope string) retrieval.Searcher {
	var base retrieval.Searcher
	if s.database != nil && s.sdeState.Generation != "" {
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
	if s.HasSDE() {
		return "sde_database"
	}
	if s.database != nil {
		return "glossary_database"
	}
	return "glossary_only"
}

func (s *Snapshot) HasSDE() bool { return s.sdeState.Generation != "" }

func (s *Snapshot) AwaitingSDE() bool { return s.sdeClient != nil && !s.HasSDE() }

func (s *Snapshot) Authenticate(token string) (string, bool) {
	if len(token) < 16 || len(token) > 512 {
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
		dbctx, cancel := context.WithTimeout(ctx, cfg.Database.ConnectTimeout)
		defer cancel()
		if s.database == nil {
			s.database, err = postgres.Open(dbctx, dsn)
			if err != nil {
				return err
			}
		}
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
	next := &Snapshot{Server: cfg.Server, Glossary: terms, Translator: provider}
	next.database, next.rerank = s.database, cfg.Rerank
	next.sdeClient, next.sdeState = client, sdeState
	// Avoid assigning a typed nil *rerank.Client to an interface.
	if ranker != nil {
		next.ranker = ranker
	}
	for _, key := range cfg.APIKeys {
		digest, _ := hex.DecodeString(key.SHA256) // Already validated by config.Load.
		next.keys = append(next.keys, credential{digest: digest, scope: key.Scope})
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
	next.sdeState = state
	s.current.Store(&next)
	return result.Busy
}
