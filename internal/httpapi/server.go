package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"eve-tran/api"
	"eve-tran/internal/debugtrace"
	"eve-tran/internal/failurelog"
	appruntime "eve-tran/internal/runtime"
	"eve-tran/internal/translation"

	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	ginmiddleware "github.com/oapi-codegen/gin-middleware"
)

type requestKey struct{}

type requestState struct {
	snapshot      *appruntime.Snapshot
	scopes        []string
	authenticated bool
	id            string
}

type httpError struct {
	status  int
	code    string
	message string
}

func (e *httpError) Error() string { return e.code }

type handlers struct{ logger *slog.Logger }

func New(store *appruntime.Store, logger *slog.Logger) (*gin.Engine, error) {
	spec, err := api.GetSwagger()
	if err != nil {
		return nil, err
	}
	if err := spec.Validate(context.Background()); err != nil {
		return nil, err
	}
	engine := gin.New()
	engine.ContextWithFallback = true // Strict generated handlers pass *gin.Context as context.Context.
	if err := engine.SetTrustedProxies(nil); err != nil {
		return nil, err
	}
	engine.Use(func(c *gin.Context) {
		state := &requestState{snapshot: store.Current(), id: uuid.NewString()}
		ctx := failurelog.New(c.Request.Context(), state.snapshot.Logging)
		c.Request = c.Request.WithContext(context.WithValue(ctx, requestKey{}, state))
		c.Header("X-Request-ID", state.id)
		c.Header("X-Content-Type-Options", "nosniff")
		start := time.Now()
		defer func() {
			if recover() != nil {
				// Gin's default recovery can dump headers; never log the panic or request.
				logger.Error("request panic", "request_id", state.id)
				writeError(c, 500, "internal_error", "Internal server error")
			}
			logger.Info("request", "request_id", state.id, "method", c.Request.Method,
				"route", c.FullPath(), "status", c.Writer.Status(), "duration", time.Since(start),
				"duration_ms", time.Since(start).Milliseconds())
		}()
		c.Next()
	})
	engine.GET("/openapi.yaml", func(c *gin.Context) {
		c.Data(200, "application/yaml", api.Specification)
	})
	engine.GET("/docs", func(c *gin.Context) {
		c.Data(200, "text/html; charset=utf-8", []byte(swaggerHTML))
	})

	group := engine.Group("")
	group.Use(authenticate, limitAndCheckBody)
	group.Use(ginmiddleware.OapiRequestValidatorWithOptions(spec, &ginmiddleware.Options{
		Options: openapi3filter.Options{
			AuthenticationFunc: func(ctx context.Context, _ *openapi3filter.AuthenticationInput) error {
				c := ginmiddleware.GetGinContext(ctx)
				if c == nil || !stateOf(c).authenticated {
					return errors.New("unauthenticated")
				}
				return nil
			},
		},
		ErrorHandler: func(c *gin.Context, _ string, status int) {
			// Validation messages can contain input values. Do not echo or log them.
			writeError(c, status, "invalid_request", "Request does not match the OpenAPI contract")
		},
	}))
	handlerError := func(c *gin.Context, err error) {
		var public *httpError
		if errors.As(err, &public) {
			writeError(c, public.status, public.code, public.message)
			return
		}
		writeError(c, 500, "internal_error", "Internal server error")
	}
	strict := api.NewStrictHandlerWithOptions(handlers{logger: logger}, nil, api.StrictGinServerOptions{
		RequestErrorHandlerFunc: func(c *gin.Context, _ error) {
			writeError(c, 400, "invalid_request", "Request could not be decoded")
		},
		HandlerErrorFunc: handlerError,
		ResponseErrorHandlerFunc: func(c *gin.Context, _ error) {
			writeError(c, 500, "internal_error", "Response could not be encoded")
		},
	})
	api.RegisterHandlers(group, strict)
	return engine, nil
}

func stateOf(ctx context.Context) *requestState {
	state, _ := ctx.Value(requestKey{}).(*requestState)
	return state
}

func authenticate(c *gin.Context) {
	if c.Request.Method != http.MethodPost || c.FullPath() != "/v1/translate" {
		c.Next()
		return
	}
	parts := strings.Fields(c.GetHeader("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		c.Header("WWW-Authenticate", "Bearer")
		writeError(c, 401, "unauthorized", "A valid bearer API key is required")
		return
	}
	state := stateOf(c)
	scopes, ok := state.snapshot.Authenticate(parts[1])
	if !ok {
		c.Header("WWW-Authenticate", "Bearer")
		writeError(c, 401, "unauthorized", "A valid bearer API key is required")
		return
	}
	state.scopes = scopes
	state.authenticated = true
	failurelog.Secrets(c.Request.Context(), parts[1])
	c.Next()
}

func limitAndCheckBody(c *gin.Context) {
	if c.Request.Method != http.MethodPost || c.FullPath() != "/v1/translate" {
		c.Next()
		return
	}
	media, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || media != "application/json" {
		writeError(c, 415, "unsupported_media_type", "Content-Type must be application/json")
		return
	}
	body := http.MaxBytesReader(c.Writer, c.Request.Body, stateOf(c).snapshot.Server.MaxBodyBytes)
	data, err := io.ReadAll(body)
	_ = body.Close()
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(c, 413, "body_too_large", "Request body exceeds the configured limit")
		} else {
			writeError(c, 400, "invalid_request", "Request body could not be read")
		}
		return
	}
	if !validObject(data) {
		writeError(c, 400, "invalid_request", "Request body must be one UTF-8 JSON object with unique fields")
		return
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(data))
	c.Next()
}

func validObject(data []byte) bool {
	if !utf8.Valid(data) || !json.Valid(data) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	first, err := decoder.Token()
	if err != nil || first != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		if err != nil || !ok || seen[name] {
			return false
		}
		seen[name] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return false
		}
	}
	return true
}

func writeError(c *gin.Context, status int, code, message string) {
	c.AbortWithStatusJSON(status, api.Error{
		Code: code, Message: message, RequestId: stateOf(c).id,
	})
}

func (handlers) Health(context.Context, api.HealthRequestObject) (api.HealthResponseObject, error) {
	return api.Health200JSONResponse{Status: "ok"}, nil
}

func (handlers) Ready(ctx context.Context, _ api.ReadyRequestObject) (api.ReadyResponseObject, error) {
	if stateOf(ctx).snapshot.Translator == nil {
		return nil, &httpError{503, "provider_unavailable", "Translation provider is disabled"}
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := stateOf(ctx).snapshot.CheckDatabase(probe); err != nil {
		return nil, &httpError{503, "database_unavailable", "Retrieval database is unavailable"}
	}
	if stateOf(ctx).snapshot.AwaitingSDE() {
		return nil, &httpError{503, "sde_unavailable", "Official translation data is awaiting initial synchronization"}
	}
	return api.Ready200JSONResponse{Status: stateOf(ctx).snapshot.GroundingMode()}, nil
}

func (h handlers) Translate(ctx context.Context, input api.TranslateRequestObject) (api.TranslateResponseObject, error) {
	if input.Body == nil {
		return nil, &httpError{400, "invalid_request", "A request body is required"}
	}
	target, err := translation.Language(input.Body.TargetLanguage)
	if err != nil {
		return nil, &httpError{400, "invalid_language", "target_language must be a valid BCP-47 language tag"}
	}
	instructions := ""
	if input.Body.Instructions != nil {
		instructions = *input.Body.Instructions
	}
	if err := translation.ValidateInstructions(instructions); err != nil {
		return nil, &httpError{400, "invalid_instructions", "instructions must contain at most 2000 characters and no NUL"}
	}
	state := stateOf(ctx)
	state.snapshot.TraceRequest(ctx, state.scopes)
	if state.snapshot.Translator == nil {
		return nil, &httpError{503, "provider_unavailable", "Translation provider is disabled"}
	}
	result, err := state.snapshot.Translator.Translate(ctx, translation.Request{
		Text: input.Body.Text, TargetLanguage: target, Instructions: instructions,
		Retriever: state.snapshot.Searcher(state.scopes...),
	}, nil)
	if err != nil {
		debugtrace.Add(ctx, "translation.error", map[string]any{"error": "translation_or_retrieval_failed", "deadline_exceeded": errors.Is(err, context.DeadlineExceeded)})
		status := http.StatusBadGateway
		if errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		attrs := []any{"request_id", state.id, "status", status}
		attrs = append(attrs, failurelog.Fields(ctx, err)...)
		h.logger.ErrorContext(ctx, "translation failed", attrs...)
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, &httpError{504, "provider_timeout", "Translation exceeded its deadline"}
		}
		return nil, &httpError{502, "translation_failed", "Translation or terminology retrieval failed"}
	}
	warnings := append([]string{}, result.RetrievalWarnings...)
	if !state.snapshot.HasSDE() {
		warnings = append(warnings, translation.SDEUnavailable)
	}
	debugtrace.Add(ctx, "translation.result", map[string]any{"result": result, "warnings": warnings, "request_id": state.id})
	return api.Translate200JSONResponse{
		Text: result.Text, TargetLanguage: target, Action: api.TranslationResponseAction(result.Action),
		DetectedLanguages: result.DetectedLanguages, Warnings: warnings,
		RequestId: state.id,
	}, nil
}

const swaggerHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>eve-tran API</title>
<link rel="stylesheet" href="https://cdn.jsdelivr.net/npm/swagger-ui-dist@5.17.14/swagger-ui.css">
</head><body><div id="swagger-ui"></div>
<script src="https://cdn.jsdelivr.net/npm/swagger-ui-dist@5.17.14/swagger-ui-bundle.js"></script>
<script>SwaggerUIBundle({url:"/openapi.yaml",dom_id:"#swagger-ui",persistAuthorization:false,validatorUrl:null});</script>
</body></html>`
