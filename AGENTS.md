# AGENTS.md

## Commands

- Unit tests: `make test` or `go test -race ./...`; they need no Redis or Docker.
- Integration tests: `make test-integration` (`go test -tags=integration -race ./test/integration/...`). They use testcontainers and need a working Docker daemon; `go test ./...` skips them because of the build tag.
- Single test: `go test ./internal/limiter -run TestAllowSuccess`.
- Lint: `make lint`. `golangci-lint` must be built with Go >= 1.26 (the module targets Go 1.26); older prebuilt binaries fail with a "Go language version used to build golangci-lint is lower" error. CI installs `@latest`.
- Codegen: `make proto` requires `protoc`, `protoc-gen-go`, and `protoc-gen-go-grpc` on `PATH`. Generated `api/proto/v1/ratel.pb.go` and `ratel_grpc.pb.go` are committed; edit `ratel.proto`, run `make proto`, and never hand-edit generated files.
- Run locally: `go run ./cmd/ratel -config config.yaml` (Redis expected at `localhost:6379`; startup logs a warning and serves with policy fallback if Redis is down). `make compose-up` runs Redis + OTel collector + ratel.

## Code map and gotchas

- Module path is `github.com/gustavo/ratel`; service API package is `ratelv1` (`ratel.v1.RateLimiter/Allow`).
- `cmd/ratel/main.go` wires config -> logger -> telemetry -> Redis store -> limiter -> gRPC server (health, reflection, `otelgrpc` stats handler) and a separate HTTP server for `/metrics`, `/healthz`, and `/readyz`. Keep interceptor order **Logging outer, Recovery inner** so recovered panics are logged with `Internal`.
- The token bucket lives in `internal/limiter/scripts/token_bucket.lua`, embedded as `limiter.TokenBucketScript`. The store executes it with `go-redis` `Script.Run` (`EVALSHA`, automatic `NOSCRIPT` retry). Keep refill, deduction, and TTL in one script and use Redis `TIME` as the clock; do not split round-trips or add locks.
- Fallback is deliberately in `Limiter.Allow`, not the store: `Policy.FailOpen` decides the result on Redis errors, and canceled/expired request contexts are propagated instead of failing open. Denied `retry_after` is jittered (up to 20%).
- Policy precedence is `default -> tenant -> route` (route wins). In config, zero numeric/TTL fields and a nil `fail_open` inherit from `limits.default` via `config.Policy.mergedWith`; `LimitsConfig.ToResolver()` applies this. YAML is decoded with `KnownFields(true)`, so unknown keys fail startup.
- Config is `config.yaml`; env overrides are in `config.applyEnv` (`RATEL_GRPC_ADDR`, `RATEL_METRICS_ADDR`, `RATEL_REDIS_*`, `RATEL_OTLP_ENDPOINT`, `RATEL_METRICS_ENABLED`, `RATEL_LOG_*`). `-config -` reads stdin.
- Metrics are OpenTelemetry instruments exported through Prometheus on `/metrics`; series only appear after the corresponding request/decision occurs. `/readyz` always returns 200 and reports Redis state (`ok`/`degraded`) so fail-open replicas are not removed by readiness checks.
- `deploy/docker-compose.yml` paths are relative to `deploy/` (build context is `..`). Its collector config `deploy/otel-collector.yaml` only logs spans via the `debug` exporter. `make docker-build` builds with the repo root as context.
- Integration test starts `redis:7-alpine`; k6 script `test/integration/load.js` expects to be run from the repo root (it loads `api/proto/v1/ratel.proto` by relative path).
