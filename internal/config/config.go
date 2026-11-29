package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"eve-tran/internal/sde"
	"eve-tran/internal/termbase"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Server     Server            `yaml:"server"`
	APIKeys    []APIKey          `yaml:"api_keys"`
	Glossaries map[string]string `yaml:"glossaries"`
	LLM        LLM               `yaml:"llm"`
	Database   Database          `yaml:"database"`
	Rerank     Rerank            `yaml:"rerank"`
	SDE        SDE               `yaml:"sde"`
	Embedding  Embedding         `yaml:"embedding"`
	Debug      Debug             `yaml:"debug"`
	Retrieval  termbase.Options  `yaml:"retrieval"`
}

type Server struct {
	Address      string `yaml:"address"`
	MaxBodyBytes int64  `yaml:"max_body_bytes"`
}

type APIKey struct {
	ID     string `yaml:"id"`
	SHA256 string `yaml:"sha256"`
	Scope  string `yaml:"scope"`
}

type LLM struct {
	Enabled              bool              `yaml:"enabled"`
	Driver               string            `yaml:"driver"`
	BaseURL              string            `yaml:"base_url"`
	APIKeyEnv            string            `yaml:"api_key_env"`
	APIKeyFile           string            `yaml:"api_key_file"`
	Model                string            `yaml:"model"`
	AuthMode             string            `yaml:"auth_mode"`
	Timeout              time.Duration     `yaml:"timeout"`
	MaxOutputTokens      int               `yaml:"max_output_tokens"`
	Temperature          *float64          `yaml:"temperature,omitempty" json:"temperature,omitempty"`
	TopP                 *float64          `yaml:"top_p,omitempty" json:"top_p,omitempty"`
	TopK                 *int              `yaml:"top_k,omitempty" json:"top_k,omitempty"`
	MaxToolRounds        int               `yaml:"max_tool_rounds"`
	MaxToolCalls         int               `yaml:"max_tool_calls"`
	OutputStrategy       string            `yaml:"output_strategy"`
	OutputRepairAttempts int               `yaml:"output_repair_attempts"`
	Capabilities         Capabilities      `yaml:"capabilities,omitempty"`
	Reasoning            Reasoning         `yaml:"reasoning,omitempty"`
	Headers              map[string]string `yaml:"headers"`
	ExtraBody            map[string]any    `yaml:"extra_body"`
}

type Debug struct {
	Enabled          bool   `yaml:"enabled"`
	Address          string `yaml:"address"`
	AllowNonLoopback bool   `yaml:"allow_non_loopback"`
}

type Reasoning struct {
	Enabled        *bool  `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Effort         string `yaml:"effort,omitempty" json:"effort,omitempty"`
	BudgetTokens   int    `yaml:"budget_tokens,omitempty" json:"budget_tokens,omitempty"`
	IncludeInTrace bool   `yaml:"include_in_trace,omitempty" json:"include_in_trace"`
}

func (r Reasoning) Configured() bool {
	return r.Enabled != nil || r.Effort != "" || r.BudgetTokens != 0
}

func (r Reasoning) Validate(driver string, maxOutput int) error {
	if r.BudgetTokens < 0 || r.BudgetTokens >= maxOutput && r.BudgetTokens != 0 {
		return errors.New("reasoning budget_tokens must be positive and smaller than max_output_tokens")
	}
	switch r.Effort {
	case "", "none", "minimal", "low", "medium", "high", "xhigh":
	default:
		return errors.New("invalid reasoning effort")
	}
	if r.Effort != "" && r.BudgetTokens != 0 {
		return errors.New("choose reasoning effort or budget_tokens, not both")
	}
	if r.Enabled != nil && !*r.Enabled && (r.Effort != "" || r.BudgetTokens != 0 || r.IncludeInTrace) {
		return errors.New("disabled reasoning cannot set effort, budget, or include_in_trace")
	}
	if r.Enabled != nil && *r.Enabled && r.Effort == "none" {
		return errors.New("enabled reasoning conflicts with effort none")
	}
	if driver == "openai" && r.BudgetTokens != 0 {
		return errors.New("OpenAI reasoning uses effort, not budget_tokens")
	}
	if driver == "anthropic" {
		if r.Effort != "" {
			return errors.New("Anthropic reasoning currently uses budget_tokens, not effort")
		}
		if (r.Enabled != nil && *r.Enabled || r.BudgetTokens != 0) && r.BudgetTokens < 1024 {
			return errors.New("Anthropic enabled thinking requires budget_tokens >= 1024")
		}
	}
	return nil
}

// Capabilities are optional hints for endpoints without model metadata.
type Capabilities struct {
	NativeJSONSchema *bool `yaml:"native_json_schema,omitempty"`
	ToolCalling      *bool `yaml:"tool_calling,omitempty"`
	ForcedToolChoice *bool `yaml:"forced_tool_choice,omitempty"`
}

type Database struct {
	Enabled          bool          `yaml:"enabled"`
	URLEnv           string        `yaml:"url_env"`
	ConnectTimeout   time.Duration `yaml:"connect_timeout"`
	MigrationTimeout time.Duration `yaml:"migration_timeout"`
}

type Rerank struct {
	Enabled        bool          `yaml:"enabled"`
	Endpoint       string        `yaml:"endpoint"`
	APIKeyEnv      string        `yaml:"api_key_env"`
	APIKeyFile     string        `yaml:"api_key_file"`
	Model          string        `yaml:"model"`
	Timeout        time.Duration `yaml:"timeout"`
	CandidateLimit int           `yaml:"candidate_limit"`
	TopN           int           `yaml:"top_n"`
}

type SDE struct {
	Enabled        bool          `yaml:"enabled"`
	ManifestURL    string        `yaml:"manifest_url"`
	Tables         []string      `yaml:"tables"`
	PollInterval   time.Duration `yaml:"poll_interval"`
	RequestTimeout time.Duration `yaml:"request_timeout"`
	SyncTimeout    time.Duration `yaml:"sync_timeout"`
	MaxTableBytes  int64         `yaml:"max_table_bytes"`
	MaxRecords     int           `yaml:"max_records"`
}

// Embedding is independent of the chat/rerank providers. Endpoint is the full
// OpenAI-compatible embeddings URL; credentials are optional for trusted hosts.
type Embedding struct {
	Enabled        bool          `yaml:"enabled"`
	Endpoint       string        `yaml:"endpoint"`
	Model          string        `yaml:"model"`
	APIKeyEnv      string        `yaml:"api_key_env"`
	APIKeyFile     string        `yaml:"api_key_file"`
	Dimensions     int           `yaml:"dimensions"`
	SendDimensions bool          `yaml:"send_dimensions"`
	Timeout        time.Duration `yaml:"timeout"`
	BatchSize      int           `yaml:"batch_size"`
	MaxInputRunes  int           `yaml:"max_input_runes"`
	DocumentPrefix string        `yaml:"document_prefix"`
	QueryPrefix    string        `yaml:"query_prefix"`
	Preprocessing  string        `yaml:"preprocessing"`
	IndexTimeout   time.Duration `yaml:"index_timeout"`
	PollInterval   time.Duration `yaml:"poll_interval"`
	MaxBatches     int           `yaml:"max_batches"`
}

func (c Embedding) Validate() error {
	if c.Dimensions < 1 || c.Dimensions > 16000 || c.BatchSize < 1 || c.BatchSize > 128 ||
		c.MaxInputRunes < 256 || c.MaxInputRunes > 16000 || c.Timeout <= 0 || c.Timeout > time.Minute ||
		c.IndexTimeout <= 0 || c.IndexTimeout > 30*time.Minute ||
		c.PollInterval < time.Second || c.PollInterval > time.Hour || c.MaxBatches < 1 || c.MaxBatches > 1000 {
		return errors.New("invalid embedding dimensions, input, batch, or time budgets")
	}
	if (c.Preprocessing != "translation-v1" && c.Preprocessing != "translation-v2-compact") || len(c.DocumentPrefix) > 256 || len(c.QueryPrefix) > 256 ||
		strings.ContainsRune(c.DocumentPrefix+c.QueryPrefix, 0) {
		return errors.New("unsupported embedding preprocessing or prefixes")
	}
	if err := validateCredential(c.APIKeyEnv, c.APIKeyFile); err != nil {
		return err
	}
	if c.Enabled || c.Endpoint != "" {
		u, err := url.Parse(c.Endpoint)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" ||
			u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("embedding.endpoint must be a credential-free HTTP(S) URL")
		}
	}
	if c.Enabled && (strings.TrimSpace(c.Model) == "" || len(c.Model) > 256) {
		return errors.New("enabled embeddings require a bounded nonempty model")
	}
	return nil
}

func (c SDE) Options() sde.Options {
	return sde.Options{
		ManifestURL: c.ManifestURL, Tables: c.Tables, RequestTimeout: c.RequestTimeout,
		MaxTableBytes: c.MaxTableBytes, MaxRecords: c.MaxRecords,
	}
}

func (c SDE) Validate() error {
	if c.PollInterval < time.Minute || c.PollInterval > 24*time.Hour ||
		c.SyncTimeout <= 0 || c.SyncTimeout > 30*time.Minute {
		return errors.New("SDE polling must be 1m–24h and synchronization timeout must be 0–30m")
	}
	_, err := sde.NewClient(c.Options())
	return err
}

var scopePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
var envPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

func Defaults() Config {
	return Config{
		Server:     Server{Address: "127.0.0.1:8080", MaxBodyBytes: 65536},
		Glossaries: map[string]string{},
		Database:   Database{URLEnv: "EVE_TRAN_DATABASE_URL", ConnectTimeout: 10 * time.Second, MigrationTimeout: 2 * time.Minute},
		Rerank:     Rerank{Timeout: 5 * time.Second, CandidateLimit: 40, TopN: 20},
		Debug:      Debug{Address: "127.0.0.1:8081"},
		Retrieval:  termbase.Defaults(),
		Embedding: Embedding{
			Dimensions: 1536, Timeout: 10 * time.Second, BatchSize: 32, MaxInputRunes: 4096,
			Preprocessing: "translation-v2-compact", IndexTimeout: 15 * time.Minute,
			PollInterval: time.Minute, MaxBatches: 100,
		},
		SDE: SDE{
			ManifestURL: "https://sde.evetech.net/tranquility/latest/",
			Tables:      sde.DefaultTables(), PollInterval: time.Hour,
			RequestTimeout: 2 * time.Minute, SyncTimeout: 15 * time.Minute,
			MaxTableBytes: 512 << 20, MaxRecords: 500000,
		},
		LLM: LLM{
			Driver: "openai", AuthMode: "api_key", Timeout: 45 * time.Second,
			MaxOutputTokens: 4096, MaxToolRounds: 3, MaxToolCalls: 6,
			OutputStrategy: "auto",
		},
	}
}

func Load(path string) (Config, error) {
	cfg := Defaults()
	f, err := os.Open(path)
	if err != nil {
		return cfg, fmt.Errorf("open configuration: %w", err)
	}
	defer f.Close()
	decoder := yaml.NewDecoder(io.LimitReader(f, 1<<20))
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("decode configuration: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return cfg, errors.New("configuration must contain exactly one YAML document")
	}
	if value := os.Getenv("EVE_TRAN_LISTEN"); value != "" {
		cfg.Server.Address = value
	}
	if os.Getenv("EVE_TRAN_DATABASE_URL") != "" {
		cfg.Database.Enabled = true
		cfg.Database.URLEnv = "EVE_TRAN_DATABASE_URL"
	}
	for name, target := range map[string]*bool{
		"EVE_TRAN_DEBUG":                   &cfg.Debug.Enabled,
		"EVE_TRAN_DEBUG_ALLOW_NONLOOPBACK": &cfg.Debug.AllowNonLoopback,
	} {
		if value, present := os.LookupEnv(name); present {
			switch strings.ToLower(value) {
			case "1", "true":
				*target = true
			case "0", "false":
				*target = false
			default:
				return cfg, errors.New("debug environment switches must be 0/1 or false/true")
			}
		}
	}
	if value := os.Getenv("EVE_TRAN_DEBUG_LISTEN"); value != "" {
		cfg.Debug.Address = value
	}
	if cfg.Debug.Enabled {
		if token := os.Getenv("EVE_TRAN_DEBUG_API_KEY"); token != "" {
			if len(token) < 32 || len(token) > 512 || strings.ContainsAny(token, "\r\n") {
				return cfg, errors.New("debug API key must contain 32–512 single-line bytes")
			}
			hash := sha256.Sum256([]byte(token))
			digest := hex.EncodeToString(hash[:])
			found := false
			for _, key := range cfg.APIKeys {
				if strings.EqualFold(key.SHA256, digest) {
					found = true
				}
			}
			if !found {
				cfg.APIKeys = append(cfg.APIKeys, APIKey{ID: "debug-session", Scope: "shared", SHA256: digest})
			}
		}
	}
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	for scope, name := range cfg.Glossaries {
		if !filepath.IsAbs(name) {
			cfg.Glossaries[scope] = filepath.Join(filepath.Dir(path), name)
		}
	}
	for _, secretPath := range []*string{&cfg.LLM.APIKeyFile, &cfg.Rerank.APIKeyFile, &cfg.Embedding.APIKeyFile} {
		if *secretPath != "" && !filepath.IsAbs(*secretPath) {
			*secretPath = filepath.Join(filepath.Dir(path), *secretPath)
		}
	}
	return cfg, nil
}

func (c Config) Validate() error {
	if err := c.Retrieval.Validate(); err != nil {
		return err
	}
	if c.Retrieval.RerankAmbiguous && (!c.Rerank.Enabled || c.Retrieval.Mode != "dictionary") {
		return errors.New("retrieval.rerank_ambiguous requires dictionary mode and rerank.enabled")
	}
	if _, port, err := net.SplitHostPort(c.Server.Address); err != nil || port == "" {
		return errors.New("server.address must be host:port")
	}
	if c.Server.MaxBodyBytes < 1024 || c.Server.MaxBodyBytes > 1<<20 {
		return errors.New("server.max_body_bytes must be between 1024 and 1048576")
	}
	host, port, err := net.SplitHostPort(c.Debug.Address)
	if err != nil || port == "" {
		return errors.New("debug.address must be host:port")
	}
	if c.Debug.Enabled && !c.Debug.AllowNonLoopback {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return errors.New("debug listener must use a literal loopback address unless explicitly allowed")
		}
	}
	if c.Debug.Enabled && c.Debug.Address == c.Server.Address {
		return errors.New("debug and API listeners must have different addresses")
	}
	for scope, path := range c.Glossaries {
		if !scopePattern.MatchString(scope) || strings.TrimSpace(path) == "" {
			return errors.New("glossaries require valid scope names and nonempty paths")
		}
	}
	ids, hashes := map[string]bool{}, map[string]bool{}
	for _, key := range c.APIKeys {
		digest, err := hex.DecodeString(key.SHA256)
		if err != nil || len(digest) != sha256.Size {
			return fmt.Errorf("API key %q requires a SHA-256 hex digest", key.ID)
		}
		hash := strings.ToLower(key.SHA256)
		if key.ID == "" || ids[key.ID] || hashes[hash] {
			return errors.New("API key IDs and hashes must be nonempty and unique")
		}
		ids[key.ID], hashes[hash] = true, true
		if !scopePattern.MatchString(key.Scope) {
			return fmt.Errorf("API key %q has an invalid scope", key.ID)
		}
		if key.Scope != "shared" {
			if _, ok := c.Glossaries[key.Scope]; !ok {
				return fmt.Errorf("API key %q references an unconfigured glossary scope", key.ID)
			}
		}
	}
	if c.Database.URLEnv == "" || !envPattern.MatchString(c.Database.URLEnv) ||
		c.Database.ConnectTimeout <= 0 || c.Database.ConnectTimeout > time.Minute {
		return errors.New("database requires a valid url_env and connect_timeout between 0 and 1m")
	}
	if c.Database.MigrationTimeout <= 0 || c.Database.MigrationTimeout > 30*time.Minute {
		return errors.New("database.migration_timeout must be between 0 and 30m")
	}
	if err := c.Rerank.Validate(); err != nil {
		return err
	}
	if err := c.SDE.Validate(); err != nil {
		return err
	}
	if c.SDE.Enabled && !c.Database.Enabled {
		return errors.New("SDE synchronization requires the PostgreSQL database")
	}
	if err := c.Embedding.Validate(); err != nil {
		return err
	}
	if c.Embedding.Enabled && !c.Database.Enabled {
		return errors.New("embeddings require the PostgreSQL database")
	}
	return c.LLM.Validate()
}

func (c LLM) Validate() error {
	if err := c.validateSampling(); err != nil {
		return err
	}
	switch c.Driver {
	case "openai", "openrouter", "anthropic":
	default:
		return errors.New("llm.driver must be openai, openrouter, or anthropic")
	}
	switch c.OutputStrategy {
	case "", "auto", "native_json_schema", "terminal_tool", "prompt_json":
	default:
		return errors.New("llm.output_strategy must be auto, native_json_schema, terminal_tool, or prompt_json")
	}
	if err := c.Reasoning.Validate(c.Driver, c.MaxOutputTokens); err != nil {
		return err
	}
	if c.Reasoning.Configured() {
		for _, field := range []string{"reasoning", "reasoning_effort", "thinking", "include_reasoning"} {
			if _, exists := c.ExtraBody[field]; exists {
				return errors.New("first-class reasoning settings conflict with llm.extra_body reasoning fields")
			}
		}
	}
	if c.Timeout <= 0 || c.Timeout > 5*time.Minute {
		return errors.New("llm.timeout must be positive and at most 5m")
	}
	if c.MaxOutputTokens < 128 || c.MaxOutputTokens > 32768 ||
		c.MaxToolRounds < 0 || c.MaxToolRounds > 8 ||
		c.MaxToolCalls < 0 || c.MaxToolCalls > 32 ||
		c.OutputRepairAttempts < 0 || c.OutputRepairAttempts > 2 {
		return errors.New("invalid LLM token or tool budget")
	}
	if c.AuthMode != "api_key" && !(c.Driver == "anthropic" && c.AuthMode == "bearer") {
		return errors.New("llm.auth_mode must be api_key, or bearer for anthropic")
	}
	if c.BaseURL != "" {
		u, err := url.Parse(c.BaseURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") ||
			u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("llm.base_url must be an HTTP(S) base URL without credentials, query, or fragment")
		}
	}
	for key, value := range c.Headers {
		name := http.CanonicalHeaderKey(key)
		if name == "" || strings.ContainsAny(key, "\r\n :\t") || strings.ContainsAny(value, "\r\n") {
			return errors.New("invalid llm.headers entry")
		}
		switch name {
		case "Authorization", "X-Api-Key", "Host", "Content-Length", "Content-Type":
			return errors.New("llm.headers cannot override authentication or HTTP framing")
		}
	}
	// Extension fields cannot bypass the application's tools, schema, or budgets.
	for _, reserved := range []string{
		"model", "messages", "input", "system", "tools", "tool_choice", "stream",
		"response_format", "output_config", "max_tokens", "max_completion_tokens",
		"max_output_tokens", "models", "n",
	} {
		if _, ok := c.ExtraBody[reserved]; ok {
			return fmt.Errorf("llm.extra_body cannot override %s", reserved)
		}
	}
	if err := validateCredential(c.APIKeyEnv, c.APIKeyFile); err != nil {
		return err
	}
	if c.Enabled && (strings.TrimSpace(c.Model) == "" || (c.APIKeyEnv == "" && c.APIKeyFile == "")) {
		return errors.New("enabled LLM requires model and api_key_env or api_key_file")
	}
	return nil
}

func (c Rerank) Validate() error {
	if c.Timeout <= 0 || c.Timeout > time.Minute ||
		c.CandidateLimit < 1 || c.CandidateLimit > 128 ||
		c.TopN < 1 || c.TopN > c.CandidateLimit {
		return errors.New("rerank requires a bounded timeout and 1 <= top_n <= candidate_limit <= 128")
	}
	if err := validateCredential(c.APIKeyEnv, c.APIKeyFile); err != nil {
		return err
	}
	if c.Enabled {
		u, err := url.Parse(c.Endpoint)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") ||
			u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
			strings.TrimSpace(c.Model) == "" {
			return errors.New("enabled rerank requires model and a credential-free HTTP(S) endpoint URL")
		}
	}
	return nil
}

func validateCredential(env, file string) error {
	if env != "" && !envPattern.MatchString(env) {
		return errors.New("api_key_env must name an environment variable, not contain a token; alternatively use api_key_file")
	}
	if env != "" && file != "" {
		return errors.New("choose either api_key_env or api_key_file")
	}
	return nil
}

// Secret resolves credentials without embedding secret values in errors.
func Secret(env, file string, required bool) (string, error) {
	var value string
	if env != "" {
		value = os.Getenv(env)
	}
	if file != "" {
		f, err := os.Open(file)
		if err != nil {
			return "", errors.New("could not open configured credential file")
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, (64<<10)+1))
		if err != nil || len(data) > 64<<10 {
			return "", errors.New("could not read bounded credential file")
		}
		value = string(data)
	}
	value = strings.TrimSpace(value)
	if (required || env != "" || file != "") && value == "" {
		return "", errors.New("configured credential is empty")
	}
	if strings.ContainsAny(value, "\r\n") {
		return "", errors.New("configured credential must be a single line")
	}
	return value, nil
}
