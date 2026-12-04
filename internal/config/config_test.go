package config

import (
	"strings"
	"testing"
	"time"
)

const minimal = `authentication:
  enabled: false
backends:
  - id: ollama
    url: http://127.0.0.1:11434
    enabled: true
    models: ["llama3.1:latest", "qwen2.5-coder:latest"]
`

func TestDefaultsAndOverrides(t *testing.T) {
	c, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	if c.Server.Port != 8080 || c.Server.RequestTimeout.Value() != 10*time.Minute || c.Backends[0].HealthPath != "/" {
		t.Fatalf("bad defaults: %+v", c)
	}
	c, err = Parse([]byte(minimal + "server:\n  port: 9000\n  request_timeout: 1m\n  response_header_timeout: 30s\n"))
	if err != nil || c.Server.Port != 9000 || c.Server.RequestTimeout.Value() != time.Minute {
		t.Fatalf("override: %v %+v", err, c.Server)
	}
}
func TestRejectInvalid(t *testing.T) {
	cases := map[string]string{
		"unknown field":             minimal + "typo: true\n",
		"unknown nested":            minimal + "server:\n  typo: true\n",
		"invalid duration":          minimal + "server:\n  read_timeout: never\n",
		"zero timeout":              minimal + "server:\n  read_timeout: 0s\n",
		"zero body":                 minimal + "server:\n  max_request_bytes: 0\n",
		"port":                      minimal + "server:\n  port: 70000\n",
		"strategy":                  minimal + "routing:\n  strategy: random\n",
		"zero limit":                minimal + "rate_limit:\n  requests_per_second: 0\n  burst: 1\n",
		"negative burst":            minimal + "rate_limit:\n  requests_per_second: 1\n  burst: -1\n",
		"combined buffers":          minimal + "server:\n  max_in_flight: 100000\n  max_request_bytes: 67108864\n",
		"overlong response timeout": minimal + "server:\n  request_timeout: 30s\n  response_header_timeout: 1m\n",
		"nan rate":                  minimal + "rate_limit:\n  requests_per_second: .nan\n  burst: 1\n",
		"second document":           minimal + "---\nserver: {}\n",
		"url credentials":           strings.ReplaceAll(minimal, "http://127.0.0.1:11434", "http://user:pass@localhost"),
		"url scheme":                strings.ReplaceAll(minimal, "http://127.0.0.1:11434", "ftp://localhost"),
		"url path":                  strings.ReplaceAll(minimal, "http://127.0.0.1:11434", "http://localhost/api"),
		"url port":                  strings.ReplaceAll(minimal, "http://127.0.0.1:11434", "http://localhost:99999"),
		"url query":                 strings.ReplaceAll(minimal, "http://127.0.0.1:11434", "http://localhost?key=secret"),
		"no backend":                `authentication: {enabled: false}`,
		"no clients":                strings.ReplaceAll(minimal, "enabled: false", "enabled: true"),
		"invalid health":            minimal + "health:\n  failure_threshold: 0\n",
		"duplicate key":             minimal + "server:\n  port: 80\n  port: 90\n",
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(data)); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}
func TestClientValidation(t *testing.T) {
	c, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	c.Authentication = Authentication{Enabled: true, Clients: []Client{{ID: "dev", KeyEnv: "KEY"}}}
	if c.Validate() == nil {
		t.Fatal("empty model permissions accepted")
	}
	c.Authentication.Clients[0].Models = []string{"*"}
	if err := c.Validate(); err != nil {
		t.Fatalf("wildcard permissions rejected: %v", err)
	}
	c.Authentication.Clients[0].Models = []string{"*", "llama3.1:latest"}
	if c.Validate() == nil {
		t.Fatal("mixed wildcard and exact permissions accepted")
	}
	c.Authentication = Authentication{Enabled: true, Clients: []Client{{ID: "dev", KeyEnv: "KEY", Models: []string{"unknown"}}}}
	if c.Validate() == nil {
		t.Fatal("unknown permission accepted")
	}
	c.Authentication.Clients[0].Models = []string{"llama3.1:latest"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Backends[0].KeyEnv = "KEY"
	if c.Validate() == nil {
		t.Fatal("overlapping client and backend key_env accepted")
	}
	c.Backends[0].KeyEnv = ""
	c.Backends = append(c.Backends, c.Backends[0])
	if c.Validate() == nil {
		t.Fatal("duplicate backend accepted")
	}
}

func TestWindowsCredentialEnvironmentNameCollision(t *testing.T) {
	c, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	c.Authentication = Authentication{Enabled: true, Clients: []Client{{ID: "dev", KeyEnv: "RELAY_API_KEY", Models: []string{"*"}}}}
	c.Backends[0].KeyEnv = "relay_api_key"
	if c.Validate() == nil {
		t.Fatal("case-insensitive client/backend key_env collision accepted")
	}
	c.Backends[0].KeyEnv = ""
	c.Authentication.Clients = append(c.Authentication.Clients, Client{ID: "other", KeyEnv: "relay_api_key", Models: []string{"*"}})
	if c.Validate() == nil {
		t.Fatal("case-insensitive duplicate client key_env accepted")
	}
	c.Authentication.Clients = []Client{{ID: "dev", KeyEnv: "BAD-NAME", Models: []string{"*"}}}
	if c.Validate() == nil {
		t.Fatal("invalid environment variable name accepted")
	}
	c.Authentication.Clients[0].KeyEnv = "1BAD_NAME"
	if c.Validate() == nil {
		t.Fatal("environment variable name starting with digit accepted")
	}
	c.Authentication = Authentication{Enabled: false}
	c.Backends[0].KeyEnv = "BAD-NAME"
	c.Backends[0].Enabled = false
	if c.Validate() == nil {
		t.Fatal("invalid disabled-backend key_env accepted")
	}
}
