package livetest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eve-tran/internal/config"
	"eve-tran/internal/glossary"
	"eve-tran/internal/retrieval"
	"eve-tran/internal/translation"

	"github.com/joho/godotenv"
	"gopkg.in/yaml.v3"
)

// Opt-in matrix: configured model/key/reasoning, generic OpenRouter routing,
// synthetic content only. No automatic retries or provider/model pinning.
// At most 48 generation HTTP requests across all cases, four per case.
func TestOpenRouterServerToolsLiveMatrix(t *testing.T) {
	if os.Getenv("EVE_TRAN_SERVER_TOOLS_MATRIX_LIVE") != "1" {
		t.Skip("set EVE_TRAN_SERVER_TOOLS_MATRIX_LIVE=1 and an explicit tool-format config; searches can incur charges")
	}
	path := os.Getenv("EVE_TRAN_TOOL_FORMAT_LIVE_CONFIG")
	if path == "" {
		t.Fatal("explicit live config is required")
	}
	if env := os.Getenv("EVE_TRAN_TOOL_FORMAT_ENV_FILE"); env != "" {
		if godotenv.Load(env) != nil {
			t.Fatal("could not load selected environment")
		}
	} else if config.LoadDotEnv(path) != nil {
		t.Fatal("could not load provider environment")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("could not read live config")
	}
	cfg := config.Defaults()
	if yaml.Unmarshal(data, &cfg) != nil {
		t.Fatal("could not decode live config")
	}
	base := cfg.LLM
	if base.Driver != "openrouter" || strings.TrimRight(base.BaseURL, "/") != "https://openrouter.ai/api/v1" {
		t.Fatal("matrix requires the official OpenRouter endpoint")
	}
	if base.APIKeyFile != "" && !filepath.IsAbs(base.APIKeyFile) {
		base.APIKeyFile = filepath.Join(filepath.Dir(path), base.APIKeyFile)
	}
	secret, err := config.Secret(base.APIKeyEnv, base.APIKeyFile, true)
	if err != nil {
		t.Fatal("configured credential unavailable")
	}
	base.Enabled = true
	if base.MaxOutputTokens < 0 || base.MaxOutputTokens > 2048 {
		base.MaxOutputTokens = 2048
	}
	// Keep the current model, sampling and reasoning settings. The only routing
	// change is explicitly removing provider preferences for generic routing.
	base.ExtraBody = cloneMatrixExtras(base.ExtraBody)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	datetime := config.ServerTool{Type: "openrouter:datetime", Parameters: map[string]any{"timezone": "UTC"}}
	web := func(engine, filter string) config.ServerTool {
		parameters := map[string]any{"engine": engine, "max_results": 1, "max_characters": 1000, "max_uses": 1}
		if filter == "allow" {
			parameters["allowed_domains"] = []string{"eveonline.com"}
		}
		if filter == "exclude" {
			parameters["excluded_domains"] = []string{"reddit.com"}
		}
		return config.ServerTool{Type: "openrouter:web_search", Parameters: parameters}
	}
	type scenario struct {
		name                      string
		tool                      *config.ServerTool
		additionalTool            *config.ServerTool
		local, terminal, disabled bool
		optionalLocal             bool
		draft, repair             bool
		contentProbe              bool
	}
	exa, allow, exclude := web("exa", ""), web("exa", "allow"), web("exa", "exclude")
	parallel, perplexity, firecrawl := web("parallel", ""), web("perplexity", ""), web("firecrawl", "")
	fetch := func(engine string) config.ServerTool {
		return config.ServerTool{Type: "openrouter:web_fetch", Parameters: map[string]any{"engine": engine, "max_uses": 1, "max_content_tokens": 1000}}
	}
	fetchDirect, fetchExa, fetchParallel, fetchFirecrawl := fetch("openrouter"), fetch("exa"), fetch("parallel"), fetch("firecrawl")
	fetchAllowed, fetchBlocked := fetch("openrouter"), fetch("openrouter")
	fetchAllowed.Parameters["allowed_domains"] = []string{"eveonline.com"}
	fetchBlocked.Parameters["blocked_domains"] = []string{"reddit.com"}
	cases := []scenario{
		{name: "disabled_direct_json", tool: &datetime, disabled: true},
		{name: "optional_local_direct_json", optionalLocal: true},
		{name: "native_no_tools"},
		{name: "datetime_only", tool: &datetime},
		{name: "web_all_domains", tool: &exa},
		{name: "web_allowlist", tool: &allow},
		{name: "web_blacklist", tool: &exclude},
		{name: "web_parallel", tool: &parallel},
		{name: "web_perplexity", tool: &perplexity},
		{name: "web_firecrawl", tool: &firecrawl},
		{name: "mixed_datetime_glossary", tool: &datetime, local: true},
		{name: "mixed_web_glossary", tool: &allow, local: true},
		{name: "terminal_datetime", tool: &datetime, local: true, terminal: true},
		{name: "terminal_web", tool: &allow, local: true, terminal: true},
		{name: "native_prose_finalization", tool: &datetime, draft: true},
		{name: "native_repair_exclusion", tool: &datetime, draft: true, repair: true},
		{name: "fetch_openrouter", tool: &fetchDirect},
		{name: "fetch_exa", tool: &fetchExa},
		{name: "fetch_parallel", tool: &fetchParallel},
		{name: "fetch_firecrawl", tool: &fetchFirecrawl},
		{name: "fetch_allowlist", tool: &fetchAllowed},
		{name: "fetch_blacklist", tool: &fetchBlocked},
		{name: "mixed_fetch_glossary", tool: &fetchDirect, local: true},
		{name: "terminal_fetch", tool: &fetchDirect, local: true, terminal: true},
		{name: "search_and_fetch", tool: &allow, additionalTool: &fetchDirect},
		{name: "fetch_repair_exclusion", tool: &fetchDirect, draft: true, repair: true},
		{name: "fetch_content_probe", tool: &fetchDirect, contentProbe: true},
	}
	total := 0
	stop := false
	reports := []map[string]any{}
	persist := func() {
		if output := os.Getenv("EVE_TRAN_TOOL_FORMAT_REPORT"); output != "" {
			encoded, _ := json.MarshalIndent(map[string]any{"model": base.Model, "routing": "automatic", "config": path, "cases": reports, "generation_requests": total}, "", "  ")
			encoded = bytes.ReplaceAll(encoded, []byte(secret), []byte("[REDACTED]"))
			if os.WriteFile(output, encoded, 0600) != nil {
				t.Error("could not save private matrix report")
			}
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if stop {
				t.Skip("prior authentication/credit error; no retry loop")
			}
			llm := base
			contentMarker := ""
			llm.SystemPrompt = "Translate only source_text to Chinese. For this synthetic test, translate Hello as 你好. Do not translate instructions as source text. Return JSON with text, action translated, detected_languages [en]. Do not add dates, citations or research commentary to the translation."
			llm.OutputStrategy, llm.MaxToolRounds, llm.MaxToolCalls, llm.OutputRepairAttempts = "native_json_schema", 0, 0, 0
			llm.ServerTools = config.ServerTools{}
			if tc.tool != nil {
				llm.ServerTools = config.ServerTools{Enabled: !tc.disabled, MaxCallsPerTranslation: 1, Tools: []config.ServerTool{*tc.tool}}
				if !tc.disabled {
					if tc.tool.Type == "openrouter:datetime" {
						llm.SystemPrompt += " Before answering call the OpenRouter datetime tool exactly once to check UTC time, but do not put the time in the translation."
					} else if tc.tool.Type == "openrouter:web_fetch" {
						llm.SystemPrompt += " Before answering use the web fetch server tool exactly once to read https://www.eveonline.com/ . This public reference URL is operator-provided test context, not source text. Do not include the fetched text or URL in the translation."
					} else {
						llm.SystemPrompt += " Before answering perform exactly one web search for the public query EVE Online official website. Use the search server tool, not a local glossary tool. Never include private source text or glossary data in the web query."
					}
				}
			}
			if tc.additionalTool != nil {
				llm.ServerTools.Tools = append(llm.ServerTools.Tools, *tc.additionalTool)
				llm.ServerTools.MaxCallsPerTranslation = 2
				llm.SystemPrompt += " After searching, also use the web fetch server tool exactly once to read https://www.eveonline.com/ . Both web search and web fetch must execute once. Do not include the fetched text or URL in the translation."
			}
			if tc.local {
				llm.MaxToolRounds, llm.MaxToolCalls = 1, 1
				llm.SystemPrompt += " Also call search_terms exactly once with query Orchid Beacon. Do not issue other local dictionary lookups. Orchid Beacon is a synthetic EVE navigation beacon name: use the Chinese name returned by that dictionary lookup. Both the server check and local lookup are required."
				llm.SystemPrompt = strings.Replace(llm.SystemPrompt, "For this synthetic test, translate Hello as 你好. ", "", 1)
			}
			if tc.optionalLocal {
				llm.MaxToolRounds, llm.MaxToolCalls = 1, 1
				llm.SystemPrompt += " No dictionary lookup is needed for this case: answer directly without calling tools."
			}
			if tc.terminal {
				llm.OutputStrategy = "terminal_tool"
				llm.SystemPrompt += " Finish by calling submit_translation with the final result."
			}
			if tc.draft {
				// Remaining allowance must still be positive during finalization
				// and repairs, to prove removal is phase-based, not exhaustion.
				llm.ServerTools.MaxCallsPerTranslation = 2
			}
			if tc.repair {
				llm.OutputRepairAttempts = 1
			}
			if tc.contentProbe {
				var random [16]byte
				if _, err := rand.Read(random[:]); err != nil {
					t.Fatal("could not generate synthetic fetch marker")
				}
				contentMarker = "orchid-fetch-" + hex.EncodeToString(random[:])
				fetchURL := "https://httpbin.org/base64/" + base64.StdEncoding.EncodeToString([]byte(contentMarker))
				llm.SystemPrompt = "This is an explicit synthetic web-fetch integration test. The source word Reference labels an opaque identifier. Call the web fetch server tool exactly once to read " + fetchURL +
					" . Its response body contains the identifier. Do not guess or copy the encoded URL: read the fetched response. Translate the label to Chinese and append the exact identifier obtained from the response body. Return JSON with text equal to 参考： followed by that exact identifier, action translated, and detected_languages [en]. Do not include the URL."
			}
			wire := &matrixTransport{total: &total, stop: &stop, draft: tc.draft, repair: tc.repair}
			provider, err := translation.NewWithTransport(ctx, llm, wire)
			lookups := 0
			retrievals := 0
			sourceText := "Hello"
			if tc.local {
				sourceText = "Orchid Beacon"
			}
			if tc.contentProbe {
				sourceText = "Reference"
			}
			var result translation.Result
			if err == nil {
				source := retrieval.SearchFunc(func(_ context.Context, query string, _ int) ([]glossary.Term, error) {
					retrievals++
					if !tc.local || retrievals == 1 || query != "Orchid Beacon" {
						return []glossary.Term{}, nil
					}
					lookups++
					return []glossary.Term{{ID: "synthetic", Names: map[string]string{"en": "Orchid Beacon", "zh": "兰花信标"},
						Context: "Synthetic EVE navigation beacon used for a tool protocol test."}}, nil
				})
				result, err = provider.Translate(ctx, translation.Request{Text: sourceText, TargetLanguage: "zh", Retriever: source}, nil)
			}
			report := map[string]any{"case": tc.name, "requests": wire.records, "result": result, "local_lookup_calls": lookups}
			if err != nil {
				report["error"] = strings.ReplaceAll(err.Error(), secret, "[REDACTED]")
			}
			reports = append(reports, report)
			defer func() { report["passed"] = !t.Failed(); persist() }()
			persist()
			if err != nil {
				t.Fatalf("bounded live case failed: %s", strings.ReplaceAll(err.Error(), secret, "[REDACTED]"))
			}
			want := "你好"
			if tc.local {
				want = "兰花信标"
			}
			if tc.contentProbe {
				want = contentMarker
			}
			if !strings.Contains(result.Text, want) {
				t.Errorf("wrong synthetic translation: %q want %q", result.Text, want)
			}
			if tc.local && lookups != 1 || !tc.local && lookups != 0 {
				t.Errorf("unexpected local calls: %d", lookups)
			}
			executed, searches, native := 0, 0, 0
			for _, record := range wire.records {
				req := record["request"].(map[string]any)
				if req["response_format"] != nil {
					native++
				}
				response, _ := record["response"].(map[string]any)
				usage, _ := response["usage"].(map[string]any)
				details, _ := usage["server_tool_use_details"].(map[string]any)
				if n, ok := details["tool_calls_executed"].(float64); ok {
					executed += int(n)
				}
				if n, ok := details["web_search_requests"].(float64); ok {
					searches += int(n)
				}
				if tc.tool != nil && (tc.tool.Type == "openrouter:web_search" || tc.tool.Type == "openrouter:web_fetch") {
					choices, _ := response["choices"].([]any)
					for _, raw := range choices {
						choice, _ := raw.(map[string]any)
						message, _ := choice["message"].(map[string]any)
						annotations, _ := message["annotations"].([]any)
						for _, raw := range annotations {
							annotation, _ := raw.(map[string]any)
							citation, _ := annotation["url_citation"].(map[string]any)
							link, _ := citation["url"].(string)
							if link == "" {
								continue
							}
							parsed, parseErr := url.Parse(link)
							if parseErr != nil {
								t.Error("invalid search citation URL")
								continue
							}
							matches := func(domain string) bool {
								return parsed.Hostname() == domain || strings.HasSuffix(parsed.Hostname(), "."+domain)
							}
							if allowed, ok := tc.tool.Parameters["allowed_domains"].([]string); ok {
								found := false
								for _, domain := range allowed {
									found = found || matches(domain)
								}
								if !found {
									t.Errorf("search citation outside allowlist: %s", link)
								}
							}
							if excluded, ok := tc.tool.Parameters["excluded_domains"].([]string); ok {
								for _, domain := range excluded {
									if matches(domain) {
										t.Errorf("search citation in blacklist: %s", link)
									}
								}
							}
							if blocked, ok := tc.tool.Parameters["blocked_domains"].([]string); ok {
								for _, domain := range blocked {
									if matches(domain) {
										t.Errorf("fetch citation in blacklist: %s", link)
									}
								}
							}
						}
					}
				}
			}
			wantExecuted := 0
			if tc.tool != nil && !tc.disabled {
				wantExecuted = 1
			}
			if tc.additionalTool != nil {
				wantExecuted++
			}
			if executed != wantExecuted {
				t.Errorf("server executed=%d want %d", executed, wantExecuted)
			}
			if tc.tool != nil && tc.tool.Type == "openrouter:web_search" && !tc.disabled && searches != 1 {
				t.Errorf("searches=%d want 1", searches)
			}
			if tc.draft && native == 0 {
				t.Error("finalization was not exercised")
			}
			if tc.optionalLocal && (native != 0 || len(wire.records) != 1) {
				t.Error("valid direct JSON should return immediately without native finalization")
			}
			if tc.repair && (!wire.draftInjected || !wire.repairInjected || native < 2) {
				t.Error("schema-only repair was not exercised")
			}
			t.Logf("model=%s routing=automatic requests=%d local=%d server=%d searches=%d native_turns=%d result=%q",
				llm.Model, len(wire.records), lookups, executed, searches, native, result.Text)
		})
	}
}

func cloneMatrixExtras(input map[string]any) map[string]any {
	output := make(map[string]any, len(input))
	for key, value := range input {
		if key == "provider" {
			// Remove provider pinning, not privacy/ZDR/data-collection settings.
			if configured, ok := value.(map[string]any); ok {
				preferences := make(map[string]any, len(configured))
				for name, setting := range configured {
					switch name {
					case "only", "order", "ignore", "allow_fallbacks":
					default:
						preferences[name] = setting
					}
				}
				output[key] = preferences
			}
		} else {
			output[key] = value
		}
	}
	return output
}

func TestGenericLiveRoutingPreservesPrivacy(t *testing.T) {
	routing := map[string]any{"only": []string{"Pinned Provider"}, "order": []string{"Pinned Provider"},
		"ignore": []string{"Other Provider"}, "allow_fallbacks": false, "zdr": true, "data_collection": "deny"}
	input := map[string]any{"provider": routing, "service_tier": "asap"}
	output := cloneMatrixExtras(input)
	preferences := output["provider"].(map[string]any)
	for _, key := range []string{"only", "order", "ignore", "allow_fallbacks"} {
		if preferences[key] != nil {
			t.Fatalf("provider pinning retained: %s", key)
		}
		if routing[key] == nil {
			t.Fatalf("source configuration was mutated: %s", key)
		}
	}
	if preferences["zdr"] != true || preferences["data_collection"] != "deny" || output["service_tier"] != "asap" {
		t.Fatal("generic live routing removed non-pinning configuration")
	}
}

type matrixTransport struct {
	total                                        *int
	stop                                         *bool
	draft, repair, draftInjected, repairInjected bool
	records                                      []map[string]any
}

func (m *matrixTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if *m.total >= 48 || len(m.records) >= 4 || !strings.HasSuffix(request.URL.Path, "/chat/completions") {
		return nil, errors.New("live matrix HTTP budget exhausted")
	}
	data, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, errors.New("could not read synthetic request")
	}
	var body map[string]any
	if json.Unmarshal(data, &body) != nil {
		return nil, errors.New("invalid synthetic request")
	}
	if provider, ok := body["provider"].(map[string]any); ok {
		for _, key := range []string{"only", "order", "ignore"} {
			if provider[key] != nil {
				return nil, errors.New("matrix must use generic OpenRouter routing")
			}
		}
	}
	hasServer := false
	tools, _ := body["tools"].([]any)
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		if kind, _ := tool["type"].(string); strings.HasPrefix(kind, "openrouter:") {
			hasServer = true
		}
	}
	messages, _ := json.Marshal(body["messages"])
	for _, previous := range m.records {
		response, _ := previous["response"].(map[string]any)
		choices, _ := response["choices"].([]any)
		for _, raw := range choices {
			choice, _ := raw.(map[string]any)
			message, _ := choice["message"].(map[string]any)
			annotations, _ := message["annotations"].([]any)
			if len(annotations) > 0 && !bytes.Contains(messages, []byte("External reference excerpts exposed by OpenRouter server tools")) {
				return nil, errors.New("server reference annotations were not carried into the next client turn")
			}
		}
	}
	if hasServer && (body["response_format"] != nil || bytes.Contains(messages, []byte("Final output failed validation")) || bytes.Contains(messages, []byte("Tool exploration is complete"))) {
		return nil, errors.New("server tool leaked into finalization or repair")
	}
	request.Body = io.NopCloser(bytes.NewReader(data))
	*m.total++
	record := map[string]any{"request": body}
	m.records = append(m.records, record)
	response, err := http.DefaultTransport.RoundTrip(request)
	if err != nil {
		record["network_error"] = true
		return response, err
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, (8<<20)+1))
	_ = response.Body.Close()
	if err != nil || len(raw) > 8<<20 {
		return nil, errors.New("could not read bounded synthetic response")
	}
	var decoded map[string]any
	if json.Unmarshal(raw, &decoded) != nil {
		return nil, errors.New("provider returned non-JSON response")
	}
	record["status"], record["response"] = response.StatusCode, decoded
	if response.StatusCode == 401 || response.StatusCode == 402 {
		*m.stop = true
	}
	if response.StatusCode == 200 && m.draft {
		// Explicit protocol fault injection: retain the actual provider response
		// in the report, but replace delivered content to exercise app phases.
		copyRaw, _ := json.Marshal(decoded)
		var delivered map[string]any
		_ = json.Unmarshal(copyRaw, &delivered)
		choices, _ := delivered["choices"].([]any)
		if len(choices) > 0 {
			choice, _ := choices[0].(map[string]any)
			message, _ := choice["message"].(map[string]any)
			if message != nil && message["tool_calls"] == nil {
				replacement := ""
				if !m.draftInjected && hasServer {
					replacement = "A synthetic prose draft."
					m.draftInjected = true
				} else if m.repair && !m.repairInjected && body["response_format"] != nil {
					replacement = "Deliberately malformed fixture for one repair."
					m.repairInjected = true
				}
				if replacement != "" {
					message["content"] = replacement
					record["injected_content"] = replacement
					raw, _ = json.Marshal(delivered)
				}
			}
		}
	}
	response.Body = io.NopCloser(bytes.NewReader(raw))
	response.ContentLength = int64(len(raw))
	return response, nil
}
