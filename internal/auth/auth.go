package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Ankit-x1/relay/internal/config"
)

type Client struct {
	ID     string
	Models []string
	Rate   config.RateLimit
}

func (c Client) Allows(model string) bool {
	if len(c.Models) == 0 {
		return false
	}
	for _, m := range c.Models {
		if m == "*" {
			return true
		}
		if model == m {
			return true
		}
	}
	return false
}

type entry struct {
	digest [32]byte
	client Client
}
type Auth struct {
	enabled   bool
	entries   []entry
	anonymous Client
}

func New(c config.Authentication, defaults config.RateLimit, getenv func(string) string) (*Auth, error) {
	a := &Auth{enabled: c.Enabled, anonymous: Client{ID: "anonymous", Models: []string{"*"}, Rate: defaults}}
	if !c.Enabled {
		return a, nil
	}
	seen := map[[32]byte]bool{}
	for _, cl := range c.Clients {
		key := getenv(cl.KeyEnv)
		if len(key) < 16 || strings.TrimSpace(key) != key || strings.ContainsAny(key, " \t\r\n") {
			return nil, fmt.Errorf("client %s: %s must contain a key of at least 16 characters without whitespace", cl.ID, cl.KeyEnv)
		}
		d := sha256.Sum256([]byte(key))
		if seen[d] {
			return nil, errors.New("duplicate client API key")
		}
		seen[d] = true
		rate := defaults
		if cl.RateLimit != nil {
			rate = *cl.RateLimit
		}
		a.entries = append(a.entries, entry{d, Client{ID: cl.ID, Models: append([]string(nil), cl.Models...), Rate: rate}})
	}
	return a, nil
}
func (a *Auth) Authenticate(r *http.Request) (Client, bool) {
	if !a.enabled {
		return a.anonymous, true
	}
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return Client{}, false
	}
	fields := strings.Fields(values[0])
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
		return Client{}, false
	}
	d := sha256.Sum256([]byte(fields[1]))
	idx := -1
	for i, e := range a.entries {
		if subtle.ConstantTimeCompare(d[:], e.digest[:]) == 1 {
			idx = i
		}
	}
	if idx < 0 {
		return Client{}, false
	}
	return a.entries[idx].client, true
}
func (a *Auth) Clients() []Client {
	if !a.enabled {
		return []Client{a.anonymous}
	}
	out := make([]Client, 0, len(a.entries))
	for _, e := range a.entries {
		out = append(out, e.client)
	}
	return out
}
