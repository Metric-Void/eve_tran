package embedding

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
)

// Never log raw transport errors or provider bodies: they can include credential
// URLs, echoed input, or private model names. Return actionable fixed categories.
func transportError(err error) error {
	var dns *net.DNSError
	var certificate *tls.CertificateVerificationError
	var unknownAuthority x509.UnknownAuthorityError
	var network net.Error
	switch {
	case errors.As(err, &dns):
		return errors.New("embedding connection failed: DNS lookup failed; check the server hostname from inside the container")
	case errors.Is(err, syscall.ECONNREFUSED):
		return errors.New("embedding connection refused; check the server is listening and reachable from the container (localhost refers to the container, not the host)")
	case errors.As(err, &certificate), errors.As(err, &unknownAuthority):
		return errors.New("embedding TLS certificate verification failed; check the server certificate and trust configuration")
	case errors.As(err, &network) && network.Timeout():
		return errors.New("embedding request timed out; check server availability and increase embedding.timeout if the local model is loading")
	default:
		return errors.New("embedding connection failed; check server address, container networking, TLS and proxy settings")
	}
}

func endpointError(response *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	text := strings.ToLower(string(body))
	reason := "check the provider and OpenAI-compatible /v1/embeddings endpoint"
	switch {
	case strings.Contains(text, "model") && (strings.Contains(text, "not found") || strings.Contains(text, "does not exist")):
		reason = "model not found; use a model installed on the server (for Ollama, pull the model and use its local model name)"
	case strings.Contains(text, "context length") || strings.Contains(text, "input length") || strings.Contains(text, "too many tokens"):
		reason = "input exceeds model context length; reduce embedding.max_input_runes"
	case response.StatusCode == 401 || response.StatusCode == 403:
		reason = "authentication/access rejected; check provider credentials or any proxy in front of the server"
	case response.StatusCode == 404:
		reason = "endpoint not found; for Ollama use /v1/embeddings, not /api/embed"
	case response.StatusCode == 429:
		reason = "rate or quota limit reached; check provider limits and indexing batch settings"
	case response.StatusCode >= 500:
		reason = "embedding server error; inspect server logs for model loading or memory failures"
	}
	return fmt.Errorf("embedding endpoint returned HTTP %d: %s", response.StatusCode, reason)
}
