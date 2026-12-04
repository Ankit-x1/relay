package limiter

import (
	"github.com/Ankit-x1/relay/internal/auth"
	"golang.org/x/time/rate"
)

// The map is immutable after startup; rate.Limiter handles concurrent access.
// Only configured client identities can allocate a bucket.
type Limiter struct{ clients map[string]*rate.Limiter }

func New(clients []auth.Client) *Limiter {
	l := &Limiter{clients: make(map[string]*rate.Limiter, len(clients))}
	for _, c := range clients {
		l.clients[c.ID] = rate.NewLimiter(rate.Limit(c.Rate.RequestsPerSecond), c.Rate.Burst)
	}
	return l
}
func (l *Limiter) Allow(id string) bool { b, ok := l.clients[id]; return ok && b.Allow() }
