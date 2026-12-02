package translation

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

func budgetReached(used, limit int) bool {
	return limit >= 0 && used >= limit
}

// Anthropic's adapter always serializes max_tokens. Native Anthropic requires
// that parameter and will reject omission; compatible endpoints may accept it.
// Unlimited means no application cap, not a guessed provider-specific maximum.
type omitTokenLimitTransport struct{ base http.RoundTripper }

func (t omitTokenLimitTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Body == nil {
		return t.base.RoundTrip(request)
	}
	data, err := io.ReadAll(request.Body)
	_ = request.Body.Close()
	if err != nil {
		return nil, errors.New("could not read model request for token-limit omission")
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, errors.New("could not decode model request for token-limit omission")
	}
	delete(body, "max_tokens")
	delete(body, "max_completion_tokens")
	data, err = json.Marshal(body)
	if err != nil {
		return nil, errors.New("could not encode model request for token-limit omission")
	}
	clone := request.Clone(request.Context())
	clone.Body = io.NopCloser(bytes.NewReader(data))
	clone.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
	clone.ContentLength = int64(len(data))
	clone.Header.Del("Content-Length")
	return t.base.RoundTrip(clone)
}
