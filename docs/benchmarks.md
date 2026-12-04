# Reproducible measurement, not assumed performance

The included `relay-load` is a bounded **closed-loop HTTP/SSE driver**. Workers start a new request when their preceding request completes. It is not an arrival-rate simulator and can hide coordinated-omission effects. Use k6 later for controlled arrival-rate experiments if needed; no extra load tool is required for this project.

## Rules

1. Separate synthetic gateway transport tests from real Ollama/model inference. Never label fake SSE traffic as model throughput.
2. Record hardware/OS, exact model IDs, model warm state, Go/Ollama versions, code commit, config, prompts/max_tokens and commands.
3. Measure direct backend and proxied paths at the same concurrency and behavior. Repeat runs; alternate order to reduce drift.
4. Exclude build/startup from timings; compile first. Keep metrics/logging settings constant. Use a separate machine for the load generator where possible; shared-host CPU is interference.
5. Report errors/status distribution alongside successful-stream percentiles. `relay-load` excludes failed/truncated responses from latency percentiles and exits nonzero on failures. A lower latency obtained by rejecting work is not better service.
6. First body byte is not first generated token; read gaps are not exact SSE-event timing. No tokens/s inferred from chunks. Relay does not parse usage metadata; collect that from the backend if needed.
7. Do not subtract independent p99 values and call the difference exact per-request overhead. A proxy adds different scheduling/connection effects. Describe the comparison and uncertainty honestly.

## Build tools (PowerShell)

```powershell
New-Item -ItemType Directory -Force bin, reports | Out-Null
go build -trimpath -o bin/relay.exe ./cmd/relay
go build -trimpath -o bin/mock-backend.exe ./cmd/mock-backend
go build -trimpath -o bin/relay-load.exe ./cmd/relay-load
```

`RELAY_API_KEY` must be set identically in server/client environments; see docs/windows-runbook.md for inherited child terminals. Reports are ignored by Git until deliberately selected/anonymized.

## Synthetic: isolate gateway transport

1. Start `bin/mock-backend.exe -addr 127.0.0.1:18081 -events 10 -delay 20ms`.
2. Start `bin/relay.exe -config configs/relay.synthetic.yaml` (port 8080; no real-config Relay can also own that port).
3. Ensure `/readyz` is 200.
4. Run a warm-up of 100 requests, then measured direct/proxied runs:

```powershell
.\bin\relay-load.exe -n 100 -c 10
.\bin\relay-load.exe -url http://127.0.0.1:18081/v1/chat/completions -no-auth -n 1000 -c 50 |
    Out-File -Encoding utf8 reports/synthetic-direct-c50.json
.\bin\relay-load.exe -n 1000 -c 50 -model llama3.1:latest |
    Out-File -Encoding utf8 reports/synthetic-relay-c50.json
```

Repeat at `-c 1`, 10, 50, 100 and record error rates. The synthetic config admits 128 concurrent inference requests; raising concurrency above this intentionally tests overload, not unconstrained throughput. Transport itself caps 128 connections per origin. Thousands of client attempts will be rejected or compete for capacity, by design. Do not claim thousands of simultaneously admitted streams without deliberately changing/testing these bounds and measuring the resource effect.

The mock backend sends deterministic fixed strings and observes request cancellation. It loads **no model**, despite using the two model IDs in the request envelope. `n` is capped at 1,000,000 and concurrency at 10,000; percentile samples use O(n) memory in the load tool (not in the gateway). Avoid extreme values on your laptop.

## Real Ollama: separate model latency

Use `configs/relay.local.yaml`, not the synthetic config. Warm up the selected model first via direct and Relay requests. Use concurrency 1 initially; model residency and available memory affect results.

```powershell
.\bin\relay-load.exe -url http://127.0.0.1:11434/v1/chat/completions -no-auth `
    -model llama3.1:latest -n 3 -c 1 -timeout 11m |
    Out-File -Encoding utf8 reports/real-llama-direct.json
.\bin\relay-load.exe -model llama3.1:latest -n 3 -c 1 -timeout 11m |
    Out-File -Encoding utf8 reports/real-llama-relay.json
```

Repeat with `qwen2.5-coder:latest` and separate files, then repeat enough times for meaningful percentiles. Three requests is a smoke measurement, **not a credible p99 sample**. Requests use the same fixed prompt, `max_tokens: 64` and SSE. Model sampling is not forced deterministic; report that source of variation. Choose larger runs only after considering compute time, rate limits and queueing. Treat gateway and model-generation costs as separate measurements; do not infer one from the other.

## CPU, RSS, goroutines, per-connection memory

Use Prometheus/Grafana for time-aligned process CPU, RSS and goroutine samples while testing. On Windows, additionally inspect Task Manager or:

```powershell
Get-Process relay | Select-Object Id, CPU, WorkingSet64, PrivateMemorySize64, Threads
```

`CPU` is cumulative CPU time, not instantaneous percent. Measure deltas over a known wall interval and account for core count. RSS has allocator/runtime caches; it need not return exactly to the initial value after traffic. Estimate incremental memory per **admitted active** connection from stable repeated plateaus with baseline subtraction, not process RSS divided by arbitrary request count.

For lifecycle evidence, repeat cancel/failure/health cycles, let connections settle, then compare goroutines and active counts. Zero active requests is a counter invariant, not proof of zero goroutine leaks. Use profiles/stacks if a persistent growing worker count appears; do not claim "0 leaked workers" from one snapshot.


## Reporting

Record raw reports, commands, environment details and failure observations alongside any measurements. Do not publish performance conclusions without reproducible evidence; this document contains methodology, not measured results.
