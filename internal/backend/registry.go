package backend

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"sync"
	"time"

	"github.com/Ankit-x1/relay/internal/config"
)

var ErrUnknownModel = errors.New("unknown model")
var ErrUnavailable = errors.New("no healthy compatible backend")

type Target struct {
	ID  string
	URL *url.URL
	Key string
}
type State struct {
	ID          string
	Healthy     bool
	Active      int
	Failures    int
	LastSuccess time.Time
}
type item struct {
	target     Target
	models     map[string]bool
	healthPath string
	state      State
}
type Registry struct {
	mu        sync.Mutex
	items     []*item
	cursor    int
	threshold int
}

func New(cfg []config.Backend, threshold int, getenv func(string) string) (*Registry, error) {
	r := &Registry{threshold: threshold}
	for _, b := range cfg {
		if !b.Enabled {
			continue
		}
		u, err := url.Parse(b.URL)
		if err != nil {
			return nil, err
		}
		key := ""
		if b.KeyEnv != "" {
			key = getenv(b.KeyEnv)
			if key == "" {
				return nil, errors.New("missing backend credential environment variable: " + b.KeyEnv)
			}
		}
		m := map[string]bool{}
		for _, v := range b.Models {
			m[v] = true
		}
		r.items = append(r.items, &item{target: Target{ID: b.ID, URL: u, Key: key}, models: m, healthPath: b.HealthPath, state: State{ID: b.ID}})
	}
	return r, nil
}

// Acquire selects AND reserves under one lock. Release is safe to call more than once.
func (r *Registry) Acquire(model string) (Target, func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	known := false
	best := -1
	for n := 0; n < len(r.items); n++ {
		i := (r.cursor + n) % len(r.items)
		b := r.items[i]
		if !b.models[model] {
			continue
		}
		known = true
		if b.state.Healthy && (best < 0 || b.state.Active < r.items[best].state.Active) {
			best = i
		}
	}
	if best < 0 {
		if !known {
			return Target{}, nil, ErrUnknownModel
		}
		return Target{}, nil, ErrUnavailable
	}
	b := r.items[best]
	b.state.Active++
	r.cursor = (best + 1) % len(r.items)
	var once sync.Once
	return b.target, func() { once.Do(func() { r.mu.Lock(); defer r.mu.Unlock(); b.state.Active-- }) }, nil
}
func (r *Registry) RecordHealth(id string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.items {
		if b.target.ID != id {
			continue
		}
		if ok {
			b.state.Healthy = true
			b.state.Failures = 0
			b.state.LastSuccess = time.Now()
		} else {
			if b.state.Failures < r.threshold {
				b.state.Failures++
			}
			if b.state.Failures >= r.threshold {
				b.state.Healthy = false
			}
		}
		return
	}
}
func (r *Registry) States() []State {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]State, 0, len(r.items))
	for _, b := range r.items {
		out = append(out, b.state)
	}
	return out
}
func (r *Registry) Ready() bool {
	for _, b := range r.States() {
		if b.Healthy {
			return true
		}
	}
	return false
}
func (r *Registry) Models() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	set := map[string]bool{}
	for _, b := range r.items {
		for m := range b.models {
			set[m] = true
		}
	}
	out := make([]string, 0, len(set))
	for m := range set {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

// RunHealth owns one goroutine (the caller). Probes are sequential and bounded;
// no per-check goroutines, redirects, or client credential forwarding.
func (r *Registry) RunHealth(ctx context.Context, interval, timeout time.Duration, onChange func()) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	check := func() {
		for _, b := range r.items {
			if ctx.Err() != nil {
				return
			}
			probeCtx, cancel := context.WithTimeout(ctx, timeout)
			u := *b.target.URL
			u.Path = b.healthPath
			req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, u.String(), nil)
			ok := false
			if err == nil {
				if b.target.Key != "" {
					req.Header.Set("Authorization", "Bearer "+b.target.Key)
				}
				resp, e := client.Do(req)
				if e == nil {
					ok = resp.StatusCode >= 200 && resp.StatusCode < 300
					_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
					_ = resp.Body.Close()
				}
			}
			cancel()
			r.RecordHealth(b.target.ID, ok)
		}
		if onChange != nil {
			onChange()
		}
	}
	check()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check()
		}
	}
}
