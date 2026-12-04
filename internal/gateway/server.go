package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/Ankit-x1/relay/internal/auth"
	"github.com/Ankit-x1/relay/internal/backend"
	"github.com/Ankit-x1/relay/internal/config"
	"github.com/Ankit-x1/relay/internal/limiter"
	"github.com/Ankit-x1/relay/internal/metrics"
	"github.com/Ankit-x1/relay/internal/proxy"
)

const maxConcurrentRequestBodySlots = 128

type Gateway struct {
	config        config.Config
	auth          *auth.Auth
	limiter       *limiter.Limiter
	registry      *backend.Registry
	proxy         *proxy.Proxy
	metrics       *metrics.Metrics
	logger        *slog.Logger
	draining      atomic.Bool
	bodyAdmission chan struct{}
	admission     chan struct{}
}

func New(c config.Config, r *backend.Registry, a *auth.Auth, m *metrics.Metrics, l *slog.Logger) *Gateway {
	bodyReadSlots := int(config.MaxCombinedRequestBuffers / c.Server.MaxRequestBytes)
	maxBodyReadSlots := maxConcurrentRequestBodySlots
	if c.Server.MaxInFlight > maxBodyReadSlots {
		maxBodyReadSlots = c.Server.MaxInFlight
	}
	if bodyReadSlots > maxBodyReadSlots {
		bodyReadSlots = maxBodyReadSlots
	}
	if bodyReadSlots < 1 {
		bodyReadSlots = 1
	}
	return &Gateway{bodyAdmission: make(chan struct{}, bodyReadSlots), admission: make(chan struct{}, c.Server.MaxInFlight), config: c, auth: a, limiter: limiter.New(a.Clients()), registry: r, proxy: proxy.New(c.Server, m), metrics: m, logger: l}
}
func (g *Gateway) Drain() { g.draining.Store(true) }
func (g *Gateway) Close() { g.proxy.Close() }
func (g *Gateway) Server() *http.Server {
	return &http.Server{Addr: g.config.Server.Address(), Handler: g, ReadHeaderTimeout: g.config.Server.ReadHeaderTimeout.Value(), ReadTimeout: g.config.Server.ReadTimeout.Value(), IdleTimeout: g.config.Server.IdleTimeout.Value(), MaxHeaderBytes: 32 << 10}
	// No global WriteTimeout: a finite value truncates healthy SSE streams.
	// Per-inference request deadlines bound the full upstream request instead.
}
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/healthz":
		if !method(w, r, "GET") {
			return
		}
		writeJSON(w, 200, map[string]string{"status": "ok"})
	case "/readyz":
		if !method(w, r, "GET") {
			return
		}
		if g.draining.Load() || !g.registry.Ready() {
			writeError(w, 503, "not_ready", "Gateway is draining or has no healthy backends.")
			return
		}
		writeJSON(w, 200, map[string]string{"status": "ready"})
	case "/metrics":
		if !method(w, r, "GET") {
			return
		}
		g.metrics.Handler().ServeHTTP(w, r)
	case "/v1/models", "/v1/chat/completions":
		g.api(w, r)
	default:
		writeError(w, 404, "not_found", "Unknown endpoint.")
	}
}
func method(w http.ResponseWriter, r *http.Request, want string) bool {
	if r.Method == want {
		return true
	}
	w.Header().Set("Allow", want)
	writeError(w, 405, "method_not_allowed", "Method not allowed.")
	return false
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// Callers supply only JSON-encodable response values. After WriteHeader,
	// a client socket write failure cannot be replaced with another response.
	_ = json.NewEncoder(w).Encode(v)
}
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"message": message, "type": code, "param": nil, "code": code}})
}

// Unwrap preserves ResponseController capabilities, including Flush and write deadlines.
// The proxy must never see a writer that silently disables streaming.
type responseWriter struct {
	http.ResponseWriter
	status int
}

func (w *responseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *responseWriter) WriteHeader(s int) {
	if s >= 100 && s < 200 {
		w.ResponseWriter.WriteHeader(s)
		return
	}
	if w.status != 0 {
		return
	}
	w.status = s
	w.ResponseWriter.WriteHeader(s)
}
func (w *responseWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	return w.ResponseWriter.Write(p)
}
func (w *responseWriter) FlushError() error {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}
func requestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("req_%d", time.Now().UnixNano())
	}
	return "req_" + hex.EncodeToString(b[:])
}
func (g *Gateway) api(raw http.ResponseWriter, r *http.Request) {
	w := &responseWriter{ResponseWriter: raw}
	start := time.Now()
	id := requestID()
	w.Header().Set("X-Request-ID", id)
	r.Header.Set("X-Request-ID", id)
	route := r.URL.Path
	clientID := ""
	model := ""
	backendID := ""
	stream := false
	var inferenceCtxErr error
	g.metrics.InFlight.Inc()
	defer func() {
		aborted := recover()
		g.metrics.InFlight.Dec()
		status := w.status
		if status == 0 {
			status = 499
		}
		outcome := "completed"
		if status >= 400 {
			outcome = "rejected_or_failed"
		}
		switch {
		case status == http.StatusGatewayTimeout,
			inferenceCtxErr == context.DeadlineExceeded,
			r.Context().Err() == context.DeadlineExceeded:
			outcome = "timeout"
		case inferenceCtxErr == context.Canceled,
			r.Context().Err() == context.Canceled:
			outcome = "canceled"
		case aborted != nil:
			outcome = "aborted"
		}
		g.metrics.Requests.WithLabelValues(route, strconv.Itoa(status)).Inc()
		g.metrics.Duration.WithLabelValues(route).Observe(time.Since(start).Seconds())
		g.logger.Info("request completed", "request_id", id, "route", route, "client", clientID, "model", model, "backend", backendID, "streaming", stream, "status", status, "outcome", outcome, "duration_ms", time.Since(start).Milliseconds())
		if aborted != nil {
			panic(aborted)
		}
	}()
	want := "POST"
	if route == "/v1/models" {
		want = "GET"
	}
	if !method(w, r, want) {
		return
	}
	if g.draining.Load() {
		writeError(w, 503, "not_ready", "Gateway is draining.")
		return
	}
	client, ok := g.auth.Authenticate(r)
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="relay"`)
		writeError(w, 401, "invalid_api_key", "A valid bearer API key is required.")
		return
	}
	clientID = client.ID
	if !g.limiter.Allow(client.ID) {
		g.metrics.RateRejections.Inc()
		writeError(w, 429, "rate_limit_exceeded", "Client request rate limit exceeded.")
		return
	}
	if route == "/v1/models" {
		data := []map[string]any{}
		for _, m := range g.registry.Models() {
			if client.Allows(m) {
				data = append(data, map[string]any{"id": m, "object": "model", "created": 0, "owned_by": "relay"})
			}
		}
		writeJSON(w, 200, map[string]any{"object": "list", "data": data})
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		writeError(w, 415, "unsupported_media_type", "Content-Type must be application/json.")
		return
	}
	select {
	case g.bodyAdmission <- struct{}{}:
		defer func() { <-g.bodyAdmission }()
	default:
		writeError(w, 503, "gateway_overloaded", "Gateway request-body concurrency limit reached.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, g.config.Server.MaxRequestBytes)
	defer r.Body.Close()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			writeError(w, 413, "request_too_large", "Request body exceeds configured size limit.")
		} else {
			writeError(w, 400, "invalid_request", "Could not read request body.")
		}
		return
	}
	var req struct {
		Model    string `json:"model"`
		Messages []struct {
			Role string `json:"role"`
		} `json:"messages"`
		Stream bool `json:"stream"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.Model == "" || len(req.Messages) == 0 {
		writeError(w, 400, "invalid_request", "A JSON object with model, nonempty messages and optional boolean stream is required.")
		return
	}
	for _, m := range req.Messages {
		if m.Role == "" {
			writeError(w, 400, "invalid_request", "Every message requires a role.")
			return
		}
	}
	// Do not log untrusted model names or use them as metric labels.
	known := false
	for _, m := range g.registry.Models() {
		if req.Model == m {
			known = true
			break
		}
	}
	if !known {
		writeError(w, 404, "model_not_found", "Requested model is not configured.")
		return
	}
	model = req.Model
	stream = req.Stream
	if !client.Allows(model) {
		writeError(w, 403, "model_forbidden", "Client is not permitted to use this model.")
		return
	}
	select {
	case g.admission <- struct{}{}:
		defer func() { <-g.admission }()
	default:
		writeError(w, 503, "gateway_overloaded", "Gateway inference concurrency limit reached.")
		return
	}
	target, release, err := g.registry.Acquire(model)
	if err != nil {
		writeError(w, 503, "backend_unavailable", "No healthy backend is available for this model.")
		return
	}
	defer release()
	backendID = target.ID
	ctx, cancel := context.WithTimeout(r.Context(), g.config.Server.RequestTimeout.Value())
	defer func() {
		inferenceCtxErr = ctx.Err()
		cancel()
	}()
	out := r.Clone(ctx)
	out.Body = io.NopCloser(bytes.NewReader(body))
	out.ContentLength = int64(len(body))
	out.GetBody = nil
	// Set an absolute downstream write deadline too: a stalled reader must not pin
	// the proxy forever after the upstream context deadline fires. One second
	// of write grace allows a pre-commit 504 response at the upstream deadline.
	controller := http.NewResponseController(w)
	if err := controller.SetWriteDeadline(time.Now().Add(g.config.Server.RequestTimeout.Value() + time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		g.logger.Warn("could not set downstream write deadline", "request_id", id)
	}
	defer controller.SetWriteDeadline(time.Time{})
	g.proxy.Serve(w, out, target, stream)
}
