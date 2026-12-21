# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- Span attributes now follow the OpenTelemetry semantic conventions
  (`deployment.environment.name`, `deployment.id`, `vcs.ref.head.revision`,
  `vcs.repository.url.full`, `cicd.pipeline.run.id`, `artifact.version`, ...),
  plus `deployment.age_seconds` and `deployment.recent` for deployment-aware
  sampling; the previous names remain available with
  `otelbridge.WithLegacyAttributes()` / `otel.legacyAttributes`.
- CloudEvents binding for ingestion: binary mode (`ce-*` headers) and
  structured mode (`application/cloudevents+json`); `context.specversion`
  accepted as an alias of `context.version`.
- Idempotent ingestion: a replayed event id answers `200 duplicate`; the
  current deployment is compare-and-set on the event timestamp so late or
  replayed older events never regress it; deployment history per service
  and environment (`GET /api/v1/deployments/{service}/history`);
  `service.removed` clears the current deployment; rollbacks record the
  previous version, previous commit and a compare URL.
- Authentication: API keys with `ingest`, `read` and `admin` roles and
  per-key tenants, GitHub and generic HMAC-SHA256 webhook signatures,
  GitLab shared tokens; per-client rate limiting with `Retry-After`.
- Native webhook adapters at `POST /api/v1/webhooks/{adapter}` for GitHub
  deployment statuses, GitLab deployment hooks, Argo CD notifications, Flux
  notification-controller events and a flat `simple` JSON shape, with
  deterministic event ids so redeliveries deduplicate and failed deployments
  recorded as changes; Argo CD and Flux example manifests.
- Sinks that push deployments, rollbacks, failed deployments, removals,
  incidents and changes to Grafana annotations, Honeycomb markers, OTLP log
  records, Slack, PagerDuty Change Events, a signed generic webhook and
  CDEvents consumers (CloudEvents binary mode). Per-sink filters by event
  kind, service and environment; a bounded queue and worker pool so
  ingestion never waits; retries with exponential backoff that skip
  permanent errors; a shutdown bounded by the graceful shutdown timeout;
  `bridge_sink_deliveries_total{sink,result}` and `bridge_sink_queue_depth`
  metrics; configuration under `sinks` or through `BRIDGE_GRAFANA_URL`,
  `BRIDGE_SLACK_WEBHOOK_URL`, `BRIDGE_SINK_WEBHOOK_URL` and
  `BRIDGE_SINK_OTLP_ENDPOINT`. See `docs/sinks.md`.
- Storage records for incidents, non-deployment changes, service
  dependencies, release-gate validations and scheduled impact analyses, all
  tenant-scoped, on both the memory and Redis backends; `cdevents_duplicate_total`
  metric.
- HTTP ingestion of CDEvents (`POST /api/v1/events`) with validation of the
  required context and subject fields and a 1 MiB body limit.
- Deployment records per service and environment, derived from
  `service.deployed`, `service.upgraded` and `service.rolledback` events with
  lenient field lookup across `subject.content` and `customData`.
- Query API: current deployment (`GET /api/v1/deployments/{service}`, latest
  across environments when `environment` is omitted), deployment list with
  `environment`, `since` and `limit` filters, and stored events by id.
- Chain reconstruction (`GET /api/v1/chain/{eventId}`) over CDEvents links and
  `chainId`, with cycle and size limits and a root cause taken from
  `change.merged` or the deployment's commit.
- Acceptance of three link shapes: `{linkType, linkId}`, `{type, target}` and
  CDEvents-native `{linkType, linkKind, from.contextId}`, from `context.links`
  or a top-level `links` array.
- Storage backends: in-memory and Redis (JSON values, per-key TTL, chain
  index), sharing one conformance test suite.
- `pkg/otelbridge`: a public OpenTelemetry span processor, HTTP client and
  caching resolver that add `deployment.*` attributes to application spans.
- Optional tracing of the bridge's own requests over OTLP/gRPC, enriched by
  the same processor through a storage-backed resolver.
- Prometheus metrics at `/metrics`: events received by type, rejected by
  reason, and processing duration.
- Health endpoint with a storage check that returns 503 on failure and reports
  the build version.
- Graceful shutdown on SIGINT/SIGTERM; HTTP server timeouts.
- Configuration from defaults, YAML and `BRIDGE_*` environment variables, with
  validation and a `-version` flag.
- Docker image (non-root, health check), Docker Compose demo stack with
  Redis, Jaeger, a sample app and a mock deployer, and Kubernetes manifests
  rendered with kustomize.
- Examples: an instrumented sample application, a mock deployer that replays
  a change → pipeline → deployment → incident chain, and Jenkins, GitHub
  Actions and Tekton pipeline snippets.
- CI workflow (format, vet, golangci-lint v2, unit and integration tests with
  the race detector, image builds, manifest rendering), release workflow
  publishing to GHCR, and CodeQL analysis.

[Unreleased]: https://github.com/iamrajiv/cdevents-otel-bridge/commits/main
