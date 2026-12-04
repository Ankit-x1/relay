package proxy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Ankit-x1/relay/internal/backend"
	"github.com/Ankit-x1/relay/internal/config"
	"github.com/Ankit-x1/relay/internal/metrics"
)

func TestForwardingAndCredentialIsolation(t *testing.T) {
	var gotBody, gotAuth, gotAPIKey, gotCookie, gotForwarded, gotForwardedPort, gotForwardedPrefix, gotForwardedServer, gotRealIP, gotQuery string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		gotAuth = r.Header.Get("Authorization")
		gotAPIKey = r.Header.Get("Api-Key")
		gotCookie = r.Header.Get("Cookie")
		gotForwarded = r.Header.Get("Forwarded")
		gotForwardedPort = r.Header.Get("X-Forwarded-Port")
		gotForwardedPrefix = r.Header.Get("X-Forwarded-Prefix")
		gotForwardedServer = r.Header.Get("X-Forwarded-Server")
		gotRealIP = r.Header.Get("X-Real-IP")
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "bad=value")
		w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)
	p := New(config.Defaults().Server, metrics.New())
	defer p.Close()
	req := httptest.NewRequest("POST", "http://relay/v1/chat/completions?secret=x", strings.NewReader(`{"model":"llama3.1:latest","custom":123}`))
	req.Header.Set("Authorization", "Bearer client-secret")
	req.Header.Set("Api-Key", "client-secret")
	req.Header.Set("Cookie", "private=1")
	req.Header.Set("Forwarded", "spoofed")
	req.Header.Set("X-Forwarded-Port", "1234")
	req.Header.Set("X-Forwarded-Prefix", "/admin")
	req.Header.Set("X-Forwarded-Server", "attacker")
	req.Header.Set("X-Real-IP", "203.0.113.10")
	rr := httptest.NewRecorder()
	p.Serve(rr, req, backend.Target{ID: "a", URL: u, Key: "upstream-only"}, false)
	if rr.Code != 200 || gotAuth != "Bearer upstream-only" || gotAPIKey != "" || gotCookie != "" || gotForwarded != "" || gotForwardedPort != "" || gotForwardedPrefix != "" || gotForwardedServer != "" || gotRealIP != "" || gotQuery != "" || rr.Header().Get("Set-Cookie") != "" || !strings.Contains(gotBody, `"custom":123`) {
		t.Fatalf("forwarding isolation failed: %d auth=%q api-key=%q forwarded_port=%q forwarded_prefix=%q forwarded_server=%q real_ip=%q", rr.Code, gotAuth, gotAPIKey, gotForwardedPort, gotForwardedPrefix, gotForwardedServer, gotRealIP)
	}
}

func TestMidStreamBodyReadErrorMetric(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h, ok := w.(http.Hijacker)
		if !ok {
			t.Error("response writer does not support hijacking")
			return
		}
		conn, rw, err := h.Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = fmt.Fprint(rw, "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nhello")
		_ = rw.Flush()
		_ = conn.Close()
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	m := metrics.New()
	p := New(config.Defaults().Server, m)
	defer p.Close()
	rr := httptest.NewRecorder()
	p.Serve(rr, httptest.NewRequest("POST", "/", strings.NewReader("{}")), backend.Target{ID: "a", URL: u}, true)
	mrr := httptest.NewRecorder()
	m.Handler().ServeHTTP(mrr, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(mrr.Body.String(), `relay_backend_errors_total{backend="a",kind="body_read"} 1`) {
		t.Fatalf("body-read error metric missing: %s", mrr.Body.String())
	}
}

func TestMidStreamDeadlineTimeoutMetric(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: started\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	m := metrics.New()
	p := New(config.Defaults().Server, m)
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest("POST", "/", strings.NewReader("{}")).WithContext(ctx)
	rr := httptest.NewRecorder()
	p.Serve(rr, req, backend.Target{ID: "a", URL: u}, true)
	if strings.Contains(rr.Body.String(), "[DONE]") {
		t.Fatalf("deadline stream falsely completed: %s", rr.Body.String())
	}
	mrr := httptest.NewRecorder()
	m.Handler().ServeHTTP(mrr, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(mrr.Body.String(), `relay_backend_errors_total{backend="a",kind="timeout"} 1`) {
		t.Fatalf("mid-stream timeout metric missing: %s", mrr.Body.String())
	}
	if strings.Contains(mrr.Body.String(), `relay_stream_disconnects_total `) {
		value := strings.TrimSpace(strings.Split(mrr.Body.String(), `relay_stream_disconnects_total `)[1])
		if strings.HasPrefix(value, "1") {
			t.Fatalf("deadline timeout was counted as disconnect")
		}
	}
}
func TestErrorsAndNoRetry(t *testing.T) {
	for _, status := range []int{302, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			calls := 0
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.Header().Set("Location", "http://example.invalid")
				w.WriteHeader(status)
			}))
			defer up.Close()
			u, _ := url.Parse(up.URL)
			p := New(config.Defaults().Server, metrics.New())
			defer p.Close()
			rr := httptest.NewRecorder()
			p.Serve(rr, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader("{}")), backend.Target{ID: "a", URL: u}, false)
			want := status
			if status == 302 {
				want = 502
			}
			if rr.Code != want || calls != 1 {
				t.Fatalf("status=%d calls=%d", rr.Code, calls)
			}
		})
	}
}
func TestResponseHeaderTimeout(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body); <-r.Context().Done() }))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	c := config.Defaults().Server
	c.ResponseHeaderTimeout = config.Duration(25 * time.Millisecond)
	p := New(c, metrics.New())
	defer p.Close()
	rr := httptest.NewRecorder()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	p.Serve(rr, httptest.NewRequest("POST", "/", strings.NewReader("{}")).WithContext(ctx), backend.Target{ID: "a", URL: u}, false)
	if rr.Code != 504 {
		t.Fatalf("want 504 got %d: %s", rr.Code, rr.Body.String())
	}
}
