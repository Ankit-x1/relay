# Linux/macOS runbook

## Prerequisites

Install Go 1.26 or newer, Git, and Ollama. From the repository root, confirm `ollama list` includes each model configured for the local backend. Relay does not download model weights.

## Configuration and API key

Create a local config only when one does not already exist. Generate the key in the shell that will run Relay:

```bash
if [ ! -f configs/relay.local.yaml ]; then cp configs/relay.example.yaml configs/relay.local.yaml; fi
export RELAY_API_KEY="$(openssl rand -base64 32)"
```

Keep the key in the environment; do not put it in YAML, `.env`, or shell output. Relay does not load `.env` files.

## Validate, build and run

```bash
go run ./cmd/relay -config configs/relay.local.yaml -check-config
mkdir -p bin
go build -trimpath -o bin/relay ./cmd/relay
./bin/relay -config configs/relay.local.yaml &
relay_pid=$!
```

The check validates configuration and required environment variables; it does not contact Ollama or check installed models. Relay listens on loopback by default. Keep the same environment in the client shell, or export the same key there.

## Verify

```bash
curl -sS http://127.0.0.1:8080/healthz
curl -sS http://127.0.0.1:8080/readyz
curl -sS -H "Authorization: Bearer $RELAY_API_KEY" http://127.0.0.1:8080/v1/models
curl -sS http://127.0.0.1:8080/v1/chat/completions \
  -H "Authorization: Bearer $RELAY_API_KEY" -H "Content-Type: application/json" \
  -d '{"model":"llama3.1:latest","messages":[{"role":"user","content":"Say hello in five words."}],"stream":false,"max_tokens":32}'
```

For SSE, set `"stream":true` and use `curl -N`; a complete stream ends with `data: [DONE]`:

```bash
curl -sS -N http://127.0.0.1:8080/v1/chat/completions \
  -H "Authorization: Bearer $RELAY_API_KEY" -H "Content-Type: application/json" \
  -d '{"model":"llama3.1:latest","messages":[{"role":"user","content":"Say hello in five words."}],"stream":true,"max_tokens":32}'
curl -sS http://127.0.0.1:8080/metrics | grep '^relay_'
```

The shipped example sets `response_header_timeout` to 10 minutes, equal to `request_timeout`. Non-streaming generations may not return headers until generation finishes; use streaming for long outputs.

## Failure tests

### Authentication and methods

```bash
curl -sS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8080/v1/models
curl -sS -o /dev/null -w '%{http_code}\n' -X POST http://127.0.0.1:8080/healthz
```

Expected: 401 without a key and 405 for the wrong method.

### Rate limit

Stop Relay and temporarily set the local `rate_limit` to `requests_per_second: 0.01` and `burst: 1`. Restart, then issue two authenticated model-list requests:

```bash
curl -sS -o /dev/null -w '%{http_code}\n' -H "Authorization: Bearer $RELAY_API_KEY" http://127.0.0.1:8080/v1/models
curl -sS -o /dev/null -w '%{http_code}\n' -H "Authorization: Bearer $RELAY_API_KEY" http://127.0.0.1:8080/v1/models
```

With a fresh bucket, expect 200 followed by 429. Restore the original limit and restart.

### Backend failure and recovery

Stop Ollama while Relay is running. `/healthz` remains 200. After three failed probes (about 30 seconds with the example interval, plus probe handling), `/readyz` becomes 503 and valid chat requests receive 503 `backend_unavailable`. Start Ollama and wait for a successful probe; readiness should recover. These are procedures, not results asserted here.

### Client cancellation

Take a baseline for the disconnect counter, issue a deliberately short streamed request, then compare the counter:

```bash
before=$(curl -sS http://127.0.0.1:8080/metrics | awk '$1 == "relay_stream_disconnects_total" {print $2}')
curl -sS -N --max-time 1 http://127.0.0.1:8080/v1/chat/completions \
  -H "Authorization: Bearer $RELAY_API_KEY" -H "Content-Type: application/json" \
  -d '{"model":"llama3.1:latest","messages":[{"role":"user","content":"Write a long answer."}],"stream":true,"max_tokens":1024}' \
  -o /dev/null
after=$(curl -sS http://127.0.0.1:8080/metrics | awk '$1 == "relay_stream_disconnects_total" {print $2}')
printf 'disconnects before=%s after=%s\n' "$before" "$after"
test "$after" -gt "$before"
```

Curl timing out is expected for this cancellation procedure. If the completion ends within one second, raise `max_tokens` or reduce `--max-time`. Model residency after cancellation is not proof generation remains active.

### Graceful and forced shutdown

With Relay running in the background as above, start an SSE request from another terminal and signal the process:

```bash
kill -TERM "$relay_pid"
wait "$relay_pid"
```

SIGTERM and SIGINT both trigger graceful shutdown on Unix-like systems; Ctrl+C sends SIGINT in an interactive terminal. For the forced path, set `shutdown_timeout: "2s"`, restart Relay, keep a longer stream active and send SIGTERM. After the grace period, active requests are canceled. A second interrupt uses the OS default termination behavior.

### Inference capacity

Set `max_in_flight: 1` in the local config, restart Relay, and start a long chat stream in another terminal. While it is active, send a second authenticated chat request. The second request should receive 503 `gateway_overloaded` rather than wait in a queue.

## Optional monitoring

Metrics are available without Prometheus at `/metrics`. For Prometheus, use `deployments/prometheus/prometheus.yml`; for Grafana, import `deployments/grafana/dashboards/relay.json`. Keep the listener and telemetry private. See [operations](operations.md) for network exposure notes.

## Optional synthetic load

Synthetic load checks gateway transport, not model performance. In separate terminals, run the mock backend and Relay with the synthetic config:

```bash
go run ./cmd/mock-backend -addr 127.0.0.1:18081 -events 10 -delay 20ms
go run ./cmd/relay -config configs/relay.synthetic.yaml
go run ./cmd/relay-load -n 100 -c 10
```

Use the same `RELAY_API_KEY` in the Relay and load-generator environments. See [benchmark methodology](benchmarks.md); do not send synthetic load to real models.

## Troubleshooting

| Symptom | Check |
|---|---|
| Config check reports a missing key | Export `RELAY_API_KEY` in the shell that starts Relay. |
| Client request returns 401 | Ensure the client has the same key as the server. |
| Readiness is 503 | Check Ollama directly, backend settings and health-probe recovery. |
| Chat returns `backend_unavailable` | Confirm Ollama is running and the configured model is installed. |
| Chat returns `gateway_overloaded` | Inference capacity is occupied; reduce concurrency or adjust the limit based on measured capacity. |
| Chat returns 429 | Allow the client token bucket to refill; authenticated model-list requests also use it. |
| Stream appears buffered | Use `curl -N`; check the backend and any intermediary buffering. |
| Stream ends early | Check client cancellation, deadlines, backend failure and Relay logs. |
| Port 8080 is occupied | Inspect the listener before starting another Relay process. |
| `-race` cannot run | Use a supported CGO environment; the configured Ubuntu workflow runs the race suite. |
