// Package failurelog collects bounded request-local metadata for failed requests.
// Nothing is emitted on success. Known credentials are redacted at presentation.
package failurelog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

type Options struct {
	ProviderErrorBody bool `yaml:"provider_error_body" json:"provider_error_body"`
	ModelOutput       bool `yaml:"model_output" json:"model_output"`
	Prompts           bool `yaml:"prompts" json:"prompts"`
	MaxFieldBytes     int  `yaml:"max_field_bytes" json:"max_field_bytes"`
}

func Defaults() Options {
	return Options{ProviderErrorBody: true, ModelOutput: true, MaxFieldBytes: 16384}
}

func (o Options) Validate() error {
	if o.MaxFieldBytes < 256 || o.MaxFieldBytes > 1<<20 {
		return errors.New("logging.max_field_bytes must be between 256 and 1048576")
	}
	return nil
}

type key struct{}
type recorder struct {
	mu      sync.Mutex
	options Options
	secrets []string
	fields  map[string]any
}

func New(ctx context.Context, options Options) context.Context {
	return context.WithValue(ctx, key{}, &recorder{options: options, fields: map[string]any{"stage": "translation"}})
}

func get(ctx context.Context) *recorder {
	r, _ := ctx.Value(key{}).(*recorder)
	return r
}

func Secrets(ctx context.Context, values ...string) {
	if r := get(ctx); r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, value := range values {
			if value != "" {
				r.secrets = append(r.secrets, value)
			}
		}
	}
}

func Set(ctx context.Context, name string, value any) {
	if r := get(ctx); r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.fields[name] = value
	}
}

func Stage(ctx context.Context, stage string) { Set(ctx, "stage", stage) }

func Clear(ctx context.Context, names ...string) {
	if r := get(ctx); r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, name := range names {
			delete(r.fields, name)
		}
	}
}

func BeginHTTP(ctx context.Context, component string) {
	Clear(ctx, component+"_http_status", component+"_request_id", component+"_response",
		component+"_response_truncated", component+"_error_response", component+"_error_response_truncated",
		component+"_transport_error")
}

func WantsPrompts(ctx context.Context) bool {
	r := get(ctx)
	return r != nil && r.options.Prompts
}

func WantsModelOutput(ctx context.Context) bool {
	r := get(ctx)
	return r != nil && r.options.ModelOutput
}

// ObserveResponse records metadata immediately and captures bounded body previews
// as the caller reads them. Even a 200 body can explain an SDK decoding failure.
// These previews are emitted only when the overall translation fails.
func ObserveResponse(ctx context.Context, component string, response *http.Response) {
	r := get(ctx)
	if r == nil || response == nil {
		return
	}
	Set(ctx, component+"_http_status", response.StatusCode)
	for _, header := range []string{"X-Request-ID", "Request-ID", "X-Amzn-Requestid", "CF-Ray"} {
		if value := response.Header.Get(header); value != "" {
			Set(ctx, component+"_request_id", value)
			break
		}
	}
	if r.options.ProviderErrorBody && response.Body != nil {
		field := component + "_response"
		if response.StatusCode >= 300 {
			field = component + "_error_response"
		}
		response.Body = &captureBody{ReadCloser: response.Body, ctx: ctx, field: field, limit: r.options.MaxFieldBytes}
	}
}

// ReadErrorResponse is for clients that otherwise discard non-2xx bodies.
func ReadErrorResponse(ctx context.Context, response *http.Response) {
	if r := get(ctx); r != nil && r.options.ProviderErrorBody {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, int64(r.options.MaxFieldBytes)+1))
	}
}

type captureBody struct {
	io.ReadCloser
	ctx       context.Context
	field     string
	limit     int
	mu        sync.Mutex
	once      sync.Once
	data      []byte
	truncated bool
}

func (b *captureBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.mu.Lock()
	take := min(n, b.limit-len(b.data))
	b.data = append(b.data, p[:take]...)
	b.truncated = b.truncated || take < n
	b.mu.Unlock()
	if err != nil {
		b.finish()
	}
	return n, err
}

func (b *captureBody) Close() error {
	err := b.ReadCloser.Close()
	b.finish()
	return err
}

func (b *captureBody) finish() {
	b.once.Do(func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		Set(b.ctx, b.field, string(b.data))
		Set(b.ctx, b.field+"_truncated", b.truncated)
	})
}

// Fields returns slog-compatible attributes. API responses must not use these.
func Fields(ctx context.Context, err error) []any {
	if err == nil {
		return nil
	}
	r := get(ctx)
	if r == nil {
		return []any{"error", "diagnostics unavailable"}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	fields := make(map[string]any, len(r.fields)+3)
	for name, value := range r.fields {
		fields[name] = value
	}
	fields["error"] = err.Error()
	if !r.options.ProviderErrorBody {
		for _, component := range []string{"llm", "rerank"} {
			if status, ok := fields[component+"_http_status"].(int); ok && status >= 300 {
				fields["error"] = "upstream request failed; provider error body logging is disabled"
			}
		}
	}
	fields["error_type"] = fmt.Sprintf("%T", err)
	fields["deadline_exceeded"] = errors.Is(err, context.DeadlineExceeded)
	fields["canceled"] = errors.Is(err, context.Canceled)
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]any, 0, len(names)*2)
	for _, name := range names {
		value := fields[name]
		switch value := value.(type) {
		case int, int64, float64, bool:
			out = append(out, name, value)
		default:
			text, ok := value.(string)
			if !ok {
				raw, _ := json.Marshal(value)
				text = string(raw)
			}
			text = redact(text, r.secrets)
			truncated := len(text) > r.options.MaxFieldBytes
			if truncated {
				text = text[:r.options.MaxFieldBytes]
			}
			// A captured provider body may end in the middle of a credential.
			// Remove matching secret prefixes at the end of bounded previews.
			capturedTruncated, _ := fields[name+"_truncated"].(bool)
			if truncated || capturedTruncated {
				text = redactTail(text, r.secrets)
			}
			if len(text) > r.options.MaxFieldBytes {
				text = text[:r.options.MaxFieldBytes]
				truncated = true
			}
			text = strings.ToValidUTF8(text, "")
			out = append(out, name, text)
			if truncated {
				out = append(out, name+"_truncated", true)
			}
		}
	}
	return out
}

func redact(text string, secrets []string) string {
	// Parse complete JSON so escaped credentials inside provider responses are
	// decoded before scrubbing. For non-JSON/partial text also replace escapes.
	var value any
	if json.Unmarshal([]byte(text), &value) == nil {
		var scrub func(any) any
		scrub = func(v any) any {
			switch v := v.(type) {
			case string:
				return redactText(v, secrets)
			case map[string]any:
				out := make(map[string]any, len(v))
				for k, child := range v {
					out[redactText(k, secrets)] = scrub(child)
				}
				return out
			case []any:
				for i := range v {
					v[i] = scrub(v[i])
				}
			}
			return v
		}
		raw, _ := json.Marshal(scrub(value))
		return string(raw)
	}
	return redactText(text, secrets)
}

func redactText(text string, secrets []string) string {
	// Longer values first avoids exposing a suffix when one key prefixes another.
	values := append([]string{}, secrets...)
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	for _, secret := range values {
		if secret == "" {
			continue
		}
		text = strings.ReplaceAll(text, secret, "[REDACTED]")
		encoded, _ := json.Marshal(secret)
		text = strings.ReplaceAll(text, string(encoded[1:len(encoded)-1]), "[REDACTED]")
	}
	return text
}

func redactTail(text string, secrets []string) string {
	for _, secret := range secrets {
		for n := min(len(secret)-1, len(text)); n > 0; n-- {
			if utf8.ValidString(secret[:n]) && strings.HasSuffix(text, secret[:n]) {
				text = text[:len(text)-n] + "[REDACTED]"
				break
			}
		}
	}
	return text
}

// NetworkError deliberately records an error class as well as the error text
// eventually reported by the provider adapter.
func NetworkError(ctx context.Context, component string, err error) {
	Set(ctx, component+"_transport_error", fmt.Sprintf("%T: %v", err, err))
}
