# Relay v1 technical specification

Status: implemented baseline; extend only with tested changes. Module: `github.com/Ankit-x1/relay`.

## 1. Problem and goals

Applications need a stable, authenticated HTTP endpoint in front of independently managed local inference. Relay owns HTTP control and operational visibility; Ollama owns model loading, KV cache, scheduling and token generation. Python remains the home for ML experimentation.

Goals: correct streaming, cancellation, bounded resource use, safe concurrency, understandable failure behavior, native Windows operation, small dependency surface and reproducible tests. Initial configured model IDs are exactly `llama3.1:latest` and `qwen2.5-coder:latest`.

Non-goals: inference engines, prompt templates, agents, persistent accounts, token billing, Redis, Kafka, Kubernetes, microservices, consensus, dashboards inside Relay, or arbitrary OpenAI API coverage. OpenTelemetry, hot reload and retries are deferred rather than incomplete hidden features.

## 2. Topology and contracts

A single process hosts all routes. Default trusted backend is Ollama `http://127.0.0.1:11434`. Backend membership/model sets are immutable after startup. Mutable health and reservations are guarded by a registry mutex.

| Package | Contract |
|---|---|
| config | Load one YAML document, reject unknown fields, apply defaults, validate values; no environment expansion |
| auth | Resolve configured environment keys at startup; retain digests, immutable identities and permissions; authenticate one bearer header |
| limiter | Immutable configured identity map; concurrent token buckets; unknown identities rejected |
| backend | Own model membership, health state, active counts, last health success and consecutive failures |
| proxy | Forward one attempt to trusted target; preserve request context and body; never select/retry a backend |
| gateway | Own HTTP validation, auth, admission, deadlines, cleanup, status accounting and request logs |
| metrics | Own per-instance Prometheus collectors; no global registry mutations |
| cmd/relay | Wire dependencies; own listener, signals, health worker and shutdown |

Interfaces are not introduced for hypothetical plugin systems. Tests inject real local HTTP backends, a getenv function, and log writers. Backend acquisition happens directly through the registry, which owns the atomic selection-and-reservation boundary.

## 3. Request lifecycle and HTTP contract

1. Exact-path dispatch; method checks (`Allow` on 405). Unknown route 404. Health/metrics do not require auth.
2. Generate a gateway request ID (ignore caller's ID) for API response and upstream correlation; start bounded-label telemetry.
3. Reject while draining, authenticate, apply client bucket. Invalid keys 401 with bearer challenge. These operations precede body parsing to avoid unnecessary allocations for unauthenticated input.
4. `GET /v1/models` lists configured enabled-model IDs, sorted and filtered by client permission. Listing does not probe models; it can list an unavailable model.
5. For chat: require `application/json` (parameters allowed); acquire a nonblocking body-buffer permit; read at most configured bytes.
6. Validate one JSON object with nonempty string `model`, nonempty `messages` array with a role on every message, and optional boolean `stream`. Validation is deliberately shallow; the backend validates roles, content and generation options. Unknown fields are preserved. Explicit JSON null for optional stream is treated as the zero/default false value by Go's decoder.
7. Unknown configured model 404; forbidden model 403; no healthy matching backend 503. Only validated configured model names enter logs, not arbitrary untrusted strings.
8. After request validation and permission checks, acquire nonblocking inference admission immediately before atomic backend reservation; `defer release()` immediately. Construct a request child context, preserve original JSON body bytes, and forward using ReverseProxy.
9. Forward ordinary status/body unchanged, including backend errors. No redirect following; upstream 3xx becomes 502. Request queries are discarded, because inference inputs are JSON.
10. Stream and apply natural HTTP backpressure. Finalize metrics, log the actual committed status and outcome, release backend and admission permits on return or abort.

For gateway-generated errors: `{"error":{"message":"...","type":"...","code":"..."}}`; `param` is null where supplied. Proxy transport errors are sanitized 502; deadlines before commitment 504. After commitment, a body failure aborts the connection/HTTP stream; it does not fabricate `[DONE]`, reclassify the committed 200, append JSON, or replay inference. Completion logs distinguish aborted streams. A disconnected request with no committed status is internally counted as 499; that is not a response promised to the departed client.

## 4. Concurrency and resource invariants

- Select and increment occur under the **same mutex**. Selection considers only healthy compatible backends with minimum outstanding HTTP requests; ties rotate using a registry cursor.
- Every successful Acquire has a cleanup function with `sync.Once`; active counts decrement at most once, including panic/error/cancel paths.
- No network I/O while holding the registry mutex. Immutable configuration and membership are safe for concurrent reads.
- Client buckets use the concurrency-safe `x/time/rate` implementation. The map never grows after startup.
- One owned health goroutine performs sequential bounded probes. Check duration grows with backend count; the interval is not a per-backend timing guarantee. No goroutine per timer tick or probe.
- Inference concurrency is a bounded channel acquired nonblockingly after the request body has been read and validated. Excess requests get 503, not an unbounded internal queue. Metadata/auth attempts are rate limited but not inference-admitted.
- Body reads have a separate nonblocking permit pool capped at `min(1 GiB / max_request_bytes, max(128, max_in_flight))`; each permit remains held until request completion because the buffered body is retained during inference. This keeps the aggregate body-buffer budget bounded while a slow upload does not consume an inference slot. Response bodies are not accumulated by Relay. ReverseProxy uses bounded copy buffers.
- Header limits: inbound 32 KiB (`net/http` may allow its documented small parser slop), upstream response 32 KiB. Dial timeout 10 s; connection pool max 128 per backend origin. Admission also bounds active inference attempts across origins.
- Every request context flows into the upstream request. Cancellation stops upstream HTTP work; whether Ollama immediately frees GPU work is backend behavior requiring local verification.
- Slow downstream clients have a finite absolute write deadline: inference timeout plus one second of write grace. The grace permits writing a pre-commit 504 when the upstream context expires; after commitment failure can only terminate the stream.

## 5. Health and routing failure policy

Backends start unhealthy and become eligible after a successful probe. GET the configured origin-relative `health_path` with a timeout and optional separate upstream bearer key. Only 2xx is success; redirects are not followed. Failed checks reach `failure_threshold` before ejecting a previously healthy backend; one success recovers immediately. Failure count saturates at the threshold. Last successful health check is retained internally.

Readiness means not draining AND at least one enabled backend healthy. It does **not** mean every configured model is usable, capacity is free, or the model is downloaded. A specific request still checks a compatible pool and admission. Health probes do not affect active inference counts. Inference failures are observable through status/body/logs but do not automatically change health. No retry budget is needed because Relay performs no explicit retries and inference bodies are not replayable (`GetBody` is unset).

## 6. Streaming and transport

SSE is an application format; HTTP/1.1 chunking and HTTP/2 frames are separate transport details. Relay forwards the body without parsing/reformatting events or treating chunks as tokens. `FlushInterval: -1` requests immediate flushing. ResponseWriter instrumentation exposes `Unwrap` and `FlushError`, preserving ResponseController functionality. Client/server/intermediary buffering and model output rate remain outside this guarantee.

Client Authorization, Api-Key, X-Api-Key, Cookie, Proxy-Authorization, Forwarded and X-Forwarded-* headers are stripped. A backend key, if configured, is independently resolved. Set-Cookie is stripped from upstream responses. Backend origin and Host are rewritten to the configured target, not user input. Config URLs cannot contain credentials, query, fragment or a base path. Ambient HTTP proxy environment variables are ignored for backend inference and probes. Compression is requested as identity to avoid implicit upstream decompression; misbehaving backend encoding is still its responsibility.

## 7. Timeouts and lifecycle

Request/header read deadlines prevent slow uploads; read timeout is not generation timeout. Idle timeout applies only between requests. No global server WriteTimeout is set, because a fixed short deadline cuts valid SSE streams. Each inference has total upstream and downstream-write bounds plus a response-header timeout that includes backend queue/model-loading time. There is no separate per-event idle timeout.

Windows Ctrl+C, Unix SIGINT and Unix SIGTERM trigger draining. Lifecycle:

1. Mark the gateway not ready; reject newly dispatched API requests.
2. `http.Server.Shutdown` closes listeners and idle connections, allowing handlers to finish within `shutdown_timeout`.
3. At grace expiration cancel the independent request BaseContext, then `Server.Close` to force active sockets closed. A signal context is NOT used as BaseContext, so the first signal does not prematurely kill draining streams.
4. Cancel health context, wait for its owned worker, close idle upstream connections, exit. A second Ctrl+C uses OS-default termination.

Request goroutines are owned by `net/http`. Forced Close need not wait for arbitrary stuck third-party code; all first-party network work has deadlines/cancellation. No claim of draining hijacked connections is needed because the inference gateway never hijacks a connection.

## 8. Security model

API keys are high-entropy bearer secrets (minimum 16 chars; generate 32 random bytes). Resolve only configured env names; missing, duplicated or whitespace-containing client keys fail startup. SHA-256 digests are compared with `crypto/subtle`; scan all entries rather than stop on the first match. This is not password hashing or a user management system. Plaintext client key values are not retained in the authenticator; the environment still contains them. Upstream credentials must remain usable plaintext in process memory.

Only configured origins are contacted, preventing callers from choosing proxy destinations. Config is an operator trust boundary; do not accept untrusted remote config. No body/header/query/raw transport-error logging. Client IDs, backend IDs and configured models are bounded safe identifiers. No high-cardinality raw URL, key or arbitrary model metric labels.

Loopback defaults, no TLS termination, no CORS, and unauthenticated operational endpoints mean this is **not an internet-facing secure deployment by itself**. Auth-disabled mode creates one shared anonymous identity and limiter and should be used only intentionally on trusted local networks. Files and env access need OS protection. Never commit secrets. Separate model licenses from repository license.

## 9. Observability

Prometheus collector set: requests/status and duration, API in-flight, backend attempts/health/active, rate rejections, canceled streams, stream duration, upstream first-body-byte and read-gap histograms, standard Go/process collectors. Route labels are fixed; backend labels come from configuration. Metrics count API traffic, not health/metrics scrapes. A status 200 cannot prove a stream reached `[DONE]`.

TTFB starts immediately before proxying and stops at the first nonempty upstream **body** read, not when headers arrive and not first generated token. Read-gap is between `Read` completions, NOT inter-token or precisely inter-SSE-event latency; buffering can coalesce or split both. Empty-body responses have no first-byte sample. Stream duration includes initial wait, copy and cancellation. No token count inferred from chunks. Process collectors can differ by OS.

Logs contain request ID, fixed route, known client/model/backend, streaming flag, status, outcome and duration; they do not contain prompts/responses/credentials. Upstream failure after commitment logs `aborted`, even though committed status remains 200. OpenTelemetry is a future integration with explicit privacy/cardinality review.

## 10. Configuration and testing

Canonical schema/defaults: [docs/configuration.md](docs/configuration.md) and the annotated example. Unknown fields, extra YAML documents, duplicate YAML keys, malformed URLs, duplicate IDs, invalid limits, nonpositive timeouts and unsupported routing fail startup. `-check-config` also validates credential availability without starting a listener. No startup requirement to connect to Ollama; readiness remains 503 until healthy.

Tests use the standard `testing` package, table-driven validation, real `httptest` servers, synchronization channels, 100-way concurrent requests, Linux race detector, and both graceful/forced active-stream shutdown. They prove the HTTP contract, not actual GPU cancellation. Real verification sends chat completions and SSE to both installed model names. Synthetic and real performance measurements must be labeled and compared against a direct baseline; see [docs/benchmarks.md](docs/benchmarks.md). There are no unmeasured performance claims or promise of formal race/leak freedom.
