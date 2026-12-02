package debugui

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"eve-tran/internal/config"
	"eve-tran/internal/httpapi"
	appruntime "eve-tran/internal/runtime"
	"eve-tran/internal/translation"

	"gopkg.in/yaml.v3"
)

const clientKey = "tk-12345678"
const providerKey = "private-provider-token-never-display"

func workbench(t *testing.T, includeReasoning bool) (http.Handler, http.Handler, *atomic.Int32) {
	t.Helper()
	t.Setenv("DEBUG_PROVIDER_FIXTURE_KEY", providerKey)
	calls := &atomic.Int32{}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body struct {
			Messages []struct {
				Role string `json:"role"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		message := map[string]any{"role": "assistant", "content": `{"text":"乌鸦级","action":"translated","detected_languages":["en"]}`,
			"reasoning_content": "provider-returned-summary-not-internal-state"}
		finish := "stop"
		if body.Messages[len(body.Messages)-1].Role != "tool" {
			message["content"] = ""
			message["tool_calls"] = []any{map[string]any{"id": "lookup", "type": "function", "function": map[string]any{
				"name": "search_terms", "arguments": `{"query":"Raven AliceOnly BobOnly ` + providerKey + `"}`}}}
			finish = "tool_calls"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "fixture", "object": "chat.completion", "model": "fixture",
			"choices": []any{map[string]any{"index": 0, "finish_reason": finish, "message": message}},
			"usage": map[string]any{"prompt_tokens": 50, "completion_tokens": 20, "total_tokens": 70, "cost": 0.0001,
				"completion_tokens_details": map[string]any{"reasoning_tokens": 7}}})
	}))
	t.Cleanup(provider.Close)
	dir := t.TempDir()
	cfg := config.Defaults()
	cfg.Debug.Enabled = true
	cfg.Glossaries = map[string]string{}
	for scope, data := range map[string]string{
		"shared": "id,en,zh,context\nraven,Raven,乌鸦级,Caldari battleship\n",
		"alice":  "id,en,zh,context\nalice,AliceOnly,爱丽丝,Alice private context <script>alert(1)</script>\n",
		"bob":    "id,en,zh,context\nbob,BobOnly,鲍勃,bob-secret-context-not-visible\n",
	} {
		path := filepath.Join(dir, scope+".csv")
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		cfg.Glossaries[scope] = path
	}
	digest := sha256.Sum256([]byte(clientKey))
	cfg.APIKeys = []config.APIKey{{ID: "alice", Scopes: []string{"shared", "alice"}, SHA256: hex.EncodeToString(digest[:])}}
	cfg.LLM.Enabled, cfg.LLM.Driver, cfg.LLM.Model, cfg.LLM.BaseURL, cfg.LLM.APIKeyEnv = true, "openai", "fixture", provider.URL, "DEBUG_PROVIDER_FIXTURE_KEY"
	cfg.LLM.SystemPrompt = "Translate EVE text using the supplied terminology."
	enabled := true
	cfg.LLM.Reasoning = config.Reasoning{Enabled: &enabled, Effort: "low", IncludeInTrace: includeReasoning}
	data, _ := yaml.Marshal(cfg)
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	store, err := appruntime.New(context.Background(), path, translation.New)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	api, err := httpapi.New(store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ui, err := New(store, api)
	if err != nil {
		t.Fatal(err)
	}
	return ui, api, calls
}

func form(handler http.Handler, path, key, format string) *httptest.ResponseRecorder {
	body := url.Values{"api_key": {key}, "text": {"Raven"}, "target_language": {"zh"}, "format": {format}}
	req := httptest.NewRequest("POST", path, strings.NewReader(body.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func TestWorkbenchForwardsAndPreservesTranslationGuidance(t *testing.T) {
	ui, _, calls := workbench(t, false)
	values := url.Values{
		"api_key": {clientKey}, "text": {"Raven"}, "target_language": {"zh"},
		"instructions": {"Formal alliance article for a public audience."}, "format": {"json"},
	}
	request := httptest.NewRequest("POST", "/run", strings.NewReader(values.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	ui.ServeHTTP(response, request)
	if response.Code != 200 || calls.Load() == 0 ||
		!strings.Contains(response.Body.String(), "Formal alliance article for a public audience.") ||
		!strings.Contains(response.Body.String(), "Caller-supplied translation guidance") {
		t.Fatal("workbench guidance did not reach the actual prompt trace")
	}
	values.Set("api_key", "invalid-client-key")
	values.Set("format", "html")
	request = httptest.NewRequest("POST", "/run", strings.NewReader(values.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response = httptest.NewRecorder()
	ui.ServeHTTP(response, request)
	if response.Code != 401 || !strings.Contains(response.Body.String(), "Formal alliance article for a public audience.") {
		t.Fatal("authentication error lost caller guidance")
	}
}

func TestWorkbenchAuthScopeRedactionAndEscaping(t *testing.T) {
	ui, _, calls := workbench(t, false)
	get := httptest.NewRecorder()
	ui.ServeHTTP(get, httptest.NewRequest("GET", "/", nil))
	if get.Code != 200 || !strings.Contains(get.Body.String(), "Debug workbench") || calls.Load() != 0 {
		t.Fatal("landing page made a provider request")
	}
	if response := form(ui, "/run", "invalid-key", "html"); response.Code != 401 || calls.Load() != 0 {
		t.Fatal("unauthenticated debug call reached model")
	}
	status := form(ui, "/status", clientKey, "html")
	if status.Code != 200 || calls.Load() != 0 {
		t.Fatal("status check made a model request")
	}
	result := form(ui, "/run", clientKey, "html")
	text := result.Body.String()
	if result.Code != 200 || calls.Load() != 2 || !strings.Contains(text, "乌鸦级") || !strings.Contains(text, "llm.request") ||
		!strings.Contains(text, "tool.call") || !strings.Contains(text, "provider.http") || !strings.Contains(text, "Alice private context") {
		t.Fatalf("incomplete end-to-end trace: HTTP %d calls=%d", result.Code, calls.Load())
	}
	for _, secret := range []string{clientKey, providerKey, "bob-secret-context-not-visible", "provider-returned-summary-not-internal-state", "<script>alert(1)</script>"} {
		if strings.Contains(text, secret) {
			t.Fatalf("trace leaked protected content: %s", strings.Split(secret, "-")[0])
		}
	}
	if (!strings.Contains(text, "&lt;script&gt;") && !strings.Contains(text, `\u003cscript\u003e`)) || !strings.Contains(text, "REDACTED") {
		t.Fatal("escaping or secret redaction missing")
	}
	if result.Header().Get("Cache-Control") != "no-store, max-age=0" || result.Header().Get("Content-Security-Policy") == "" {
		t.Fatal("private response security headers missing")
	}
}

func TestAuthErrorsPreserveFormWithoutEchoingKeys(t *testing.T) {
	ui, _, calls := workbench(t, false)
	for _, authorization := range []string{"", "Basic invalid-header-secret"} {
		values := url.Values{"api_key": {"wrong-client-secret"}, "text": {"<script>alert(1)</script> wrong-client-secret"}, "target_language": {"fr"}}
		req := httptest.NewRequest("POST", "/run", strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Authorization", authorization)
		result := httptest.NewRecorder()
		ui.ServeHTTP(result, req)
		body := result.Body.String()
		if result.Code != 401 || !strings.Contains(body, `role="alert"`) ||
			!strings.Contains(body, "Debug workbench") || !strings.Contains(body, `value="fr"`) ||
			!strings.Contains(body, "&lt;script&gt;") || strings.Contains(body, "<script>") ||
			strings.Contains(body, "wrong-client-secret") || strings.Contains(body, "invalid-header-secret") ||
			strings.Contains(body, "Alice private context") || calls.Load() != 0 {
			t.Fatal("authentication failure lost form, leaked secrets, or invoked provider")
		}
	}
	response := form(ui, "/status", "wrong-client-secret", "json")
	if response.Code != 401 || !json.Valid(response.Body.Bytes()) || !strings.Contains(response.Body.String(), `"error"`) {
		t.Fatal("JSON clients must receive a structured authentication failure")
	}
}

func TestConfiguredShortKeyUsesPlainSHA256(t *testing.T) {
	digest := sha256.Sum256([]byte(clientKey))
	if hex.EncodeToString(digest[:]) != "258f949afda494dbb15c97bb94eea19cd8bba30d714c368eb7d9774226c87b11" {
		t.Fatal("test key digest mismatch")
	}
	ui, api, calls := workbench(t, false)
	if response := form(ui, "/status", clientKey, "html"); response.Code != 200 || calls.Load() != 0 {
		t.Fatal("explicitly configured short key rejected by workbench")
	}
	request := httptest.NewRequest("POST", "/v1/translate", strings.NewReader(`{"text":"Raven","target_language":"zh"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+clientKey)
	response := httptest.NewRecorder()
	api.ServeHTTP(response, request)
	if response.Code != 200 {
		t.Fatal("explicitly configured short key rejected by normal API")
	}
}

func TestJSONExportReasoningOptInAndNormalAPIIsolation(t *testing.T) {
	ui, api, _ := workbench(t, true)
	response := form(ui, "/run", clientKey, "json")
	if !json.Valid(response.Body.Bytes()) || !strings.Contains(response.Header().Get("Content-Type"), "application/json") ||
		!strings.Contains(response.Body.String(), "provider-returned-summary-not-internal-state") ||
		strings.Contains(response.Body.String(), providerKey) {
		t.Fatal("reasoning opt-in/export redaction failed")
	}
	req := httptest.NewRequest("POST", "/v1/translate", strings.NewReader(`{"text":"Raven","target_language":"zh"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+clientKey)
	req.Header.Set("X-Debug-Trace", "1") // Public callers cannot forge internal context.
	normal := httptest.NewRecorder()
	api.ServeHTTP(normal, req)
	if normal.Code != 200 || strings.Contains(normal.Body.String(), "events") || strings.Contains(normal.Body.String(), "provider-returned-summary") {
		t.Fatal("normal API exposed debug diagnostics")
	}
}

func TestWorkbenchRejectsCrossOriginAndOversizedForms(t *testing.T) {
	ui, _, calls := workbench(t, false)
	request := httptest.NewRequest("POST", "/run", strings.NewReader(url.Values{"api_key": {clientKey}}.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", "https://evil.example")
	result := httptest.NewRecorder()
	ui.ServeHTTP(result, request)
	if result.Code != 403 || calls.Load() != 0 {
		t.Fatal("cross-origin request accepted")
	}
	sameOrigin := httptest.NewRequest("POST", "/status", strings.NewReader(url.Values{"api_key": {clientKey}}.Encode()))
	sameOrigin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	sameOrigin.Header.Set("Origin", "null")
	sameOrigin.Header.Set("Sec-Fetch-Site", "same-origin")
	result = httptest.NewRecorder()
	ui.ServeHTTP(result, sameOrigin)
	if result.Code != 200 || calls.Load() != 0 {
		t.Fatal("Firefox same-origin no-referrer form was rejected")
	}
	crossOrigin := httptest.NewRequest("POST", "/status", strings.NewReader(url.Values{"api_key": {clientKey}}.Encode()))
	crossOrigin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	crossOrigin.Header.Set("Origin", "null")
	crossOrigin.Header.Set("Sec-Fetch-Site", "cross-site")
	result = httptest.NewRecorder()
	ui.ServeHTTP(result, crossOrigin)
	if result.Code != 403 {
		t.Fatal("opaque cross-site origin was accepted")
	}
	oversized := httptest.NewRequest("POST", "/run", strings.NewReader(strings.Repeat("x", 100<<10)))
	oversized.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	result = httptest.NewRecorder()
	ui.ServeHTTP(result, oversized)
	if result.Code != 400 || calls.Load() != 0 {
		t.Fatal("oversized form reached provider")
	}
}
