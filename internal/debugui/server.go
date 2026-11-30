// Package debugui serves an opt-in, server-rendered local API workbench.
package debugui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	"eve-tran/api"
	"eve-tran/internal/debugtrace"
	appruntime "eve-tran/internal/runtime"
)

type handler struct {
	store *appruntime.Store
	api   http.Handler
	slots chan struct{}
}

type page struct {
	Text, Target, Instructions, Status, Result, Error string
	Events                                            []debugtrace.Event
	Dropped, HTTPStatus                               int
	DurationMS                                        int64
}

func New(store *appruntime.Store, api http.Handler) (http.Handler, error) {
	if !store.Current().Debug.Enabled {
		return nil, errors.New("debug interface is disabled")
	}
	return &handler{store: store, api: api, slots: make(chan struct{}, 2)}, nil
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store, max-age=0")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	if r.Method == "GET" && r.URL.Path == "/" {
		h.render(w, page{Target: "zh"})
		return
	}
	if r.URL.Path != "/run" && r.URL.Path != "/status" {
		http.NotFound(w, r)
		return
	}
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		http.Error(w, "POST required", 405)
		return
	}
	// Firefox can send Origin:null for same-origin form navigation under a
	// no-referrer policy. Accept that browser-attested same-origin case only;
	// opaque/sandboxed cross-site origins remain forbidden.
	if origin := r.Header.Get("Origin"); origin != "" &&
		!(origin == "null" && r.Header.Get("Sec-Fetch-Site") == "same-origin") {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Host, r.Host) {
			http.Error(w, "Cross-origin debug requests are forbidden", 403)
			return
		}
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		http.Error(w, "Cross-origin debug requests are forbidden", 403)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 96<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid or oversized form", 400)
		return
	}
	key := r.PostForm.Get("api_key")
	if header := r.Header.Get("Authorization"); header != "" {
		fields := strings.Fields(header)
		if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
			h.formError(w, r, key, "Invalid authorization. Use a client API key, not a provider key.", http.StatusUnauthorized)
			return
		}
		key = fields[1]
	}
	snapshot := h.store.Current()
	scope, ok := snapshot.Authenticate(key)
	if !ok {
		h.formError(w, r, key, "Client API key not recognized. Enter the original key, not its SHA-256 digest. Authentication uses SHA-256 without HMAC. If you changed config.yaml, reload or restart the debug service.", http.StatusUnauthorized)
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		h.formError(w, r, key, "Two debug requests are already running. Please try again shortly.", http.StatusTooManyRequests)
		return
	}
	ctx, trace := debugtrace.New(r.Context(), key)
	snapshot.TraceSecrets(ctx)
	state := page{Text: r.PostForm.Get("text"), Target: r.PostForm.Get("target_language"), Instructions: r.PostForm.Get("instructions")}
	start := time.Now()
	if r.URL.Path == "/run" {
		payload, err := json.Marshal(api.TranslationRequest{Text: state.Text, TargetLanguage: state.Target, Instructions: &state.Instructions})
		if err != nil {
			http.Error(w, "Invalid input", 400)
			return
		}
		request := httptest.NewRequest("POST", "/v1/translate", bytes.NewReader(payload)).WithContext(ctx)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+key)
		response := httptest.NewRecorder()
		h.api.ServeHTTP(response, request)
		state.HTTPStatus = response.Code
		var body any
		if json.Unmarshal(response.Body.Bytes(), &body) != nil {
			body = map[string]any{"error": "non-JSON API response"}
		}
		state.Result = trace.Format(body)
		debugtrace.Add(ctx, "api.response", map[string]any{"status": response.Code, "body": body})
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	state.Status = trace.Format(h.store.Current().DebugStatus(probe, scope))
	cancel()
	state.DurationMS = time.Since(start).Milliseconds()
	state.Events, state.Dropped = trace.Snapshot()
	state.Text, state.Target = trace.SafeString(state.Text), trace.SafeString(state.Target)
	state.Instructions = trace.SafeString(state.Instructions)
	if r.PostForm.Get("format") == "json" {
		w.Header().Set("Content-Type", "application/json")
		// All text passes through the collector's JSON-aware redaction first.
		var result any
		if state.Result != "" {
			result = json.RawMessage(state.Result)
		}
		data := map[string]any{"status": state.HTTPStatus, "duration_ms": state.DurationMS,
			"bootstrap": json.RawMessage(state.Status), "response": result, "events": state.Events, "dropped_events": state.Dropped}
		_ = json.NewEncoder(w).Encode(data)
		return
	}
	h.render(w, state)
}

func (h *handler) render(w http.ResponseWriter, p page) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = view.Execute(w, p)
}

func (h *handler) formError(w http.ResponseWriter, r *http.Request, key, message string, status int) {
	if r.PostForm.Get("format") == "json" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": status, "error": message})
		return
	}
	ctx, trace := debugtrace.New(r.Context(), key, r.PostForm.Get("api_key"), r.Header.Get("Authorization"))
	h.store.Current().TraceSecrets(ctx)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	h.render(w, page{
		Text: trace.SafeString(r.PostForm.Get("text")), Target: trace.SafeString(r.PostForm.Get("target_language")),
		Instructions: trace.SafeString(r.PostForm.Get("instructions")),
		Error:        message,
	})
}

var view = template.Must(template.New("debug").Funcs(template.FuncMap{"json": func(raw json.RawMessage) string { return string(raw) }}).Parse(pageHTML))

const pageHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>eve-tran · Debug workbench</title>
<style>
:root{color-scheme:dark;font-family:system-ui,sans-serif;background:#0b1019;color:#e6edf5}*{box-sizing:border-box}body{max-width:1440px;margin:auto;padding:32px}header{border-bottom:1px solid #29374b;margin-bottom:24px;padding-bottom:20px;display:flex;justify-content:space-between;align-items:center}h1{font-size:26px;letter-spacing:-.6px;margin:4px 0}h2{font-size:17px;margin-top:0}.eyebrow{font:12px monospace;letter-spacing:2px;color:#67d9c6}.badge{color:#8de4c2;background:#16352c;border:1px solid #2b5b48;padding:6px 10px;border-radius:20px;font-size:12px}.grid{display:grid;grid-template-columns:minmax(300px,400px) minmax(0,1fr);gap:24px}.card{background:#121b28;border:1px solid #29374b;border-radius:12px;padding:22px;margin-bottom:20px}label{display:block;font-size:13px;color:#b6c4d5;margin:16px 0 7px}input,textarea,select{width:100%;background:#0b121f;color:#e6edf5;border:1px solid #35465f;border-radius:6px;padding:10px;font:14px monospace}textarea{resize:vertical;min-height:190px}button{background:#72e1c5;color:#071b15;border:0;border-radius:6px;padding:11px 15px;font-weight:700;cursor:pointer;margin:16px 6px 0 0}.secondary{background:#293b53;color:#dce8f5}.muted{color:#9badc2;font-size:13px;line-height:1.6}.warning{color:#eac57b}pre{white-space:pre-wrap;overflow-wrap:anywhere;font:12px/1.65 ui-monospace,monospace;background:#0a1220;padding:14px;border-radius:6px;margin:12px 0 0;max-height:650px;overflow:auto}details{border:1px solid #2b3c54;border-radius:7px;margin-bottom:10px;background:#0e1725}summary{padding:12px;cursor:pointer;font:13px monospace;color:#b9d6ef}details pre{margin:0;border-top:1px solid #263750;border-radius:0}.metric{font:12px monospace;color:#8ebba9}a{color:#72e1c5}@media(max-width:820px){body{padding:16px}.grid{grid-template-columns:1fr}header{display:block}.badge{display:inline-block;margin-top:12px}}
</style></head><body>
<header><div><div class="eyebrow">EVE TRANSLATION / DEVELOPER TOOLS</div><h1>Debug workbench</h1><div class="muted">The actual API pipeline. One request. A bounded, private trace.</div></div><span class="badge">LOCAL · OPT-IN · NO TRACE STORAGE</span></header>
{{if .Error}}<details class="card warning" open role="alert"><summary>Request could not be completed · click to collapse</summary><p>{{.Error}}</p><p class="muted">Your source text and target language are preserved. Re-enter your client key to try again.</p></details>{{end}}
<div class="grid"><aside><section class="card"><h2>Run a translation</h2>
<form method="post" action="/run" autocomplete="off">
<label for="key">Client API key</label><input id="key" type="password" name="api_key" required autocomplete="off" placeholder="Enter your client API key">
<label for="target">Target language</label><input id="target" name="target_language" value="{{.Target}}" placeholder="zh, en, fr…" maxlength="35">
<label for="instructions">Translation guidance (optional)</label><textarea id="instructions" name="instructions" maxlength="2000" placeholder="Article for a public audience; use a moderately formal tone.">{{.Instructions}}</textarea>
<label for="text">Source text</label><textarea id="text" name="text" maxlength="16000" placeholder="Move the Raven to Jita.">{{.Text}}</textarea>
<button type="submit">Translate &amp; trace</button><button class="secondary" formaction="/status">Refresh status</button>
<label for="format">Output</label><select id="format" name="format"><option value="html">Workbench</option><option value="json">Redacted JSON trace</option></select>
<p class="muted">Your key is never echoed or saved. Enter it again for each action. Translation, reasoning, and optional per-mention reranking may incur provider charges.</p>
</form></section><section class="card"><h2>Bootstrap</h2><p class="muted">Database migrations, glossary import, and dictionary construction run at startup. SDE synchronization follows config.yaml and makes no model calls.</p><p class="muted">Reasoning is shown only if returned by the provider and <code>llm.reasoning.include_in_trace</code> is enabled. Unexposed internal reasoning cannot be inspected.</p></section></aside>
<main><section class="card"><h2>API result</h2>{{if .Result}}<div class="metric {{if ge .HTTPStatus 400}}warning{{end}}">HTTP {{.HTTPStatus}} · {{.DurationMS}} ms</div><pre>{{.Result}}</pre>{{else}}<p class="muted">Submit a request to inspect its response. Refresh status to check initialization without making a model request.</p>{{end}}</section>
<section class="card"><h2>Bootstrap &amp; active configuration</h2>{{if .Status}}<pre>{{.Status}}</pre>{{else}}<p class="muted">Authenticate to inspect database readiness, active generations, indexing progress, output strategy, and reasoning settings.</p>{{end}}</section>
<section class="card"><h2>Request trace</h2><p class="muted">Only this caller’s authorized terminology is included. Prompts, results, tool arguments, and provider-returned reasoning may contain private source text. Traces are bounded, redacted, and discarded after the response—not application logs.</p>{{if .Dropped}}<p class="warning">{{.Dropped}} events omitted by the trace budget.</p>{{end}}
{{range .Events}}<details><summary>+{{.AtMS}} ms · {{.Kind}}</summary><pre>{{json .Data}}</pre></details>{{else}}<p class="muted">Dictionary mentions → grouped terminology → prompts → tools → provider usage → validation → final response.</p>{{end}}</section></main></div></body></html>`
