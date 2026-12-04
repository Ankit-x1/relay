package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// MaxCombinedRequestBuffers bounds request-body buffers held by concurrent requests.
const MaxCombinedRequestBuffers int64 = 1 << 30

type Duration time.Duration

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}
func (d Duration) Value() time.Duration { return time.Duration(d) }

type Config struct {
	Server         Server         `yaml:"server"`
	Authentication Authentication `yaml:"authentication"`
	RateLimit      RateLimit      `yaml:"rate_limit"`
	Backends       []Backend      `yaml:"backends"`
	Routing        struct {
		Strategy string `yaml:"strategy"`
	} `yaml:"routing"`
	Health  Health `yaml:"health"`
	Logging struct {
		Level  string `yaml:"level"`
		Format string `yaml:"format"`
	} `yaml:"logging"`
}
type Server struct {
	MaxInFlight           int      `yaml:"max_in_flight"`
	Host                  string   `yaml:"host"`
	Port                  int      `yaml:"port"`
	ReadHeaderTimeout     Duration `yaml:"read_header_timeout"`
	ReadTimeout           Duration `yaml:"read_timeout"`
	IdleTimeout           Duration `yaml:"idle_timeout"`
	ShutdownTimeout       Duration `yaml:"shutdown_timeout"`
	RequestTimeout        Duration `yaml:"request_timeout"`
	ResponseHeaderTimeout Duration `yaml:"response_header_timeout"`
	MaxRequestBytes       int64    `yaml:"max_request_bytes"`
}

func (s Server) Address() string { return net.JoinHostPort(s.Host, strconv.Itoa(s.Port)) }

type Authentication struct {
	Enabled bool     `yaml:"enabled"`
	Clients []Client `yaml:"clients"`
}
type Client struct {
	ID     string   `yaml:"id"`
	KeyEnv string   `yaml:"key_env"`
	Models []string `yaml:"models"`
	// nil uses the global default. Explicit zero values are rejected.
	RateLimit *RateLimit `yaml:"rate_limit"`
}
type RateLimit struct {
	RequestsPerSecond float64 `yaml:"requests_per_second"`
	Burst             int     `yaml:"burst"`
}
type Backend struct {
	ID         string   `yaml:"id"`
	URL        string   `yaml:"url"`
	Models     []string `yaml:"models"`
	Enabled    bool     `yaml:"enabled"`
	HealthPath string   `yaml:"health_path"`
	KeyEnv     string   `yaml:"key_env"`
}
type Health struct {
	Interval         Duration `yaml:"interval"`
	Timeout          Duration `yaml:"timeout"`
	FailureThreshold int      `yaml:"failure_threshold"`
}

func Defaults() Config {
	c := Config{
		Server:         Server{MaxInFlight: 128, Host: "127.0.0.1", Port: 8080, ReadHeaderTimeout: Duration(5 * time.Second), ReadTimeout: Duration(30 * time.Second), IdleTimeout: Duration(120 * time.Second), ShutdownTimeout: Duration(30 * time.Second), RequestTimeout: Duration(10 * time.Minute), ResponseHeaderTimeout: Duration(2 * time.Minute), MaxRequestBytes: 1 << 20},
		Authentication: Authentication{Enabled: true}, RateLimit: RateLimit{RequestsPerSecond: 5, Burst: 10},
		Health: Health{Interval: Duration(10 * time.Second), Timeout: Duration(3 * time.Second), FailureThreshold: 3},
	}
	c.Routing.Strategy = "least_outstanding"
	c.Logging.Level = "info"
	c.Logging.Format = "json"
	return c
}
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read configuration: %w", err)
	}
	return Parse(data)
}
func Parse(data []byte) (Config, error) {
	c := Defaults()
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return c, fmt.Errorf("parse configuration: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return c, errors.New("configuration must contain exactly one YAML document")
	}
	for i := range c.Backends {
		if c.Backends[i].HealthPath == "" {
			c.Backends[i].HealthPath = "/"
		}
	}
	return c, c.Validate()
}
func validID(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.:", r)) {
			return false
		}
	}
	return true
}
func validRate(r RateLimit) bool {
	return r.RequestsPerSecond > 0 && r.RequestsPerSecond <= 1000000 && r.Burst > 0 && r.Burst <= 1000000
}
func validEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '_') {
				return false
			}
			continue
		}
		if !((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_') {
			return false
		}
	}
	return true
}
func normalizeEnvName(s string) string {
	return strings.ToUpper(s)
}
func (c Config) Validate() error {
	if net.ParseIP(c.Server.Host) == nil && c.Server.Host != "localhost" {
		return errors.New("server.host must be an IP address or localhost")
	}
	if c.Server.Port < 1 || c.Server.Port > 65535 {
		return errors.New("server.port must be 1..65535")
	}
	for name, d := range map[string]Duration{"read_header_timeout": c.Server.ReadHeaderTimeout, "read_timeout": c.Server.ReadTimeout, "idle_timeout": c.Server.IdleTimeout, "shutdown_timeout": c.Server.ShutdownTimeout, "request_timeout": c.Server.RequestTimeout, "response_header_timeout": c.Server.ResponseHeaderTimeout, "health.interval": c.Health.Interval, "health.timeout": c.Health.Timeout} {
		if d <= 0 {
			return fmt.Errorf("%s must be positive", name)
		}
	}
	if c.Server.MaxInFlight < 1 || c.Server.MaxInFlight > 100000 {
		return errors.New("max_in_flight must be 1..100000")
	}
	if c.Server.MaxRequestBytes < 1 || c.Server.MaxRequestBytes > 64<<20 {
		return errors.New("max_request_bytes must be 1..67108864")
	}
	if int64(c.Server.MaxInFlight)*c.Server.MaxRequestBytes > MaxCombinedRequestBuffers {
		return errors.New("max_in_flight * max_request_bytes exceeds 1073741824 bytes")
	}
	if c.Server.ResponseHeaderTimeout.Value() > c.Server.RequestTimeout.Value() {
		return errors.New("response_header_timeout must not exceed request_timeout")
	}
	if !validRate(c.RateLimit) {
		return errors.New("rate_limit requires positive bounded requests_per_second and burst")
	}
	if c.Health.FailureThreshold < 1 {
		return errors.New("health.failure_threshold must be positive")
	}
	if c.Routing.Strategy != "least_outstanding" {
		return errors.New("routing.strategy must be least_outstanding")
	}
	switch c.Logging.Level {
	case "debug", "info", "warn", "error":
	default:
		return errors.New("invalid logging.level")
	}
	switch c.Logging.Format {
	case "json", "text":
	default:
		return errors.New("logging.format must be json or text")
	}
	ids := map[string]bool{}
	models := map[string]bool{}
	backendKeyEnv := map[string]bool{}
	enabled := 0
	for _, b := range c.Backends {
		if !validID(b.ID) || ids[b.ID] {
			return errors.New("backend IDs must be unique, nonempty safe identifiers")
		}
		ids[b.ID] = true
		if b.KeyEnv != "" && !validEnvName(b.KeyEnv) {
			return fmt.Errorf("backend %s: invalid key_env name", b.ID)
		}
		u, err := url.Parse(b.URL)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || u.RawPath != "" || (u.Path != "" && u.Path != "/") {
			return fmt.Errorf("backend %s: URL must be an http(s) origin without credentials, path, query or fragment", b.ID)
		}
		if p := u.Port(); p != "" {
			n, e := strconv.Atoi(p)
			if e != nil || n < 1 || n > 65535 {
				return fmt.Errorf("backend %s: invalid port", b.ID)
			}
		}
		h, e := url.Parse(b.HealthPath)
		if e != nil || !strings.HasPrefix(b.HealthPath, "/") || strings.HasPrefix(b.HealthPath, "//") || h.IsAbs() || h.Host != "" || h.RawQuery != "" || h.Fragment != "" {
			return fmt.Errorf("backend %s: health_path must be an absolute path", b.ID)
		}
		if len(b.Models) == 0 {
			return fmt.Errorf("backend %s: models required", b.ID)
		}
		seen := map[string]bool{}
		for _, m := range b.Models {
			if !validID(m) || seen[m] {
				return fmt.Errorf("backend %s: invalid or duplicate model", b.ID)
			}
			seen[m] = true
			if b.Enabled {
				models[m] = true
			}
		}
		if b.Enabled {
			enabled++
			if b.KeyEnv != "" {
				backendKeyEnv[normalizeEnvName(b.KeyEnv)] = true
			}
		}
	}
	if enabled == 0 {
		return errors.New("at least one enabled backend required")
	}
	ids = map[string]bool{}
	envs := map[string]bool{}
	for _, cl := range c.Authentication.Clients {
		if !validID(cl.ID) || ids[cl.ID] {
			return errors.New("client IDs must be unique safe identifiers")
		}
		ids[cl.ID] = true
		if !validEnvName(cl.KeyEnv) {
			return fmt.Errorf("client %s: invalid key_env name", cl.ID)
		}
		normalizedKeyEnv := normalizeEnvName(cl.KeyEnv)
		if envs[normalizedKeyEnv] {
			return errors.New("clients require distinct key_env names")
		}
		envs[normalizedKeyEnv] = true
		if cl.RateLimit != nil && !validRate(*cl.RateLimit) {
			return fmt.Errorf("client %s: invalid rate_limit", cl.ID)
		}
		if len(cl.Models) == 0 {
			return fmt.Errorf("client %s: models required; use \"*\" for unrestricted access", cl.ID)
		}
		if backendKeyEnv[normalizedKeyEnv] {
			return fmt.Errorf("client %s: key_env overlaps a backend key_env", cl.ID)
		}
		wildcard := false
		for _, m := range cl.Models {
			if m == "*" {
				wildcard = true
				continue
			}
			if !models[m] {
				return fmt.Errorf("client %s: unknown allowed model", cl.ID)
			}
		}
		if wildcard && len(cl.Models) != 1 {
			return fmt.Errorf("client %s: wildcard model permission must be used alone", cl.ID)
		}
	}
	if c.Authentication.Enabled && len(c.Authentication.Clients) == 0 {
		return errors.New("authentication enabled but no clients configured")
	}
	return nil
}
