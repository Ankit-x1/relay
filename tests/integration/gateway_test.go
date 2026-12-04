package integration

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ankit-x1/relay/internal/auth"
	"github.com/Ankit-x1/relay/internal/backend"
	"github.com/Ankit-x1/relay/internal/config"
	"github.com/Ankit-x1/relay/internal/gateway"
	"github.com/Ankit-x1/relay/internal/metrics"
)

const key = "relay-development-key-0123456789"
const payload = `{"model":"llama3.1:latest","messages":[{"role":"user","content":"hello"}],"stream":true,"temperature":0.3}`

type fixture struct {
	g        *gateway.Gateway
	registry *backend.Registry
	metrics  *metrics.Metrics
	server   *httptest.Server
	logs     *capturedLogs
}

type capturedLogs struct {
	mu      sync.Mutex
	buffer  bytes.Buffer
	written chan struct{}
}

type stalledEOFBody struct {
	data      []byte
	offset    int
	blocked   chan struct{}
	release   chan struct{}
	once      sync.Once
	blockOnce sync.Once
}

func (b *stalledEOFBody) Read(p []byte) (int, error) {
	if b.offset < len(b.data) {
		n := copy(p, b.data[b.offset:])
		b.offset += n
		return n, nil
	}
	b.blockOnce.Do(func() { close(b.blocked) })
	<-b.release
	return 0, io.EOF
}

func (b *stalledEOFBody) Close() error { return nil }
func (b *stalledEOFBody) unblock()     { b.once.Do(func() { close(b.release) }) }

func newCapturedLogs() *capturedLogs {
	return &capturedLogs{written: make(chan struct{}, 1)}
}

func (l *capturedLogs) Write(p []byte) (int, error) {
	l.mu.Lock()
	n, err := l.buffer.Write(p)
	l.mu.Unlock()
	select {
	case l.written <- struct{}{}:
	default:
	}
	return n, err
}

func (l *capturedLogs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buffer.String()
}

func (l *capturedLogs) waitForOutcome(t *testing.T, outcome string) string {
	t.Helper()
	want := `"outcome":"` + outcome + `"`
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		if got := l.String(); strings.Contains(got, want) {
			return got
		}
		select {
		case <-l.written:
		case <-timer.C:
			t.Fatalf("completion outcome %q not logged: %s", outcome, l.String())
		}
	}
}

func setup(t *testing.T, handler http.HandlerFunc, mutate func(*config.Config)) *fixture {
	t.Helper()
	up := httptest.NewServer(handler)
	t.Cleanup(up.Close)
	c := config.Defaults()
	c.Authentication.Clients = []config.Client{{ID: "dev", KeyEnv: "KEY", Models: []string{"*"}}}
	c.RateLimit = config.RateLimit{RequestsPerSecond: 100000, Burst: 10000}
	c.Backends = []config.Backend{{ID: "ollama", URL: up.URL, Models: []string{"llama3.1:latest", "qwen2.5-coder:latest"}, Enabled: true, HealthPath: "/"}}
	if mutate != nil {
		mutate(&c)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	a, err := auth.New(c.Authentication, c.RateLimit, func(string) string { return key })
	if err != nil {
		t.Fatal(err)
	}
	reg, err := backend.New(c.Backends, 1, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	reg.RecordHealth("ollama", true)
	m := metrics.New()
	logs := newCapturedLogs()
	g := gateway.New(c, reg, a, m, slog.New(slog.NewJSONHandler(logs, nil)))
	s := httptest.NewServer(g)
	t.Cleanup(g.Close)
	t.Cleanup(s.Close)
	return &fixture{g, reg, m, s, logs}
}
func request(t *testing.T, f *fixture, method, path, body, token string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, f.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}
func TestAPIValidation(t *testing.T) {
	f := setup(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"choices":[]}`)) }, nil)
	for _, tc := range []struct {
		name, method, path, body, token string
		status                          int
	}{
		{"live", "GET", "/healthz", "", "", 200}, {"ready", "GET", "/readyz", "", "", 200}, {"metrics", "GET", "/metrics", "", "", 200},
		{"missing key", "POST", "/v1/chat/completions", payload, "", 401}, {"wrong key", "GET", "/v1/models", "", "wrong", 401},
		{"method", "GET", "/v1/chat/completions", "", key, 405}, {"models", "GET", "/v1/models", "", key, 200},
		{"malformed", "POST", "/v1/chat/completions", "{", key, 400}, {"empty messages", "POST", "/v1/chat/completions", `{"model":"llama3.1:latest","messages":[]}`, key, 400},
		{"missing role", "POST", "/v1/chat/completions", `{"model":"llama3.1:latest","messages":[{}]}`, key, 400},
		{"unknown model", "POST", "/v1/chat/completions", strings.ReplaceAll(payload, "llama3.1:latest", "unknown"), key, 404},
		{"bad stream", "POST", "/v1/chat/completions", strings.ReplaceAll(payload, `"stream":true`, `"stream":"yes"`), key, 400},
		{"trailing JSON", "POST", "/v1/chat/completions", payload + "{}", key, 400},
		{"valid", "POST", "/v1/chat/completions", payload, key, 200}, {"second model", "POST", "/v1/chat/completions", strings.ReplaceAll(payload, "llama3.1:latest", "qwen2.5-coder:latest"), key, 200},
		{"unknown path", "GET", "/missing", "", "", 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := request(t, f, tc.method, tc.path, tc.body, tc.token)
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != tc.status {
				t.Fatalf("status=%d body=%s", resp.StatusCode, body)
			}
			if tc.path != "/metrics" && !json.Valid(body) {
				t.Fatalf("invalid JSON %s", body)
			}
		})
	}
	req, _ := http.NewRequest("POST", f.server.URL+"/v1/chat/completions", strings.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 415 {
		t.Fatal("missing content type accepted")
	}
	f.registry.RecordHealth("ollama", false)
	resp = request(t, f, "POST", "/v1/chat/completions", payload, key)
	if resp.StatusCode != 503 {
		t.Fatal("unhealthy selected")
	}
	resp.Body.Close()
	resp = request(t, f, "GET", "/readyz", "", " ")
	if resp.StatusCode != 503 {
		t.Fatal("incorrect readiness")
	}
}
func TestLimitsAndPermissions(t *testing.T) {
	t.Run("size", func(t *testing.T) {
		f := setup(t, func(w http.ResponseWriter, r *http.Request) {}, func(c *config.Config) { c.Server.MaxRequestBytes = 16 })
		resp := request(t, f, "POST", "/v1/chat/completions", payload, key)
		if resp.StatusCode != 413 {
			t.Fatal(resp.StatusCode)
		}
	})
	t.Run("permission", func(t *testing.T) {
		f := setup(t, func(w http.ResponseWriter, r *http.Request) {}, func(c *config.Config) { c.Authentication.Clients[0].Models = []string{"qwen2.5-coder:latest"} })
		resp := request(t, f, "POST", "/v1/chat/completions", payload, key)
		if resp.StatusCode != 403 {
			t.Fatal(resp.StatusCode)
		}
		resp = request(t, f, "GET", "/v1/models", "", key)
		data, _ := io.ReadAll(resp.Body)
		if strings.Contains(string(data), "llama3.1") {
			t.Fatal("forbidden model listed")
		}
	})
	t.Run("rate", func(t *testing.T) {
		f := setup(t, func(w http.ResponseWriter, r *http.Request) {}, func(c *config.Config) { c.RateLimit = config.RateLimit{RequestsPerSecond: .000001, Burst: 1} })
		resp := request(t, f, "GET", "/v1/models", "", key)
		resp.Body.Close()
		resp = request(t, f, "GET", "/v1/models", "", key)
		if resp.StatusCode != 429 {
			t.Fatal(resp.StatusCode)
		}
	})
}
func TestSSEImmediateForwardingAndCancellation(t *testing.T) {
	first := make(chan struct{})
	upCanceled := make(chan struct{})
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if string(b) != payload {
			t.Errorf("request mutated: %s", b)
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("client key leaked upstream")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"token\":\"hello\"}\n\n")
		w.(http.Flusher).Flush()
		close(first)
		<-r.Context().Done()
		close(upCanceled)
	}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", f.server.URL+"/v1/chat/completions", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status after SSE commit = %d, want 200", resp.StatusCode)
	}
	defer resp.Body.Close()
	received := make(chan string, 1)
	go func() { line, _ := bufio.NewReader(resp.Body).ReadString('\n'); received <- line }()
	select {
	case line := <-received:
		if line != "data: {\"token\":\"hello\"}\n" {
			t.Fatalf("changed SSE %q", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SSE buffered")
	}
	<-first
	cancel()
	resp.Body.Close()
	select {
	case <-upCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream request was not canceled")
	}
	f.logs.waitForOutcome(t, "canceled")
	// HTTP handler finalization can follow the upstream cancellation by a moment.
	deadline := time.Now().Add(2 * time.Second)
	for f.registry.States()[0].Active != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if f.registry.States()[0].Active != 0 {
		t.Fatal("active request leaked")
	}
}
func TestStreamBytesPreservedAndMetrics(t *testing.T) {
	sse := "event: message\ndata: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n: keep-alive\n\ndata: [DONE]\n\n"
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, s := range []string{sse[:20], sse[20:]} {
			io.WriteString(w, s)
			w.(http.Flusher).Flush()
		}
	}, nil)
	resp := request(t, f, "POST", "/v1/chat/completions", payload, key)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", resp.StatusCode)
	}
	if string(b) != sse {
		t.Fatalf("SSE changed %q", b)
	}
	f.logs.waitForOutcome(t, "completed")
	resp = request(t, f, "GET", "/metrics", "", "")
	b, _ = io.ReadAll(resp.Body)
	for _, name := range []string{"relay_requests_total", "relay_backend_active_requests", "relay_time_to_first_byte_seconds", "relay_stream_duration_seconds"} {
		if !strings.Contains(string(b), name) {
			t.Errorf("missing metric %s", name)
		}
	}
}
func TestSuccessfulNonStreamingRequestLogsCompleted(t *testing.T) {
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[]}`)
	}, nil)
	body := `{"model":"llama3.1:latest","messages":[{"role":"user","content":"hello"}],"stream":false}`
	resp := request(t, f, "POST", "/v1/chat/completions", body, key)
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || !json.Valid(data) {
		t.Fatalf("request failed: status=%d body=%s err=%v", resp.StatusCode, data, err)
	}
	f.logs.waitForOutcome(t, "completed")
}

func TestSlowRequestBodyDoesNotOccupyInferenceAdmission(t *testing.T) {
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[]}`)
	}, func(c *config.Config) {
		c.Server.MaxInFlight = 1
	})
	body := &stalledEOFBody{
		data:    []byte(payload),
		blocked: make(chan struct{}),
		release: make(chan struct{}),
	}
	defer body.unblock()
	slowReq := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	slowReq.Body = body
	slowReq.ContentLength = int64(len(payload))
	slowReq.Header.Set("Content-Type", "application/json")
	slowReq.Header.Set("Authorization", "Bearer "+key)
	slowDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rr := httptest.NewRecorder()
		f.g.ServeHTTP(rr, slowReq)
		slowDone <- rr
	}()
	select {
	case <-body.blocked:
	case <-time.After(2 * time.Second):
		t.Fatal("request body reader did not block before EOF")
	}

	fastReq := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(payload))
	fastReq.Header.Set("Content-Type", "application/json")
	fastReq.Header.Set("Authorization", "Bearer "+key)
	fastResp := httptest.NewRecorder()
	f.g.ServeHTTP(fastResp, fastReq)
	if fastResp.Code != http.StatusOK {
		body.unblock()
		select {
		case <-slowDone:
		case <-time.After(2 * time.Second):
			t.Fatal("slow request did not stop after body release")
		}
		t.Fatalf("fast request blocked by slow upload: status=%d body=%s", fastResp.Code, fastResp.Body.String())
	}

	body.unblock()
	select {
	case slowResp := <-slowDone:
		if slowResp.Code != http.StatusOK {
			t.Fatalf("slow request failed after upload resumed: status=%d body=%s", slowResp.Code, slowResp.Body.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("slow request did not finish after EOF was released")
	}
}

func TestRequestBodyAdmissionIsBounded(t *testing.T) {
	const bodySlots = 16
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[]}`)
	}, func(c *config.Config) {
		c.Server.MaxInFlight = 1
		c.Server.MaxRequestBytes = 64 << 20
	})
	bodies := make([]*stalledEOFBody, bodySlots)
	done := make(chan int, bodySlots)
	var wg sync.WaitGroup
	defer func() {
		for _, body := range bodies {
			if body != nil {
				body.unblock()
			}
		}
		wg.Wait()
	}()
	for i := range bodies {
		body := &stalledEOFBody{
			data:    []byte(payload),
			blocked: make(chan struct{}),
			release: make(chan struct{}),
		}
		bodies[i] = body
		req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
		req.Body = body
		req.ContentLength = int64(len(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		wg.Add(1)
		go func(req *http.Request) {
			defer wg.Done()
			rr := httptest.NewRecorder()
			f.g.ServeHTTP(rr, req)
			done <- rr.Code
		}(req)
	}
	for _, body := range bodies {
		select {
		case <-body.blocked:
		case <-time.After(2 * time.Second):
			t.Fatal("body-reader slot was not occupied")
		}
	}

	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	rr := httptest.NewRecorder()
	f.g.ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), "request-body concurrency") {
		t.Fatalf("body-read cap did not reject excess request: status=%d body=%s", rr.Code, rr.Body.String())
	}

	for _, body := range bodies {
		body.unblock()
	}
	for range bodies {
		select {
		case status := <-done:
			if status != http.StatusOK && status != http.StatusServiceUnavailable {
				t.Fatalf("unexpected status after releasing body read: %d", status)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("body-admitted request did not complete")
		}
	}
}

func TestConcurrentRequestsNoAccountingLeak(t *testing.T) {
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[]}`)
	}, nil)
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest("POST", f.server.URL+"/v1/chat/completions", strings.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+key)
			resp, err := f.server.Client().Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			io.Copy(io.Discard, resp.Body)
			if resp.StatusCode != 200 {
				t.Errorf("status %d", resp.StatusCode)
			}
		}()
	}
	wg.Wait()
	deadline := time.Now().Add(time.Second)
	for f.registry.States()[0].Active != 0 && time.Now().Before(deadline) {
		runtime.Gosched()
	}
	if f.registry.States()[0].Active != 0 {
		t.Fatal("active request counter leaked")
	}
}
func TestNoSecretsOrPromptsInLogs(t *testing.T) {
	f := setup(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"private":"secret-response"}`) }, nil)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	rr := httptest.NewRecorder()
	f.g.ServeHTTP(rr, req)
	logs := f.logs.String()
	for _, secret := range []string{key, "hello", "secret-response", "Authorization"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("private data in log: %s", secret)
		}
	}
	if !strings.Contains(logs, "request completed") || !strings.Contains(logs, `"outcome":"completed"`) {
		t.Fatal("missing completion log")
	}
}
func TestGracefulShutdownDrainsExistingStream(t *testing.T) {
	finish := make(chan struct{})
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-finish:
			io.WriteString(w, "data: [DONE]\n\n")
		case <-r.Context().Done():
		}
	}, nil)
	srv := f.g.Server()
	srv.Addr = "127.0.0.1:0"
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	defer srv.Close()
	req, _ := http.NewRequest("POST", "http://"+ln.Addr().String()+"/v1/chat/completions", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	f.g.Drain()
	ready := httptest.NewRecorder()
	f.g.ServeHTTP(ready, httptest.NewRequest("GET", "/readyz", nil))
	if ready.Code != 503 {
		t.Fatal("still ready while draining")
	}
	shutdownDone := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go func() { shutdownDone <- srv.Shutdown(ctx) }()
	close(finish)
	b, err := io.ReadAll(resp.Body)
	if err != nil || !strings.Contains(string(b), "[DONE]") {
		t.Fatalf("stream truncated: %s %v", b, err)
	}
	if err := <-shutdownDone; err != nil {
		t.Fatal(err)
	}
	<-done
}
func TestForcedShutdownCancelsUpstream(t *testing.T) {
	canceled := make(chan struct{})
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(canceled)
	}, nil)
	srv := f.g.Server()
	ctx, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	srv.BaseContext = func(net.Listener) context.Context { return ctx }
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer srv.Close()
	req, _ := http.NewRequest("POST", "http://"+ln.Addr().String()+"/v1/chat/completions", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err == nil {
		t.Fatal("shutdown should expire on active stream")
	}
	cancelRequests()
	srv.Close()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("forced shutdown did not cancel upstream")
	}
}
