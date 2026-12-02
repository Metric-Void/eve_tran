package failurelog

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func fieldMap(ctx context.Context, err error) map[string]any {
	fields := Fields(ctx, err)
	out := map[string]any{}
	for at := 0; at < len(fields); at += 2 {
		out[fields[at].(string)] = fields[at+1]
	}
	return out
}

func TestHTTPErrorBodyAndLateCredentialRedaction(t *testing.T) {
	ctx := New(context.Background(), Defaults())
	Stage(ctx, "generation")
	raw := `{"error":{"message":"Invalid model; key=\u0073\u0065\u0063\u0072\u0065\u0074"}}`
	response := &http.Response{StatusCode: 401, Header: http.Header{"X-Request-Id": {"upstream-fixture"}}, Body: io.NopCloser(strings.NewReader(raw))}
	ObserveResponse(ctx, "llm", response)
	data, err := io.ReadAll(response.Body)
	if err != nil || string(data) != raw {
		t.Fatal("diagnostics changed the SDK response body")
	}
	_ = response.Body.Close()
	Secrets(ctx, "secret")
	fields := fieldMap(ctx, errors.New("provider rejected secret"))
	encoded, _ := json.Marshal(fields)
	if fields["stage"] != "generation" || fields["llm_http_status"] != 401 ||
		fields["llm_request_id"] != "upstream-fixture" || strings.Contains(string(encoded), "secret") ||
		!strings.Contains(string(encoded), "Invalid model") || !strings.Contains(string(encoded), "[REDACTED]") {
		t.Fatalf("missing failure metadata or unsafe diagnostics: %s", encoded)
	}
}

func TestBoundedBodiesRedactPartialCredentialTails(t *testing.T) {
	options := Defaults()
	options.MaxFieldBytes = 256
	ctx := New(context.Background(), options)
	Secrets(ctx, "private-long-provider-key")
	raw := strings.Repeat("x", 249) + "private-long-provider-key"
	response := &http.Response{StatusCode: 500, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(raw))}
	ObserveResponse(ctx, "llm", response)
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	fields := fieldMap(ctx, errors.New(strings.Repeat("failure ", 100)))
	body := fields["llm_error_response"].(string)
	if len(body) > 256 || strings.Contains(body, "private") ||
		fields["llm_error_response_truncated"] != true || fields["error_truncated"] != true {
		t.Fatalf("unbounded or credential-bearing log preview: %+v", fields)
	}
}

func TestBodyLoggingCanBeDisabledAndOptionsValidated(t *testing.T) {
	options := Defaults()
	options.ProviderErrorBody = false
	ctx := New(context.Background(), options)
	response := &http.Response{StatusCode: 400, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("private error body"))}
	original := response.Body
	ObserveResponse(ctx, "llm", response)
	ReadErrorResponse(ctx, response)
	if response.Body != original {
		t.Fatal("disabled body capture still wrapped the response")
	}
	fields := fieldMap(ctx, errors.New("SDK echoed private error body"))
	if _, found := fields["llm_error_response"]; found || strings.Contains(fields["error"].(string), "private error body") {
		t.Fatal("disabled error-body logging leaked through SDK errors")
	}
	if WantsPrompts(ctx) || !WantsModelOutput(ctx) {
		t.Fatal("unexpected prompt/output defaults")
	}
	options.MaxFieldBytes = 0
	if options.Validate() == nil {
		t.Fatal("zero field budget accepted")
	}
}

func TestRequestIsolationAndCancellationMetadata(t *testing.T) {
	first, second := New(context.Background(), Defaults()), New(context.Background(), Defaults())
	Set(first, "model", "first-request")
	fields := fieldMap(second, context.DeadlineExceeded)
	if _, exists := fields["model"]; exists || fields["deadline_exceeded"] != true {
		t.Fatal("cross-request diagnostics or missing deadline classification")
	}
	if Fields(first, nil) != nil {
		t.Fatal("successful request produced failure attributes")
	}
}
