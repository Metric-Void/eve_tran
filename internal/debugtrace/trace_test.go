package debugtrace

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
)

func TestLateJSONAwareSecretRedaction(t *testing.T) {
	secret := `a-long-provider-key"with-quotes`
	ctx, trace := New(context.Background(), "client-password")
	Add(ctx, "prompt", map[string]any{"message": secret, "nested": []any{"client-password", map[string]any{"secret": secret}}})
	Secrets(ctx, secret)
	events, dropped := trace.Snapshot()
	raw, _ := json.Marshal(events)
	if dropped != 0 || len(events) != 1 || strings.Contains(string(raw), "a-long-provider-key") ||
		strings.Contains(string(raw), "client-password") || !strings.Contains(string(raw), "REDACTED") {
		t.Fatal("late/escaped credential redaction failed")
	}
	if value := trace.SafeString("prefix " + secret); strings.Contains(value, secret) {
		t.Fatal("form echo not redacted")
	}
	if !strings.Contains(trace.Format(map[string]any{"value": secret}), "REDACTED") {
		t.Fatal("JSON export not redacted")
	}
}

func TestBudgetsAndIndependentConcurrentRequests(t *testing.T) {
	var wg sync.WaitGroup
	for n := 0; n < 4; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, trace := New(context.Background())
			for i := 0; i < 200; i++ {
				Add(ctx, "event", map[string]int{"value": i})
			}
			events, dropped := trace.Snapshot()
			if len(events) != 128 || dropped != 72 {
				t.Error("event budget not enforced")
			}
			if !strings.Contains(trace.Format(map[string]string{"still": "available"}), "available") {
				t.Error("format must not consume event budget")
			}
		}()
	}
	wg.Wait()
	ctx, trace := New(context.Background())
	Add(ctx, "oversized", strings.Repeat("字", 1<<20))
	events, _ := trace.Snapshot()
	if len(events) != 1 || !json.Valid(events[0].Data) || len(events[0].Data) > maxEvent {
		t.Fatal("oversized event not safely bounded")
	}
	if Enabled(context.Background()) {
		t.Fatal("ordinary requests unexpectedly enable diagnostics")
	}
	Add(context.Background(), "nothing", make(chan int)) // no encoding/panic without a collector
}
