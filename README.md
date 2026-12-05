<p align="center">
  <img src="site/assets/logo.svg" alt="Relay logo" width="64" height="64">
</p>

<h1 align="center">Relay</h1>

<p align="center">A lightweight Go gateway for local Ollama inference.</p>

<p align="center">
  <a href="https://github.com/Ankit-x1/relay/actions/workflows/ci.yml"><img src="https://github.com/Ankit-x1/relay/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI status"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue.svg" alt="MIT License"></a>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.26.0-00ADD8?logo=go&logoColor=white" alt="Go 1.26.0">
  <img src="https://img.shields.io/badge/Ollama-local%20inference-black?logo=ollama&logoColor=white" alt="Ollama local inference">
  <img src="https://img.shields.io/badge/Prometheus-metrics-E6522C?logo=prometheus&logoColor=white" alt="Prometheus metrics">
  <img src="https://img.shields.io/badge/Grafana-dashboards-F46800?logo=grafana&logoColor=white" alt="Grafana dashboards">
</p>

Relay is a small Go inference gateway for an existing Ollama server. The example configuration names two models:

- `llama3.1:latest`
- `qwen2.5-coder:latest`

Relay provides an OpenAI-compatible chat-completions endpoint. It does not run an inference engine, alter prompts, implement agents, or download model weights.

**Project site:** [ankit-x1.github.io/relay](https://ankit-x1.github.io/relay/)

**Site source:** `site/`. During the Pages migration, the existing root copy is retained. Set the repository's Pages source to **GitHub Actions**, then manually run **Deploy GitHub Pages** to verify the new source before removing the root copy.

**Setup guides:** [Windows PowerShell](docs/windows-runbook.md) · [Linux/macOS](docs/linux-runbook.md)

Install Go 1.26 or newer, Git, and Ollama. Check the configured model names with `ollama list`; Relay does not download weights. If either default model is missing, install only the missing one:

```text
ollama pull llama3.1:latest
ollama pull qwen2.5-coder:latest
```

## Technology stack

- **Go 1.26+** for the gateway, built on the standard library HTTP server and `httputil.ReverseProxy`.
- **Ollama** for local model inference; Relay does not load or download model weights.
- **Prometheus client library** for metrics and **Prometheus/Grafana** for optional collection and dashboards.
- **YAML v3** for strict startup configuration and **`golang.org/x/time/rate`** for per-client token buckets.
- **HTML, CSS, JavaScript and SVG** for the static project website and visual assets.

## Architecture

```text
Applications
     |
OpenAI-compatible HTTP + SSE
     |
Relay :8080 (one Go binary)
authentication -> per-client token bucket
bounded body reads -> validated inference admission
atomic least-outstanding backend reservation
ReverseProxy -> streaming / cancellation
     |
Ollama :11434 (already installed)

/metrics -> optional Prometheus -> Grafana
```

Models on one Ollama server share its capacity. Routing balances backend servers, not model names. Add a separate backend only when it represents an independently managed server.

## Implemented

- `GET /healthz`, `GET /readyz`, authenticated `GET /v1/models` and `POST /v1/chat/completions`.
- JSON and SSE forwarding through Go's `httputil.ReverseProxy`; request and response bodies are not rewritten.
- Environment-sourced client credentials, hashed at startup, with explicit model permissions.
- Per-client token buckets and nonblocking bounded body and inference admission.
- Atomic backend reservation, health checks, failure thresholds and recovery.
- Request cancellation, response-header and total inference deadlines, graceful shutdown.
- Prometheus metrics and structured completion logs that exclude keys, prompts and response bodies.
- Unit and HTTP integration tests for routing, concurrency, streaming, cancellation, timeouts and shutdown.
- Windows/Ubuntu GitHub Actions workflow, Prometheus configuration and Grafana dashboard.
- Synthetic backend and bounded Go load generator.

## Quick start

### Install with Go

Requires Go 1.26 or newer. Install the Relay executable with:

```sh
go install github.com/Ankit-x1/relay/cmd/relay@latest
```

Make sure Go's binary directory (`GOBIN`, or `GOPATH/bin` when `GOBIN` is unset) is on your `PATH`. The executable does not include Ollama, model weights, or a configuration file.

Download and copy the example configuration. In Linux/macOS:

```sh
curl -fsSLO https://raw.githubusercontent.com/Ankit-x1/relay/main/configs/relay.example.yaml
cp relay.example.yaml relay.local.yaml
```

In Windows PowerShell:

```powershell
Invoke-WebRequest -Uri "https://raw.githubusercontent.com/Ankit-x1/relay/main/configs/relay.example.yaml" -OutFile relay.example.yaml
Copy-Item relay.example.yaml relay.local.yaml
```

Set the `RELAY_API_KEY` environment variable and review the backend/model settings in `relay.local.yaml` before starting:

```sh
relay -config relay.local.yaml
```

Keep the local configuration private and out of version control. The OS-specific setup below includes key generation, validation, building from source, and client verification.

### Windows (PowerShell 5.1+)

Clone the repository and enter its root:

```powershell
git clone https://github.com/Ankit-x1/relay.git
Set-Location relay
go version
ollama list
```

Confirm `ollama list` contains the model names in the example config. Copy the config only if a local copy does not already exist:

```powershell
if (-not (Test-Path "configs\relay.local.yaml")) {
    Copy-Item configs\relay.example.yaml configs\relay.local.yaml
}
$bytes = New-Object byte[] 32
$rng = [System.Security.Cryptography.RandomNumberGenerator]::Create()
try { $rng.GetBytes($bytes) } finally { $rng.Dispose() }
$env:RELAY_API_KEY = [Convert]::ToBase64String($bytes)
if ($env:RELAY_API_KEY.Length -lt 16) { throw "API key is too short." }
go mod download
go run ./cmd/relay -config configs/relay.local.yaml -check-config
if ($LASTEXITCODE -ne 0) { throw "Local configuration check failed." }
go run ./cmd/relay -config configs/relay.synthetic.yaml -check-config
if ($LASTEXITCODE -ne 0) { throw "Synthetic configuration check failed." }
New-Item -ItemType Directory -Force bin | Out-Null
go build -trimpath -o bin/relay.exe ./cmd/relay
```

The synthetic config uses warning-level logging, so a successful `-check-config` may print no success message. The PowerShell checks above explicitly fail if either command exits unsuccessfully.

**Terminal 1 (server):** keep this PowerShell session open. It holds `RELAY_API_KEY`. Launch the client terminal from here so the child inherits the same environment:

```powershell
Start-Process powershell.exe -ArgumentList "-NoExit" -WorkingDirectory $PWD.Path
```

Start Relay in Terminal 1:

```powershell
.\bin\relay.exe -config configs/relay.local.yaml
```

**Terminal 2 (client):** check liveness/readiness and the authenticated model list, then verify both configured models with small real requests:

```powershell
if (-not $env:RELAY_API_KEY) { throw "API key missing in client terminal." }
Write-Host "Client API key inherited successfully."
Invoke-RestMethod http://127.0.0.1:8080/healthz
Invoke-RestMethod http://127.0.0.1:8080/readyz
$headers = @{ Authorization = "Bearer $env:RELAY_API_KEY" }
Invoke-RestMethod http://127.0.0.1:8080/v1/models -Headers $headers
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\verify.ps1
```

For an SSE request, write its JSON body to a UTF-8 file and use `curl.exe` (not the PowerShell `curl` alias):

```powershell
$body = '{"model":"llama3.1:latest","messages":[{"role":"user","content":"Say hello in five words."}],"stream":true,"max_tokens":32}'
$requestFile = Join-Path $env:TEMP "relay-request.json"
[IO.File]::WriteAllText($requestFile, $body, (New-Object System.Text.UTF8Encoding($false)))
try {
    curl.exe -N --max-time 660 http://127.0.0.1:8080/v1/chat/completions `
        -H "Authorization: Bearer $env:RELAY_API_KEY" `
        -H "Content-Type: application/json" --data-binary "@$requestFile"
} finally {
    Remove-Item $requestFile -Force
}
```

Metrics are available on the local listener:

```powershell
curl.exe -s http://127.0.0.1:8080/metrics | Select-String '^relay_'
```

For a quick operational check, inspect `relay_requests_total`, `relay_requests_in_flight`, `relay_backend_health`, `relay_backend_active_requests`, `relay_backend_errors_total`, and `relay_stream_disconnects_total`. In-flight and active-request values should return to zero after requests finish.

Press Ctrl+C once in the Relay terminal for graceful shutdown; a second interrupt uses the OS default termination behavior.

Cross-build Windows and Linux amd64 binaries from PowerShell:

```powershell
New-Item -ItemType Directory -Force bin | Out-Null
$oldCGO = $env:CGO_ENABLED
$oldGOARCH = $env:GOARCH
$oldGOOS = $env:GOOS
try {
    $env:CGO_ENABLED = "0"
    $env:GOARCH = "amd64"
    $env:GOOS = "linux"
    go build -trimpath -o bin/relay-linux-amd64 ./cmd/relay
    $env:GOOS = "windows"
    go build -trimpath -o bin/relay-windows-amd64.exe ./cmd/relay
} finally {
    $env:CGO_ENABLED = $oldCGO
    $env:GOARCH = $oldGOARCH
    $env:GOOS = $oldGOOS
}
```

### Linux/macOS (bash)

Clone the repository, then check `ollama list` for the model names configured in `configs/relay.example.yaml`:

```bash
set -e
git clone https://github.com/Ankit-x1/relay.git
cd relay
go version
ollama list
if [ ! -f configs/relay.local.yaml ]; then cp configs/relay.example.yaml configs/relay.local.yaml; fi
export RELAY_API_KEY="$(openssl rand -base64 32)"
go mod download
go run ./cmd/relay -config configs/relay.local.yaml -check-config
go run ./cmd/relay -config configs/relay.synthetic.yaml -check-config
mkdir -p bin
go build -trimpath -o bin/relay ./cmd/relay
./bin/relay -config configs/relay.local.yaml &
relay_pid=$!
```

The synthetic config uses warning-level logging, so a successful `-check-config` may print no success message; check the command's exit code.

In the same shell, check the endpoints and model list, then send a non-streaming request:

```bash
curl -sS http://127.0.0.1:8080/healthz
curl -sS http://127.0.0.1:8080/readyz
curl -sS -H "Authorization: Bearer $RELAY_API_KEY" http://127.0.0.1:8080/v1/models
curl -sS http://127.0.0.1:8080/v1/chat/completions \
  -H "Authorization: Bearer $RELAY_API_KEY" -H "Content-Type: application/json" \
  -d '{"model":"llama3.1:latest","messages":[{"role":"user","content":"Say hello in five words."}],"stream":false,"max_tokens":32}'
```

For SSE, use `"stream":true` and `curl -N`; a complete stream ends with `data: [DONE]`. Metrics are at `http://127.0.0.1:8080/metrics`:

```bash
curl -sS -N http://127.0.0.1:8080/v1/chat/completions \
  -H "Authorization: Bearer $RELAY_API_KEY" -H "Content-Type: application/json" \
  -d '{"model":"llama3.1:latest","messages":[{"role":"user","content":"Say hello in five words."}],"stream":true,"max_tokens":32}'
curl -sS http://127.0.0.1:8080/metrics | grep '^relay_'
```

Stop Relay gracefully with `kill -TERM "$relay_pid"` and wait for it with `wait "$relay_pid"`. SIGINT from Ctrl+C also initiates graceful shutdown.

Cross-build both amd64 targets:

```bash
mkdir -p bin
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o bin/relay-linux-amd64 ./cmd/relay
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o bin/relay-windows-amd64.exe ./cmd/relay
```

## Using different models

Edit both the client's `authentication.clients[].models` permissions and an enabled backend's `backends[].models` in `configs/relay.local.yaml`. Names must match `ollama list`. Configuration accepts letters, digits, `-`, `_`, `.`, and `:` in model identifiers; identifiers containing `/` are rejected.

## API contract

| Endpoint                      | Authentication | Behavior                                                            |
| ----------------------------- | -------------- | ------------------------------------------------------------------- |
| `GET /healthz`              | No             | Process liveness                                                    |
| `GET /readyz`               | No             | Ready when not draining and at least one enabled backend is healthy |
| `GET /metrics`              | No             | Prometheus and Go/process metrics                                   |
| `GET /v1/models`            | Yes            | Configured models filtered by client permission                     |
| `POST /v1/chat/completions` | Yes            | JSON or SSE chat completion forwarding                              |

Gateway errors use an OpenAI-style `error` object. Upstream status codes and bodies are normally passed through unchanged. Redirects are rejected. Once response headers are committed, a stream cannot be replaced with a JSON error or retried.

Compatibility is scoped to chat completions and model listing, not the full OpenAI API. No CORS policy is enabled.

## Repository map

```text
cmd/relay/             executable and OS-specific shutdown signals
cmd/mock-backend/      synthetic HTTP/SSE backend
cmd/relay-load/        bounded HTTP/SSE load driver
internal/config/       YAML defaults and validation
internal/auth/         environment credentials and model permissions
internal/limiter/      per-client token buckets
internal/backend/      backend membership, health and reservations
internal/proxy/        reverse proxy and upstream transport
internal/gateway/      HTTP contract, admission and request lifecycle
internal/metrics/      Prometheus collectors
configs/               Ollama and synthetic examples
scripts/               real-model verification script
examples/              optional Python HTTP client
tests/integration/     local HTTP integration tests
deployments/            optional Prometheus and Grafana files
site/                   static project website and GitHub Pages source
docs/                   runbooks, configuration, operations and benchmarks
.github/workflows/      GitHub Actions workflow configuration
```

## Development

Run these commands from the repository root. Tests use local HTTP fixtures and do not require Ollama.

PowerShell:

```powershell
gofmt -w cmd internal tests
go mod download
go mod verify
go vet ./...
go test ./... -count=1 -timeout=120s
go test -race ./... -count=1 -timeout=180s
go run honnef.co/go/tools/cmd/staticcheck@latest ./...
go run golang.org/x/vuln/cmd/govulncheck@latest ./...
```

Bash:

```bash
set -e
gofmt -w cmd internal tests
go mod download
go mod verify
go vet ./...
go test ./... -count=1 -timeout=120s
go test -race ./... -count=1 -timeout=180s
go run honnef.co/go/tools/cmd/staticcheck@latest ./...
go run golang.org/x/vuln/cmd/govulncheck@latest ./...
```

The workflow configuration in `.github/workflows/ci.yml` defines Windows/Ubuntu tests, Ubuntu race and static-analysis jobs, vulnerability scanning, and cross-build artifacts. This documents the workflow configuration, not a remote Actions result. Makefile targets are optional Linux/macOS conveniences; Go commands above do not require Make.

For a synthetic gateway transport check, use three separate terminals: start the mock backend, then Relay, then the load driver. Set the same `RELAY_API_KEY` in the Relay and load-driver terminals. This does not run model inference; see [benchmark methodology](docs/benchmarks.md) before increasing concurrency.

Terminal 1 (mock backend):

```sh
go run ./cmd/mock-backend -addr 127.0.0.1:18081 -events 10 -delay 20ms
```

Terminal 2 (Relay):

```sh
go run ./cmd/relay -config configs/relay.synthetic.yaml
```

Terminal 3 (load driver):

```sh
go run ./cmd/relay-load -n 100 -c 10
```

## Security

Client API keys are read from configured environment variables at startup. Relay stores SHA-256 digests in memory and compares presented key digests using a constant-time comparison; the raw client key is not written to configuration or logs. Keep the key private, use a distinct high-entropy key per client, and keep the default listener on loopback unless network access is deliberately secured. See [SECURITY.md](SECURITY.md) for vulnerability reporting.

## Limitations

- The example binds to loopback. Keep the listener private: `/metrics`, `/healthz`, and `/readyz` are unauthenticated on the API listener.
- Non-streaming inference may return no upstream headers until generation finishes. The shipped example sets `response_header_timeout` to 10 minutes, equal to `request_timeout`; ensure this covers the slowest generation or use `stream: true` for long outputs.
- Request bodies use a separate bounded permit pool, capped at `min(1 GiB / max_request_bytes, max(128, max_in_flight))`, held for each request's lifetime. Slow uploads do not consume inference slots, but authenticated slow-upload traffic can occupy all body permits until `read_timeout`.
- Model identifiers allow only letters, digits, `-`, `_`, `.`, and `:`. Names containing `/`, such as `hf.co/...`, fail configuration validation.
- An unauthorized client can distinguish an unknown model (404) from a configured model it is not permitted to use (403).
- Upstream Ollama errors, including a runner failure status such as 500, are passed through unchanged; Relay logs the request status and outcome, not the upstream error body.

The gateway has process-local state and no hot reload. Health checks establish service reachability, not model installation or GPU availability. There are no automatic inference retries or token counts inferred from SSE chunks. No performance, security-audit, or production-readiness claim is made here.

## Contributing

Contributions should preserve Relay's narrow gateway role and behavior contracts. See [CONTRIBUTING.md](CONTRIBUTING.md) for the local validation commands and contribution guidelines.

## License

[MIT](LICENSE). Model weights and dependency licenses are separate; no model weights are included.
