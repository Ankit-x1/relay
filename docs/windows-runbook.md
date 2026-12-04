# Windows runbook

## Prerequisites

Install Go 1.26 or newer, Git, and Ollama. From the repository root, confirm `ollama list` includes each model configured for the local backend. Relay does not download model weights.

## Configuration and API key

Create a local config only if one does not already exist:

```powershell
if (-not (Test-Path "configs\relay.local.yaml")) {
    Copy-Item configs\relay.example.yaml configs\relay.local.yaml
}
```

Generate the key in the terminal that will start Relay:

```powershell
$bytes = New-Object byte[] 32
$rng = [System.Security.Cryptography.RandomNumberGenerator]::Create()
try { $rng.GetBytes($bytes) } finally { $rng.Dispose() }
$env:RELAY_API_KEY = [Convert]::ToBase64String($bytes)
```

Launch a child client terminal from that same terminal so it inherits the key:

```powershell
Start-Process powershell.exe -ArgumentList "-NoExit" -WorkingDirectory $PWD.Path
```

The local config is ignored by Git. Relay reads credentials from environment variables, not from `.env` files.

## Validate, build and run

In the configured server terminal:

```powershell
go run ./cmd/relay -config configs/relay.local.yaml -check-config
New-Item -ItemType Directory -Force bin | Out-Null
go build -trimpath -o bin/relay.exe ./cmd/relay
.\bin\relay.exe -config configs/relay.local.yaml
```

The check validates configuration and required environment variables; it does not contact Ollama or check installed models. Relay listens on loopback by default. Readiness may be 503 until a health probe succeeds.

## Verify

In the child client terminal:

```powershell
Invoke-RestMethod http://127.0.0.1:8080/healthz
Invoke-RestMethod http://127.0.0.1:8080/readyz
$headers = @{ Authorization = "Bearer $env:RELAY_API_KEY" }
Invoke-RestMethod http://127.0.0.1:8080/v1/models -Headers $headers
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\verify.ps1
```

The script sends non-streaming and SSE requests for the two default model names. For other configured models, pass `-Models @("model-name:tag")`. Long non-streaming generations can wait until completion before upstream headers arrive. The example uses a 10-minute response-header timeout equal to the total request timeout; use SSE for long outputs.

For manual live SSE, send UTF-8 JSON using `curl.exe`, not the PowerShell `curl` alias:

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

## Failure tests

### Authentication and methods

```powershell
curl.exe -s -o NUL -w "%{http_code}\n" http://127.0.0.1:8080/v1/models
curl.exe -s -o NUL -w "%{http_code}\n" -X POST http://127.0.0.1:8080/healthz
```

Expected: 401 without a key and 405 for the wrong method.

### Rate limit

Stop Relay and temporarily set the local `rate_limit` to `requests_per_second: 0.01` and `burst: 1`. Restart, then issue two authenticated model-list requests:

```powershell
curl.exe -s -o NUL -w "%{http_code}\n" -H "Authorization: Bearer $env:RELAY_API_KEY" http://127.0.0.1:8080/v1/models
curl.exe -s -o NUL -w "%{http_code}\n" -H "Authorization: Bearer $env:RELAY_API_KEY" http://127.0.0.1:8080/v1/models
```

With a fresh bucket, expect 200 followed by 429. Restore the original limit and restart.

### Backend failure and recovery

Stop Ollama while Relay is running. `/healthz` remains 200; after three failed probes, `/readyz` becomes 503 and valid chat requests receive 503 `backend_unavailable`. Start Ollama again and wait for a successful probe; readiness should recover. These are manual procedures, not results asserted here.

### Client cancellation

Start a long SSE request using the command above, then press Ctrl+C in the client terminal. Inspect the disconnect counter and active backend requests:

```powershell
(Invoke-WebRequest http://127.0.0.1:8080/metrics -UseBasicParsing).Content |
    Select-String "relay_backend_active_requests|relay_stream_disconnects_total"
```

If generation finishes before cancellation, increase `max_tokens` and retry. A model remaining resident in Ollama is not proof that generation is still active.

### Graceful and forced shutdown

For graceful shutdown, press Ctrl+C once in the Relay terminal while a stream is active. The server drains within `shutdown_timeout`; a second interrupt uses the OS default termination behavior. For the forced path, set `shutdown_timeout: "2s"`, restart Relay, and interrupt during a longer stream. Restore the normal timeout afterward.

Windows delivers the interrupt signal to Relay for Ctrl+C; the Windows build does not register SIGTERM as a shutdown signal.

### Inference capacity

With `max_in_flight: 1`, start a long active chat stream, then submit another authenticated chat request. The second request should receive 503 `gateway_overloaded` rather than wait in a queue.

## Optional monitoring

Metrics are available without Prometheus:

```powershell
curl.exe -s http://127.0.0.1:8080/metrics | Select-String '^relay_'
```

For Prometheus, use `deployments/prometheus/prometheus.yml`; for Grafana, import `deployments/grafana/dashboards/relay.json`. Keep the listener and telemetry private. See [operations](operations.md) for network exposure notes.

## Optional synthetic load

Synthetic load checks gateway transport, not model performance. Follow [benchmark methodology](benchmarks.md) and use `configs/relay.synthetic.yaml` with `cmd/mock-backend` and `cmd/relay-load`. Do not send synthetic load to real models.

CI configuration lives in [`.github/workflows/`](../.github/workflows/).
The workflow file does not establish that a remote Actions run completed successfully.

## Troubleshooting

| Symptom | Check |
|---|---|
| Config check reports a missing key | Set `RELAY_API_KEY` in the server terminal before startup. |
| Client request returns 401 | Ensure the client terminal inherited the same key as the server. |
| Readiness is 503 | Check Ollama directly, enabled backend settings, and health-probe recovery. |
| Chat returns `backend_unavailable` | Confirm Ollama is running and the configured model is installed. |
| Chat returns `gateway_overloaded` | Inference capacity is occupied; reduce concurrency or adjust the limit based on measured capacity. |
| Chat returns 429 | Allow the client token bucket to refill; authenticated model-list requests also use it. |
| Stream appears buffered | Use `curl.exe -N`; check the backend and any intermediary buffering. |
| Stream ends early | Check client cancellation, deadlines, backend failure and the Relay logs. |
| Port 8080 is occupied | Inspect the listener before starting another Relay process. |
| `-race` cannot run | Use a supported CGO compiler or run the race suite in the configured Ubuntu workflow. |
