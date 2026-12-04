package metrics

import (
	"net/http"

	"github.com/Ankit-x1/relay/internal/backend"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type Metrics struct {
	Registry         *prometheus.Registry
	Requests         *prometheus.CounterVec
	InFlight         prometheus.Gauge
	Duration         *prometheus.HistogramVec
	TTFB             *prometheus.HistogramVec
	BackendRequests  *prometheus.CounterVec
	BackendResponses *prometheus.CounterVec
	BackendErrors    *prometheus.CounterVec
	Health           *prometheus.GaugeVec
	Active           *prometheus.GaugeVec
	RateRejections   prometheus.Counter
	Disconnects      prometheus.Counter
	ReadGap          *prometheus.HistogramVec
	StreamDuration   *prometheus.HistogramVec
}

func New() *Metrics {
	m := &Metrics{Registry: prometheus.NewRegistry()}
	m.Requests = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "relay_requests_total", Help: "API requests by fixed route and HTTP status."}, []string{"route", "status"})
	m.InFlight = prometheus.NewGauge(prometheus.GaugeOpts{Name: "relay_requests_in_flight", Help: "Active API requests."})
	m.Duration = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "relay_request_duration_seconds", Help: "End-to-end API duration.", Buckets: []float64{.005, .01, .025, .05, .1, .5, 1, 5, 15, 30, 60, 120, 300, 600}}, []string{"route"})
	m.TTFB = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "relay_time_to_first_byte_seconds", Help: "Proxy start to first upstream body byte; not first generated token.", Buckets: []float64{.005, .01, .05, .1, .5, 1, 5, 15, 30, 60, 120}}, []string{"backend"})
	m.BackendRequests = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "relay_backend_requests_total", Help: "Proxy attempts by configured backend."}, []string{"backend"})
	m.BackendResponses = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "relay_backend_responses_total", Help: "HTTP responses received from configured backends by status."}, []string{"backend", "status"})
	m.BackendErrors = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "relay_backend_errors_total", Help: "Proxy transport failures by fixed category."}, []string{"backend", "kind"})
	m.Health = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "relay_backend_health", Help: "Last thresholded health status, 1 healthy."}, []string{"backend"})
	m.Active = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "relay_backend_active_requests", Help: "Active upstream HTTP requests."}, []string{"backend"})
	m.RateRejections = prometheus.NewCounter(prometheus.CounterOpts{Name: "relay_rate_limit_rejections_total", Help: "Rejected requests."})
	m.Disconnects = prometheus.NewCounter(prometheus.CounterOpts{Name: "relay_stream_disconnects_total", Help: "Streaming proxy requests whose downstream context was canceled."})
	m.ReadGap = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "relay_upstream_read_gap_seconds", Help: "Time between upstream body reads for streaming requests; NOT token or SSE event timing.", Buckets: prometheus.ExponentialBuckets(.001, 4, 9)}, []string{"backend"})
	m.StreamDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "relay_stream_duration_seconds", Help: "Full streaming proxy duration including initial wait.", Buckets: []float64{.1, 1, 5, 15, 30, 60, 120, 300, 600}}, []string{"backend"})
	m.Registry.MustRegister(m.Requests, m.InFlight, m.Duration, m.TTFB, m.BackendRequests, m.BackendResponses, m.BackendErrors, m.Health, m.Active, m.RateRejections, m.Disconnects, m.ReadGap, m.StreamDuration, collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return m
}
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{})
}
func (m *Metrics) UpdateHealth(r *backend.Registry) {
	for _, b := range r.States() {
		v := 0.
		if b.Healthy {
			v = 1
		}
		m.Health.WithLabelValues(b.ID).Set(v)
	}
}
