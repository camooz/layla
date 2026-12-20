# layla

Distributed token-bucket rate limiter service in Go over gRPC, backed by Redis and instrumented with OpenTelemetry.

## Stack

* **Go:** 1.26+ (`log/slog`, `context`, graceful `SIGTERM` shutdown)
* **Transport:** gRPC + Protobuf (`grpc.health.v1` + server reflection)
* **State:** Redis (atomic Lua script execution)
* **Observability:** OpenTelemetry SDK (OTLP traces + Prometheus metrics endpoint)
* **Infra & CI:** Multi-stage Docker (`distroless`), GitHub Actions (`golangci-lint`, `go test -race`, `govulncheck`), `testcontainers-go`

## Quick Start

Docker Compose starts Redis, an OpenTelemetry collector, and layla:

```sh
make compose-up
```

Or run locally with Redis listening on `localhost:6379`:

```sh
go run ./cmd/layla -config config.yaml
```

The gRPC server listens on `:50051`; health and metrics are served on `:9090`:

```sh
curl http://localhost:9090/healthz
curl http://localhost:9090/readyz
curl http://localhost:9090/metrics
```

Example request with `grpcurl`:

```sh
grpcurl -plaintext \
  -d '{"key":"acme:POST /orders:user:42","route":"POST /orders","tenant":"acme","cost":1}' \
  localhost:50051 layla.v1.RateLimiter/Allow
```

The service exposes `layla.v1.RateLimiter/Allow`. `cost` defaults to `1`; `route` and `tenant` select policy overrides but are not part of the bucket key. Clients should include tenant/route/user identity in `key`.

## Configuration

`config.yaml` is the local development configuration. `-config` (or `LAYLA_CONFIG`) selects another file; `-config -` reads stdin. Environment overrides:

| Variable | Purpose |
| --- | --- |
| `LAYLA_GRPC_ADDR` | gRPC listen address |
| `LAYLA_METRICS_ADDR` | HTTP health/metrics listen address |
| `LAYLA_REDIS_ADDR`, `LAYLA_REDIS_PASSWORD`, `LAYLA_REDIS_DB` | Redis connection |
| `LAYLA_OTLP_ENDPOINT` | OTLP trace endpoint (`host:port`); empty disables trace export |
| `LAYLA_METRICS_ENABLED` | Enable Prometheus metrics |
| `LAYLA_LOG_LEVEL`, `LAYLA_LOG_FORMAT` | `debug/info/warn/error`, `json/text` |

Policy resolution is `default -> tenant -> route`; a route override wins when both match. Route and tenant policies inherit any omitted `rate_per_second`, `burst`, `key_ttl`, or `fail_open` from `limits.default`. When Redis is unavailable, `fail_open: true` allows traffic and marks the response `degraded: true`; `fail_open: false` denies it. Redis keys are namespaced with `redis.key_prefix`.

The HTTP metrics server also exposes `/healthz` and `/readyz` (the latter reports Redis availability without failing readiness, since fail-open policies remain serviceable).

## Development

```sh
make fmt                  # go fmt ./...
make lint                 # golangci-lint run
make vet                  # go vet ./...
make test                 # unit tests
make test-race            # unit tests with -race
make test-integration     # build-tagged testcontainers suite; requires Docker
make build                # bin/layla
make proto                # regenerate api/proto/v1/*.pb.go
make vuln                 # govulncheck
```

Run a focused test with `go test ./internal/limiter -run TestAllowSuccess` or a single package with `go test -race ./internal/...`.

Integration tests use the `integration` build tag and `testcontainers-go`, so they are skipped by `make test` and require a working Docker daemon. The k6 load script is at `test/integration/load.js`:

```sh
k6 run test/integration/load.js
# override target with LAYLA_ADDR=host:50051
```

Proto generation requires `protoc`, `protoc-gen-go`, and `protoc-gen-go-grpc` on `PATH`; generated stubs are committed under `api/proto/v1/`.

## Architecture Decisions

* **Atomic Token Bucket via Redis Lua:** Refill math (`now - last_refill`), token deduction, and TTL updates execute in a single `EVALSHA` call. Avoids distributed locks and eliminates read-modify-write race conditions across replicas. `go-redis`'s `Script.Run` handles `NOSCRIPT` by loading the script and retrying.
* **Server-Side Time Authority:** Refill timestamps rely on Redis `TIME` inside the Lua script rather than app-node clocks to prevent drift across horizontally scaled instances.
* **Configurable Degradation (Fail-Open / Fail-Closed):** Per-route/tenant policy dictates behavior when Redis times out or disconnects—fail-open for non-critical user reads, fail-closed for abuse-sensitive mutations. Request context cancellation is propagated rather than treated as a Redis outage.
* **Jittered `retry_after`:** Denied responses return `retry_after_ms` with randomized jitter (up to 20%) to prevent synchronized client retry spikes (thundering herd).
* **Zero-Leak Concurrency:** Every gRPC handler enforces inbound `context.Context` deadlines down to the Redis pool; background servers tie lifecycles to the root shutdown context.

## Directory Layout

```text
├── api/proto/v1/          # .proto definitions & generated Go stubs
├── cmd/layla/             # Entrypoint, config loading, signal handling
├── internal/
│   ├── config/            # YAML loading, env overrides, policy inheritance
│   ├── limiter/           # Token-bucket domain logic, policy resolver, Lua script
│   ├── server/            # gRPC service implementation, interceptors
│   ├── store/redis/       # Redis client wrapper, EVALSHA management
│   └── telemetry/         # OTel tracer & Prometheus meter setup
├── deploy/                # Multi-stage Dockerfile, Compose, OTel collector config
├── test/integration/      # testcontainers-go suite & k6 load script
├── .github/workflows/     # CI: test, integration, lint, govulncheck
├── config.yaml            # Local development config
└── Makefile
```
