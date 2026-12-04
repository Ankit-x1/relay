package integration

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ankit-x1/relay/internal/config"
)

func TestMidStreamFailureDoesNotRetry(t *testing.T) {
	var calls atomic.Int32
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", "100000")
		io.WriteString(w, "data: partial\n\n")
		w.(http.Flusher).Flush()
		// Returning with an incomplete Content-Length simulates an upstream truncation.
	}, nil)
	resp := request(t, f, "POST", "/v1/chat/completions", payload, key)
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || err == nil || !strings.Contains(string(b), "partial") || strings.Contains(string(b), "[DONE]") {
		t.Fatalf("truncated stream semantics changed: status=%d body=%q err=%v", resp.StatusCode, b, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("inference was replayed %d times", calls.Load())
	}
	f.logs.waitForOutcome(t, "aborted")
}

func TestRequestDeadlineCancelsUpstream(t *testing.T) {
	canceled := make(chan struct{})
	f := setup(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: started\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(canceled)
	}, func(c *config.Config) {
		c.Server.RequestTimeout = config.Duration(100 * time.Millisecond)
		c.Server.ResponseHeaderTimeout = config.Duration(100 * time.Millisecond)
	})
	resp := request(t, f, "POST", "/v1/chat/completions", payload, key)
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), "data: started") || strings.Contains(string(b), "[DONE]") {
		t.Fatalf("committed deadline stream semantics changed: status=%d body=%q err=%v", resp.StatusCode, b, err)
	}
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("deadline did not reach backend")
	}
	f.logs.waitForOutcome(t, "timeout")
}

func TestConcurrencyAdmissionRejectsInsteadOfQueueing(t *testing.T) {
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
	}, func(c *config.Config) { c.Server.MaxInFlight = 1 })
	defer close(finish)
	first := request(t, f, "POST", "/v1/chat/completions", payload, key)
	defer first.Body.Close()
	second := request(t, f, "POST", "/v1/chat/completions", payload, key)
	b, _ := io.ReadAll(second.Body)
	second.Body.Close()
	if second.StatusCode != 503 || !strings.Contains(string(b), "gateway_overloaded") {
		t.Fatalf("request queued or admitted: %d %s", second.StatusCode, b)
	}
}
