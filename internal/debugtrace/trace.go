// Package debugtrace collects bounded, request-local diagnostics. It never logs
// or persists content, and does nothing unless an internal debug context exists.
package debugtrace

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

type contextKey struct{}

type Event struct {
	AtMS int64           `json:"at_ms"`
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data"`
}

type Trace struct {
	mu             sync.Mutex
	start          time.Time
	events         []Event
	secrets        []string
	bytes, dropped int
}

const maxBytes = 1 << 20
const maxEvent = 256 << 10

func New(ctx context.Context, secrets ...string) (context.Context, *Trace) {
	t := &Trace{start: time.Now(), secrets: secrets}
	return context.WithValue(ctx, contextKey{}, t), t
}

func Enabled(ctx context.Context) bool { return get(ctx) != nil }
func get(ctx context.Context) *Trace {
	t, _ := ctx.Value(contextKey{}).(*Trace)
	return t
}

func Secrets(ctx context.Context, values ...string) {
	if t := get(ctx); t != nil {
		t.mu.Lock()
		defer t.mu.Unlock()
		for _, value := range values {
			if value != "" {
				t.secrets = append(t.secrets, value)
			}
		}
	}
}

func Add(ctx context.Context, kind string, data any) {
	t := get(ctx)
	if t == nil {
		return
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	if len(raw) > maxEvent {
		raw, _ = json.Marshal(map[string]any{"truncated": true, "original_bytes": len(raw), "preview": string(raw[:maxEvent/2])})
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.events) >= 128 || t.bytes+len(raw) > maxBytes {
		t.dropped++
		return
	}
	t.events = append(t.events, Event{time.Since(t.start).Milliseconds(), kind, raw})
	t.bytes += len(raw)
}

// Snapshot redacts at presentation time: a provider key learned after an event
// was recorded is still removed. Escaped JSON strings are decoded first.
func (t *Trace) Snapshot() ([]Event, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var scrub func(any) any
	redact := func(value string) string {
		for _, secret := range t.secrets {
			if secret != "" {
				value = strings.ReplaceAll(value, secret, "[REDACTED]")
			}
		}
		return value
	}
	scrub = func(value any) any {
		switch value := value.(type) {
		case string:
			return redact(value)
		case map[string]any:
			out := map[string]any{}
			for key, child := range value {
				out[redact(key)] = scrub(child)
			}
			return out
		case []any:
			for i, child := range value {
				value[i] = scrub(child)
			}
		}
		return value
	}
	out := make([]Event, 0, len(t.events))
	presentedBytes := 0
	dropped := t.dropped
	for _, event := range t.events {
		var value any
		if json.Unmarshal(event.Data, &value) != nil {
			continue
		}
		raw, _ := json.MarshalIndent(scrub(value), "", "  ")
		if len(raw) > maxEvent {
			raw, _ = json.Marshal(map[string]any{"truncated": true, "preview": string(raw[:maxEvent/2])})
		}
		if presentedBytes+len(raw) > maxBytes {
			dropped++
			continue
		}
		out = append(out, Event{event.AtMS, event.Kind, raw})
		presentedBytes += len(raw)
	}
	return out, dropped
}

// SafeString also protects echoed form fields and other non-event UI text.
func (t *Trace) SafeString(value string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, secret := range t.secrets {
		if secret != "" {
			value = strings.ReplaceAll(value, secret, "[REDACTED]")
		}
	}
	return value
}

func (t *Trace) Format(value any) string {
	ctx := context.WithValue(context.Background(), contextKey{}, t)
	// Use a separate bounded collector to reuse JSON-aware redaction without
	// consuming this trace's event budget.
	t.mu.Lock()
	secrets := append([]string{}, t.secrets...)
	t.mu.Unlock()
	ctx, copy := New(ctx, secrets...)
	Add(ctx, "format", value)
	events, _ := copy.Snapshot()
	if len(events) == 0 {
		return "{}"
	}
	return string(events[0].Data)
}
