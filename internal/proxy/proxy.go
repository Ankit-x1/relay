package proxy

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Ankit-x1/relay/internal/backend"
	"github.com/Ankit-x1/relay/internal/config"
	"github.com/Ankit-x1/relay/internal/metrics"
)

type Proxy struct {
	transport *http.Transport
	metrics   *metrics.Metrics
}

func New(c config.Server, m *metrics.Metrics) *Proxy {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxResponseHeaderBytes = 32 << 10
	t.Proxy = nil // Configured backends must not be routed through ambient HTTP_PROXY.
	t.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	t.ResponseHeaderTimeout = c.ResponseHeaderTimeout.Value()
	t.MaxIdleConns = 128
	t.MaxIdleConnsPerHost = 32
	t.MaxConnsPerHost = 128
	t.ForceAttemptHTTP2 = true
	return &Proxy{t, m}
}
func (p *Proxy) Close() { p.transport.CloseIdleConnections() }
func (p *Proxy) Serve(w http.ResponseWriter, r *http.Request, target backend.Target, stream bool) {
	start := time.Now()
	m := p.metrics
	m.BackendRequests.WithLabelValues(target.ID).Inc()
	m.Active.WithLabelValues(target.ID).Inc()
	defer m.Active.WithLabelValues(target.ID).Dec()
	defer func() {
		if stream {
			m.StreamDuration.WithLabelValues(target.ID).Observe(time.Since(start).Seconds())
			if r.Context().Err() == context.Canceled {
				m.Disconnects.Inc()
			}
		}
	}()
	rp := httputil.ReverseProxy{
		Transport: p.transport, FlushInterval: -1,
		// Never emit raw upstream errors (they can include URLs) or body data.
		ErrorLog: log.New(io.Discard, "", 0),
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target.URL)
			pr.Out.Host = target.URL.Host
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Del("Proxy-Authorization")
			pr.Out.Header.Del("Forwarded")
			pr.Out.Header.Del("X-Forwarded-For")
			pr.Out.Header.Del("X-Forwarded-Host")
			pr.Out.Header.Del("X-Forwarded-Proto")
			pr.Out.Header.Del("X-Api-Key")
			pr.Out.Header.Del("Api-Key")
			for key := range pr.Out.Header {
				lower := strings.ToLower(key)
				if lower == "x-real-ip" || strings.HasPrefix(lower, "x-forwarded-") {
					pr.Out.Header.Del(key)
				}
			}
			// Disable transparent decompression: forward the original response bytes.
			pr.Out.Header.Set("Accept-Encoding", "identity")
			// Ignore user-supplied query parameters; this API uses only JSON input.
			pr.Out.URL.RawQuery = ""
			if target.Key != "" {
				pr.Out.Header.Set("Authorization", "Bearer "+target.Key)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			// This is a gateway, not an upstream cookie/authentication endpoint.
			resp.Header.Del("Set-Cookie")
			m.BackendResponses.WithLabelValues(target.ID, strconv.Itoa(resp.StatusCode)).Inc()
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				resp.Body.Close()
				return errRedirect{}
			}
			if stream || strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
				resp.Header.Set("Cache-Control", "no-cache")
				resp.Header.Set("X-Accel-Buffering", "no")
			}
			resp.Body = &observedBody{ReadCloser: resp.Body, ctx: r.Context(), start: start, backend: target.ID, m: m, stream: stream}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() == context.Canceled {
				m.BackendErrors.WithLabelValues(target.ID, "canceled").Inc()
				return
			}
			status := http.StatusBadGateway
			code := "upstream_error"
			message := "Inference backend could not complete the request."
			kind := "other"
			if r.Context().Err() == context.DeadlineExceeded {
				status = http.StatusGatewayTimeout
				code = "upstream_timeout"
				message = "Inference request deadline exceeded."
				kind = "timeout"
			} else {
				var netErr net.Error
				if errors.As(err, &netErr) {
					if netErr.Timeout() {
						status = http.StatusGatewayTimeout
						code = "upstream_timeout"
						message = "Inference backend timed out."
						kind = "timeout"
					} else if errors.Is(err, context.Canceled) {
						kind = "canceled"
					} else {
						kind = "connection"
					}
				} else if errors.Is(err, context.Canceled) {
					kind = "canceled"
				}
			}
			m.BackendErrors.WithLabelValues(target.ID, kind).Inc()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			io.WriteString(w, `{"error":{"message":"`+message+`","type":"server_error","code":"`+code+`"}}`+"\n")
		},
	}
	rp.ServeHTTP(w, r)
}

type errRedirect struct{}

func (errRedirect) Error() string { return "upstream redirects are not supported" }

type observedBody struct {
	io.ReadCloser
	ctx          context.Context
	start, last  time.Time
	backend      string
	m            *metrics.Metrics
	stream       bool
	bodyReadOnce sync.Once
}

func (b *observedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		now := time.Now()
		if b.last.IsZero() {
			b.m.TTFB.WithLabelValues(b.backend).Observe(now.Sub(b.start).Seconds())
		} else if b.stream {
			b.m.ReadGap.WithLabelValues(b.backend).Observe(now.Sub(b.last).Seconds())
		}
		b.last = now
	}
	if err != nil && !errors.Is(err, io.EOF) {
		b.bodyReadOnce.Do(func() {
			switch {
			case b.ctx != nil && b.ctx.Err() == context.DeadlineExceeded:
				b.m.BackendErrors.WithLabelValues(b.backend, "timeout").Inc()
			case b.ctx != nil && b.ctx.Err() == context.Canceled:
			case b.ctx == nil:
				b.m.BackendErrors.WithLabelValues(b.backend, "body_read").Inc()
			default:
				b.m.BackendErrors.WithLabelValues(b.backend, "body_read").Inc()
			}
		})
	}
	return n, err
}
