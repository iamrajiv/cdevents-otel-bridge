# Configuration

Settings are resolved in three layers. Each layer overrides the one before it.

1. Built-in defaults.
2. A YAML file. Keys that are absent keep their default.
3. `BRIDGE_*` environment variables.

The result is validated on startup; the bridge refuses to start with an
invalid configuration and prints the reason.

## Command-line flags

| Flag | Description |
|------|-------------|
| `-config PATH` | Configuration file. When omitted, `BRIDGE_CONFIG` is used if set, then `configs/config.yaml` if it exists, otherwise built-in defaults. An explicitly given file that does not exist is an error. |
| `-version` | Print the build version and exit. |

## Configuration file

```yaml
server:
  host: "0.0.0.0"
  port: 8080
  rateLimit:
    rps: 0                  # per-client requests per second; 0 disables
    burst: 0                # defaults to rps

storage:
  type: "memory"            # memory | redis
  redisURL: ""              # redis://[:password@]host:port[/db]
  redisTTL: 86400           # seconds; 0 keeps records forever

otel:
  enabled: false
  endpoint: "localhost:4317"
  insecure: true
  serviceName: "cdevents-otel-bridge"
  legacyAttributes: false   # also emit pre-semantic-convention attribute names

log:
  level: "info"             # debug | info | warn | error
  format: "json"            # json | text

auth:
  apiKeys:
    - key: "..."            # or keyEnv: NAME_OF_ENV_VAR
      tenant: default
      roles: [ingest, read] # ingest | read | admin
  webhooks:
    - name: github
      scheme: github-sha256 # github-sha256 | generic-sha256 | gitlab-token
      secretEnv: GITHUB_WEBHOOK_SECRET

sinks:
  queueSize: 1024           # notifications waiting for delivery, all sinks together
  workers: 4                # parallel deliveries
  maxAttempts: 5            # attempts per notification, including the first
  targets:                  # see docs/sinks.md for every type and field
    - type: slack
      urlEnv: SLACK_WEBHOOK_URL
      events: [deployment, rollback, incident]
```

## Reference

| YAML key | Environment variable | Default | Notes |
|----------|----------------------|---------|-------|
| `server.host` | `BRIDGE_HOST` | `0.0.0.0` | Bind address |
| `server.port` | `BRIDGE_PORT` | `8080` | 1–65535 |
| `server.rateLimit.rps` | `BRIDGE_RATE_LIMIT_RPS` | `0` | Per-client (by IP) sustained requests per second; `0` disables |
| `server.rateLimit.burst` | `BRIDGE_RATE_LIMIT_BURST` | `rps` | Burst allowance per client |
| `storage.type` | `BRIDGE_STORAGE_TYPE` | `memory` | `memory` keeps everything in process and loses it on restart; `redis` persists and can be shared by several replicas |
| `storage.redisURL` | `BRIDGE_REDIS_URL` | | Required when `type` is `redis`. Supports `redis://`, `rediss://` (TLS), passwords and database numbers |
| `storage.redisTTL` | `BRIDGE_REDIS_TTL` | `86400` | Seconds every deployment, event and chain key lives in Redis. `0` disables expiry |
| `otel.enabled` | `BRIDGE_OTEL_ENABLED` | `false` | Export the bridge's own HTTP request spans over OTLP/gRPC and enrich them with the bridge's own deployment record |
| `otel.endpoint` | `BRIDGE_OTEL_ENDPOINT` | `localhost:4317` | `host:port`, or a full URL such as `https://collector:4317`. A URL decides TLS by its scheme |
| `otel.insecure` | `BRIDGE_OTEL_INSECURE` | `true` | For `host:port` endpoints: connect without TLS |
| `otel.serviceName` | `BRIDGE_OTEL_SERVICE_NAME` | `cdevents-otel-bridge` | `service.name` on the bridge's spans |
| `otel.legacyAttributes` | `BRIDGE_OTEL_LEGACY_ATTRIBUTES` | `false` | Also emit `deployment.version`, `deployment.commit` and the other pre-convention names on the bridge's own spans |
| `log.level` | `BRIDGE_LOG_LEVEL` | `info` | |
| `log.format` | `BRIDGE_LOG_FORMAT` | `json` | `text` is easier to read locally |
| `sinks.queueSize` | | `1024` | Notifications waiting for delivery, shared by all sinks; when full, new ones are dropped and counted |
| `sinks.workers` | | `4` | Deliveries in parallel |
| `sinks.maxAttempts` | | `5` | Attempts per notification, including the first |
| `sinks.targets` | `BRIDGE_GRAFANA_URL`, `BRIDGE_SLACK_WEBHOOK_URL`, `BRIDGE_SINK_WEBHOOK_URL`, `BRIDGE_SINK_OTLP_ENDPOINT` | none | Where to send deployments, incidents and other events; see [Sinks](#sinks) |

Non-numeric `BRIDGE_PORT` or `BRIDGE_REDIS_TTL`, and non-boolean
`BRIDGE_OTEL_ENABLED` or `BRIDGE_OTEL_INSECURE`, are startup errors.

## Authentication

| YAML key | Environment variable | Notes |
|----------|----------------------|-------|
| `auth.apiKeys[].key` / `keyEnv` | `BRIDGE_INGEST_API_KEYS`, `BRIDGE_READ_API_KEYS`, `BRIDGE_ADMIN_API_KEYS` (comma-separated) | The key value, or the name of an environment variable holding it |
| `auth.apiKeys[].tenant` | | Tenant the key belongs to (default `default`); all records the key writes and reads are scoped to it |
| `auth.apiKeys[].roles` | | `ingest` (post events), `read` (query), `admin` (both) |
| `auth.webhooks[].scheme` | `BRIDGE_GITHUB_WEBHOOK_SECRET` (github-sha256), `BRIDGE_WEBHOOK_SECRET` (generic-sha256), `BRIDGE_GITLAB_WEBHOOK_TOKEN` (gitlab-token) | How the producer signs requests |
| `auth.webhooks[].secret` / `secretEnv` | | Shared secret |
| `auth.webhooks[].tenant` | | Tenant for events accepted with this secret |

Rules:

- Nothing is required until a credential exists. With no ingest keys and no
  webhook secrets, `POST /api/v1/events` is open; with no read or admin keys,
  the query endpoints are open. The bridge logs a warning at startup while
  ingestion is open.
- Keys are presented as `Authorization: Bearer <key>` or `X-API-Key: <key>`.
- Signatures are computed over the raw request body: GitHub style is
  `X-Hub-Signature-256: sha256=<hex hmac>`, the generic scheme uses
  `X-Bridge-Signature-256` with the same format, GitLab sends the plain token in
  `X-Gitlab-Token`.
- `/api/v1/health` and `/metrics` are always open.

## Sinks

Sinks send what the bridge learns to Grafana, Honeycomb, any OTLP backend,
Slack, PagerDuty, a signed webhook or another CDEvents consumer. Each entry in
`sinks.targets` names a `type`, its credentials and optional filters by event
kind, service and environment. [docs/sinks.md](sinks.md) describes every type,
field, payload and the delivery and retry behavior.

| Environment variable | Adds |
|----------------------|------|
| `BRIDGE_GRAFANA_URL`, with optional `BRIDGE_GRAFANA_TOKEN` | A Grafana annotation sink named `grafana-env` |
| `BRIDGE_SLACK_WEBHOOK_URL` | A Slack sink named `slack-env` |
| `BRIDGE_SINK_WEBHOOK_URL`, with optional `BRIDGE_SINK_WEBHOOK_SECRET` | A signed webhook sink named `webhook-env` |
| `BRIDGE_SINK_OTLP_ENDPOINT` | An OTLP log sink named `otlp-env` (gRPC, plain text unless the endpoint is an `https://` URL) |

These add to the sinks in the file rather than replacing them. Sink URLs,
tokens and secrets in the file can also be read from the environment with
`urlEnv`, `tokenEnv` and `secretEnv`.

## Fixed behavior

These are not configurable:

- HTTP server timeouts: 10 s read header, 30 s read, 30 s write, 120 s idle.
- Request body limit: 1 MiB.
- Rate limiter memory: at most 10,000 client buckets; idle clients are forgotten after 10 minutes.
- Graceful shutdown timeout on SIGINT/SIGTERM: 15 s, shared by the HTTP
  server and the sink deliveries still in progress.
- Sink retry backoff: 0.5 s, doubling up to 30 s, with ±20% jitter.
- Default sink delivery timeout: 10 s per attempt (override per sink with `timeout`).
- Health check storage timeout: 2 s.
- Chain traversal limits: 32 link hops, 256 events.

## Example files

| File | Purpose |
|------|---------|
| `configs/config.yaml` | Defaults; copied into the Docker image |
| `configs/config.dev.yaml` | Local development (`make run`): text logs at debug level |
| `configs/config.prod.yaml` | Template for production: Redis with a 7 day TTL and tracing to an OTel Collector |

## Examples

Development, no file:

```bash
BRIDGE_LOG_FORMAT=text BRIDGE_LOG_LEVEL=debug ./bin/bridge
```

Production with Redis and tracing, secrets from the environment:

```bash
BRIDGE_STORAGE_TYPE=redis \
BRIDGE_REDIS_URL=rediss://:s3cret@redis.internal:6380/0 \
BRIDGE_REDIS_TTL=604800 \
BRIDGE_OTEL_ENABLED=true \
BRIDGE_OTEL_ENDPOINT=https://otel-collector.observability:4317 \
./bin/bridge -config /etc/cdevents-otel-bridge/config.yaml
```

## Configuring the span processor (client side)

The `pkg/otelbridge` processor that runs inside your services is configured in
code, not through the bridge:

| Option | Default | Purpose |
|--------|---------|---------|
| `otelbridge.WithEnvironment(env)` | none (latest across environments) | Environment to resolve deployments for |
| `otelbridge.WithRequestTimeout(d)` | `2s` | HTTP client timeout for bridge calls |
| `otelbridge.WithCacheTTL(d)` | `30s` | How long a resolved deployment is reused |
| `otelbridge.WithNegativeCacheTTL(d)` | `10s` | How long "no deployment" is remembered |
| `otelbridge.WithLookupTimeout(d)` | `500ms` | Upper bound on how long span creation may wait for a lookup |
| `otelbridge.WithServiceName(name)` | `service.name` resource attribute | Override the service looked up |
| `otelbridge.WithLegacyAttributes()` | off | Also emit the pre-semantic-convention attribute names |
| `otelbridge.WithRecentWindow(d)` | `15m` | Window for `deployment.recent`; `0` disables `deployment.age_seconds` and `deployment.recent` |
| `otelbridge.WithLogger(l)` | discard | `slog.Logger` for lookup failures (debug level) |
