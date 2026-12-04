package backend

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ankit-x1/relay/internal/config"
)

func registry(t *testing.T) *Registry {
	t.Helper()
	r, err := New([]config.Backend{{ID: "a", URL: "http://localhost:1", Models: []string{"m"}, Enabled: true}, {ID: "b", URL: "http://localhost:2", Models: []string{"m"}, Enabled: true}}, 2, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	r.RecordHealth("a", true)
	r.RecordHealth("b", true)
	return r
}
func TestSelectReserveRelease(t *testing.T) {
	r := registry(t)
	a, ra, e := r.Acquire("m")
	if e != nil {
		t.Fatal(e)
	}
	b, rb, e := r.Acquire("m")
	if e != nil || a.ID == b.ID {
		t.Fatalf("least outstanding: %v", e)
	}
	ra()
	ra()
	rb()
	for _, s := range r.States() {
		if s.Active != 0 {
			t.Fatal("counter leak")
		}
	}
	if _, _, err := r.Acquire("unknown"); err != ErrUnknownModel {
		t.Fatal(err)
	}
	r.RecordHealth("a", false)
	if !r.Ready() {
		t.Fatal("ejected before threshold")
	}
	r.RecordHealth("a", false)
	r.RecordHealth("b", false)
	r.RecordHealth("b", false)
	if r.Ready() {
		t.Fatal("should not be ready")
	}
	if _, _, err := r.Acquire("m"); err != ErrUnavailable {
		t.Fatal(err)
	}
	r.RecordHealth("b", true)
	target, release, err := r.Acquire("m")
	if err != nil || target.ID != "b" {
		t.Fatal("recovery failed")
	}
	release()
}
func TestConcurrentAccountingAndHealth(t *testing.T) {
	r := registry(t)
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 0; n < 100; n++ {
				_, release, err := r.Acquire("m")
				if err == nil {
					release()
					release()
				}
				r.Models()
				r.States()
				r.RecordHealth("a", n%2 == 0)
			}
		}()
	}
	wg.Wait()
	for _, s := range r.States() {
		if s.Active != 0 {
			t.Fatalf("leak: %+v", s)
		}
	}
}
func TestHealthFailureRecoveryAndShutdown(t *testing.T) {
	var healthy atomic.Bool
	healthy.Store(true)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(503)
		}
	}))
	defer s.Close()
	reg, err := New([]config.Backend{{ID: "a", URL: s.URL, Models: []string{"m"}, Enabled: true, HealthPath: "/"}}, 2, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	updates := make(chan struct{}, 100)
	go func() {
		defer close(done)
		reg.RunHealth(ctx, 5*time.Millisecond, time.Second, func() { updates <- struct{}{} })
	}()
	wait := func(want bool) {
		t.Helper()
		deadline := time.NewTimer(2 * time.Second)
		defer deadline.Stop()
		for {
			select {
			case <-updates:
				if reg.Ready() == want {
					return
				}
			case <-deadline.C:
				t.Fatalf("health never became %v", want)
			}
		}
	}
	wait(true)
	healthy.Store(false)
	wait(false)
	healthy.Store(true)
	wait(true)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("health worker did not stop")
	}
}
