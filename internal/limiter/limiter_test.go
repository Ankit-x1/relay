package limiter

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Ankit-x1/relay/internal/auth"
	"github.com/Ankit-x1/relay/internal/config"
)

func TestPerClientAndConcurrentBurst(t *testing.T) {
	l := New([]auth.Client{{ID: "a", Rate: config.RateLimit{RequestsPerSecond: .000001, Burst: 10}}, {ID: "b", Rate: config.RateLimit{RequestsPerSecond: .000001, Burst: 1}}})
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if l.Allow("a") {
				accepted.Add(1)
			}
		}()
	}
	wg.Wait()
	if accepted.Load() != 10 {
		t.Fatalf("accepted %d, want 10", accepted.Load())
	}
	if !l.Allow("b") || l.Allow("b") || l.Allow("unknown") {
		t.Fatal("client isolation or unknown identity failed")
	}
}
