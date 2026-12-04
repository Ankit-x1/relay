# Operations

## Endpoints and exposure

Default `127.0.0.1:8080` is intentional. API keys authenticate chat/model endpoints only. `/metrics`, `/healthz`, `/readyz` have no authentication. Never expose plain HTTP bearer auth or telemetry publicly. Use TLS termination, network ACLs and separate operational path restrictions for a remote deployment. Forwarded headers are intentionally stripped and never trusted for identity.

## Ollama capacity

Both configured models share one process/server. Least-outstanding routing cannot improve capacity with just one backend. Ollama controls loading, GPU slots, queueing and memory. Keep concurrency small initially. A `/` health 200 confirms service reachability, not presence of either model. An upstream 404/500 is forwarded, not retried or silently converted into model health.

To add an actual replica, start a second independent Ollama server with its own address/resources/model availability, then add a second backend entry in local YAML. The same two models may be listed on both; selection and reservation are atomic. A separate process on the same GPU is not necessarily independent capacity. Do not start extra instances just for appearance.

## Lifecycle

Use native binary Ctrl+C on Windows. On Unix SIGTERM also triggers the same drain path. New requests are rejected while draining; existing streams can finish within the grace window. At expiration, request contexts and sockets are canceled/closed. A second interrupt terminates immediately. Operational readiness means any healthy enabled backend, not every model or spare admission capacity.

No hot reload or persistence. Restart after changing YAML or environment; restarting resets buckets and transient health. Preserve local config separately when replacing a binary. Use a process supervisor/service manager only when you need unattended operation; forced process kills cannot drain.

## Telemetry and privacy

Only configured identities and safe configured model/backend names reach completion logs. Request IDs are generated server-side. Error bodies from trusted backends may contain backend diagnostics; Relay forwards them to the authorized caller but never logs their bodies. Add redaction at the backend too if needed.

A committed 200 is not proof a stream finished. Inspect abort/cancel outcomes, disconnect counts and client `[DONE]` verification. First body byte is not first generated token, and upstream body Read timings are not exact SSE/token timing. Some Go process metrics are OS-dependent. Empty time-series at startup can mean no observations yet, not broken collection.

## Future extensions

Add tracing only after deciding propagation trust, attribute cardinality and prompt privacy. Add retries only with demonstrably safe replay/commit semantics and explicit budgets; POST may consume compute even before a response. Redis belongs only with multi-instance shared quotas. Do not add Kubernetes, databases or Kafka for this single-binary deployment.
