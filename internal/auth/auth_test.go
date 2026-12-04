package auth

import (
	"net/http/httptest"
	"testing"

	"github.com/Ankit-x1/relay/internal/config"
)

func TestAuthentication(t *testing.T) {
	cfg := config.Authentication{Enabled: true, Clients: []config.Client{{ID: "dev", KeyEnv: "KEY", Models: []string{"llama3.1:latest"}}}}
	a, err := New(cfg, config.RateLimit{RequestsPerSecond: 1, Burst: 2}, func(string) string { return "0123456789abcdef-secret" })
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, header string
		ok           bool
	}{{"valid", "Bearer 0123456789abcdef-secret", true}, {"case", "bearer 0123456789abcdef-secret", true}, {"missing", "", false}, {"wrong", "Bearer wrong", false}, {"basic", "Basic 0123456789abcdef-secret", false}, {"extra", "Bearer 0123456789abcdef-secret extra", false}} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			if tc.header != "" {
				r.Header.Set("Authorization", tc.header)
			}
			c, ok := a.Authenticate(r)
			if ok != tc.ok {
				t.Fatalf("ok=%v", ok)
			}
			if ok && (c.ID != "dev" || !c.Allows("llama3.1:latest") || c.Allows("qwen2.5-coder:latest")) {
				t.Fatal("wrong client permissions")
			}
		})
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Add("Authorization", "Bearer 0123456789abcdef-secret")
	r.Header.Add("Authorization", "Bearer 0123456789abcdef-secret")
	if _, ok := a.Authenticate(r); ok {
		t.Fatal("multiple headers accepted")
	}
	if _, err := New(cfg, config.RateLimit{}, func(string) string { return "" }); err == nil {
		t.Fatal("missing key accepted")
	}
	cfg.Clients = append(cfg.Clients, config.Client{ID: "other", KeyEnv: "OTHER", Models: []string{"*"}})
	if _, err := New(cfg, config.RateLimit{}, func(string) string { return "0123456789abcdef-secret" }); err == nil {
		t.Fatal("duplicate secret accepted")
	}
}
func TestAnonymous(t *testing.T) {
	a, err := New(config.Authentication{}, config.RateLimit{Burst: 1}, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	c, ok := a.Authenticate(httptest.NewRequest("GET", "/", nil))
	if !ok || c.ID != "anonymous" || !c.Allows("anything") {
		t.Fatal("bad anonymous identity")
	}
}

func TestWildcardAndEmptyModelPermissions(t *testing.T) {
	cfg := config.Authentication{Enabled: true, Clients: []config.Client{
		{ID: "wild", KeyEnv: "WILD_KEY", Models: []string{"*"}},
	}}
	a, err := New(cfg, config.RateLimit{RequestsPerSecond: 1, Burst: 2}, func(string) string {
		return "0123456789abcdef-secret"
	})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer 0123456789abcdef-secret")
	c, ok := a.Authenticate(r)
	if !ok || !c.Allows("organization/model-name") {
		t.Fatal("wildcard permission did not allow model")
	}
}
