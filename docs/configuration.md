# Configuration reference

Relay reads one YAML document at startup, defaults to `configs/relay.example.yaml`, and rejects unknown keys. Use `-config configs/relay.local.yaml` for your own file. No hot reload, `.env` autoload, `${VAR}` interpolation or implicit model discovery. Environment variables hold credentials only.

```powershell
go run ./cmd/relay -config configs/relay.local.yaml -check-config
```

`-check-config` checks schema plus required client/backend env variables. It does NOT contact Ollama, verify installed model weights or open the gateway port. A stopped backend does not stop the gateway process starting; readiness stays false until a health check succeeds.

## server

| Key | Default | Meaning |
|---|---|---|
| host | `127.0.0.1` | IP or `localhost`; `0.0.0.0` exposes all interfaces |
| port | 8080 | 1–65535 |
| read_header_timeout | `5s` | Incoming header deadline |
| read_timeout | `30s` | Incoming headers + JSON body, not model generation |
| idle_timeout | `120s` | Keep-alive between requests, not SSE event silence |
| shutdown_timeout | `30s` | Grace period before force-canceling active requests |
| request_timeout | `10m` | Full upstream request lifetime after backend reservation; downstream absolute write deadline adds 1 s grace |
| response_header_timeout | `2m` | Wait for upstream headers, including model loading/queueing; non-streaming inference may not send headers until generation finishes |
| max_request_bytes | 1048576 | 1–67108864; raw JSON buffer maximum |
| max_in_flight | 128 | 1–100000; inference admission cap after request validation, no waiting queue |

The shipped **Ollama example overrides max_in_flight to 1** for conservative local inference. The synthetic example uses 128. Larger values increase possible memory and backend pressure; they do not make a GPU faster. The hard upstream connection cap is 128 per origin. Choose concurrency based on actual capacity.

Request bodies are separately admitted with a nonblocking cap of `min(1 GiB / max_request_bytes, max(128, max_in_flight))`. That permit remains held for the request lifetime because the parsed request body stays buffered during inference. Slow uploads therefore do not consume inference slots, while total admitted request-body buffers remain bounded; requests exceeding either cap receive 503 without waiting in an internal queue.

All durations use Go duration syntax (`500ms`, `30s`, `10m`) and must be positive. Zero does not mean unlimited. The global server WriteTimeout is intentionally absent. No per-event idle timeout is implemented.

The Ollama example sets `response_header_timeout` equal to `request_timeout` (10 minutes), so long non-streaming generations are not cut off by a shorter header wait. The timeout must not exceed `request_timeout`. Prefer `stream: true` for long generations when clients can consume SSE, so output begins before generation completes.

## authentication

`enabled` defaults to true. At least one client is required when true. Each client has:

- `id`: unique safe identifier, <=128 chars, letters/digits plus `-_.:`.
- `key_env`: distinct environment variable name whose value is a high-entropy key (>=16 chars, no whitespace). Equal secrets across different clients are rejected.
- `models`: required exact configured IDs. Use `["*"]` for an explicitly unrestricted client. Empty or omitted lists are rejected. Only enabled backends define valid model IDs.
- `rate_limit`: optional full `{requests_per_second, burst}` override; both must be positive. Omitted uses global rate settings.

When authentication is disabled, all callers share `anonymous` and the global limiter. Client entries do not create independent anonymous buckets. For local use only. Client secrets are converted to SHA-256 digests; no key values belong in YAML.

```yaml
authentication:
  enabled: true
  clients:
    - id: coding-app
      key_env: RELAY_CODING_KEY
      models: ["qwen2.5-coder:latest"]
      rate_limit:
        requests_per_second: 2
        burst: 4
    - id: general-app
      key_env: RELAY_GENERAL_KEY
      models: ["llama3.1:latest"]
```

Set both environment variables before starting; keys must differ. Authenticated `/v1/models` also consumes a rate-limit token. Rate limiting counts requests, not generated tokens or simultaneous inference. No Retry-After estimate is promised.

## rate_limit

Default `requests_per_second: 5`, `burst: 10`. Both positive and <=1,000,000; rate may be fractional. Buckets start full and refill continuously, with per-client concurrent safety. Limits reset at restart and are not shared across gateway processes.

## backends

At least one enabled entry is required. IDs must be unique safe identifiers (same rules as clients). Each entry:

| Key | Required/default | Meaning |
|---|---|---|
| id | Required | Operator-selected identity |
| url | Required | HTTP(S) origin only, e.g. `http://127.0.0.1:11434` — **do not append /v1** |
| models | Required nonempty | Exact IDs passed unchanged to the backend |
| enabled | Default false | Explicitly enable a backend |
| health_path | `/` | Absolute path only, no query/fragment/host |
| key_env | Optional | Separate backend bearer credential; required in env when configured on an enabled backend |

URLs cannot include username/password, non-root base paths, query strings, fragments or invalid ports. Use IPv6 brackets where appropriate. No caller-specified upstream URLs. All entries are validated, including disabled ones; only enabled entries resolve credentials and participate in health/routing.

One Ollama instance serves both model IDs. To test actual balancing, start an independent second Ollama instance with its own port/resources and add a backend pointing to it. Do not duplicate the same URL under different IDs to pretend there are two servers. Model installation remains your responsibility.

## routing, health and logging

- `routing.strategy`: only `least_outstanding` (default); minimum active compatible healthy requests, rotating ties.
- `health.interval`: `10s`, one sequential worker probes all enabled backends immediately and after ticks.
- `health.timeout`: `3s` per probe.
- `health.failure_threshold`: `3`; first successful check marks healthy, three consecutive failed checks eject, one success recovers. Counts saturate at the threshold.
- `logging.level`: `debug`, `info` (default), `warn`, `error`.
- `logging.format`: `json` (default) or `text`.

No explicit metrics config: `/metrics` is on the same listener and must be isolated externally for non-loopback deployments. No automatic retries, circuit-breaker config, TLS config, tracing, distributed quotas or reload options are accepted.
