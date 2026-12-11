# API reference

All endpoints return JSON. Base URL in the examples: `http://localhost:8080`.

## Authentication

The API is open until a credential is configured, and the bridge logs a
warning at startup while it is. Once configured:

| Credential | Header | Grants |
|------------|--------|--------|
| API key with the `ingest` role | `Authorization: Bearer <key>` or `X-API-Key: <key>` | `POST /api/v1/events` |
| API key with the `read` role | same | every `GET` under `/api/v1` except health |
| API key with the `admin` role | same | both |
| GitHub-style HMAC-SHA256 signature | `X-Hub-Signature-256: sha256=<hex>` over the raw body | `POST /api/v1/events` |
| Generic HMAC-SHA256 signature | `X-Bridge-Signature-256: sha256=<hex>` over the raw body | `POST /api/v1/events` |
| GitLab shared token | `X-Gitlab-Token: <token>` | `POST /api/v1/events` |

Each key belongs to a tenant; everything it writes and reads is scoped to
that tenant. Missing or wrong credentials answer `401 unauthorized`; a valid
key without the needed role answers `403 forbidden`. `/api/v1/health` and
`/metrics` never require authentication. When a per-client rate limit is
configured, excess requests answer `429 rate_limited` with a `Retry-After`
header. See [configuration.md](configuration.md#authentication).

## Endpoints

| Method | Path | Purpose |
|--------|------|---------|
| `POST` | `/api/v1/events` | Ingest a CDEvent |
| `POST` | `/api/v1/webhooks/{adapter}` | Ingest a tool's native webhook (`github`, `gitlab`, `argocd`, `flux`, `simple`) |
| `GET` | `/api/v1/webhooks` | List the available adapters |
| `GET` | `/api/v1/events/{eventId}` | Fetch a stored event |
| `GET` | `/api/v1/deployments` | List current deployments |
| `GET` | `/api/v1/deployments/{service}` | Current deployment of a service |
| `GET` | `/api/v1/deployments/{service}/history` | Deployment history of a service |
| `GET` | `/api/v1/chain/{eventId}` | Event chain and root cause |
| `GET` | `/api/v1/health` | Health check |
| `GET` | `/metrics` | Prometheus metrics |

`OPTIONS` requests receive a permissive CORS preflight response so browser
dashboards can call the read endpoints.

## POST /api/v1/events

Accepts one CDEvent per request in any of three framings. The body is limited
to 1 MiB.

| Framing | How it is recognized |
|---------|----------------------|
| Plain CDEvent JSON | Default |
| CloudEvents binary mode | `ce-id`, `ce-type`, `ce-source`, `ce-time`, `ce-subject` headers; the body is the CDEvent, and header values fill any context field the body omits |
| CloudEvents structured mode | `Content-Type: application/cloudevents+json`; the envelope's `data` member is the CDEvent |

`context.specversion` is accepted as an alias of `context.version`.

Ingestion is idempotent: an event id that was already stored answers
`200 OK` with `"status": "duplicate"` and changes nothing, so producers can
retry freely. Deployment events only replace the current deployment when
their timestamp is newer than the one on record; an older event that arrives
late is kept in the history but does not regress "current".

### What the bridge reads

Required (validated): `context.id`, `context.type`, `context.source`,
`context.timestamp` (RFC 3339), `subject.id`, `subject.type`.

Optional: `context.version`, `context.chainId`, `context.links`,
`subject.content`, `customData`.

For **deployment events** (`service.deployed`, `service.upgraded`,
`service.rolledback`) a deployment record is stored, replacing the previous
record for the same service and environment. Fields are resolved from several
locations because CI tools disagree about where they belong:

| Deployment field | Looked up in (first non-empty wins) |
|------------------|-------------------------------------|
| `service` | `subject.content.service.name`, `customData.service`, `subject.id` |
| `version` | `subject.content.service.version`, `customData.version`, parsed from `subject.content.artifactId` (`name:tag`, `pkg:type/name@version`, `name-v1.2.3`) |
| `environment` | `subject.content.environment.id`, `subject.content.environment`, `customData.environment` |
| `commitSha` | `commitSha`, `commit`, `sha`, `gitCommit` in `customData` then `subject.content` |
| `repository` | `repository`, `repo`, `repositoryUrl` (string, or object with `id`/`url`/`name`) |
| `branch`, `author`, `pipelineId`, `pipelineUrl`, `deployedBy` | `customData` then `subject.content` (`deployer` or `deployedBy`) |

Every event, of any type, is also stored for chain reconstruction. Links are
accepted from `context.links` or a top-level `links` array in any of these
shapes:

```json
{"linkType": "triggeredBy", "linkId": "evt-1"}
{"type": "TRIGGERED_BY", "target": "evt-1"}
{"linkType": "RELATION", "linkKind": "TRIGGER", "from": {"contextId": "evt-1"}}
```

### Request

```bash
curl -X POST http://localhost:8080/api/v1/events \
  -H 'Content-Type: application/json' \
  -d '{
    "context": {
      "version": "0.4.1",
      "id": "evt-deployed-001",
      "source": "https://github.com/demo/sample-app/actions",
      "type": "dev.cdevents.service.deployed.0.1.1",
      "timestamp": "2026-01-15T10:30:00Z",
      "chainId": "chain-demo-001",
      "links": [{"linkType": "triggeredBy", "linkId": "evt-pipeline-run-001"}]
    },
    "subject": {
      "id": "sample-app",
      "type": "service",
      "content": {
        "environment": {"id": "production"},
        "artifactId": "sample-app:v1.0.0"
      }
    },
    "customData": {
      "commitSha": "abc123def456",
      "branch": "main",
      "pipelineId": "build-789",
      "repository": "github.com/demo/sample-app",
      "author": "developer@example.com",
      "deployer": "github-actions"
    }
  }'
```

### Responses

`201 Created`

```json
{
  "status": "accepted",
  "eventId": "evt-deployed-001",
  "eventType": "dev.cdevents.service.deployed.0.1.1",
  "timestamp": "2026-01-15T10:30:00Z",
  "deployment": {
    "service": "sample-app",
    "environment": "production",
    "version": "v1.0.0",
    "kind": "deployed",
    "current": true
  }
}
```

`deployment`, `incident` or `change` is present when the event produced that
kind of record. `current` is false when the deployment was recorded in the
history but an even newer deployment already exists.

`200 OK` with `"status": "duplicate"` when the event id was already stored.

| Status | `error` | When |
|--------|---------|------|
| `400` | `invalid_event` | Body is not valid JSON (or a timestamp is malformed) |
| `400` | `validation_error` | A required field is missing; `message` names it |
| `400` | `invalid_request` | Body could not be read |
| `401` | `unauthorized` | Authentication is configured and no valid key or signature was presented |
| `403` | `forbidden` | The key does not have the `ingest` role |
| `413` | `payload_too_large` | Body exceeds 1 MiB |
| `429` | `rate_limited` | Per-client rate limit exceeded |
| `500` | `storage_error` | The storage backend failed |

For deployment events the stored record also carries `kind` (`deployed`,
`upgraded`, `rolledback`), `status`, `artifactId`, `artifactDigest`,
`changeId`, and, when a previous deployment existed, `previousVersion`,
`previousCommit` and a `compareUrl` for GitHub, GitLab, Bitbucket, Gitea and
Azure DevOps repositories. `service.removed` deletes the current deployment
for the service and environment; the history is kept.

## POST /api/v1/webhooks/{adapter}

Accepts a producer's own webhook payload and translates it into CDEvents, so
deployments are tracked without changing the pipeline. Authentication is the
same as for `/api/v1/events` (API key or webhook signature). Event ids are
derived from the producer's identifiers, so a redelivered webhook is a
duplicate, not a second deployment.

| Adapter | Send it | Becomes `service.deployed` when | Becomes a failed-deployment change when |
|---------|---------|-------------------------------|-----------------------------------------|
| `github` | Repository webhook, event "Deployment statuses" (`X-GitHub-Event: deployment_status`) | `deployment_status.state` is `success` | state is `failure` or `error` |
| `gitlab` | Project webhook, "Deployment events" (`X-Gitlab-Event: Deployment Hook`) | `status` is `success` | status is `failed` or `canceled` |
| `argocd` | Notifications webhook service with the template in `examples/ci-integrations/argocd/notifications.yaml` | `phase` is `Succeeded` | phase is `Failed` or `Error` |
| `flux` | notification-controller `generic` or `generic-hmac` Provider (`examples/ci-integrations/flux/provider.yaml`) | reason is `ReconciliationSucceeded`, `UpgradeSucceeded`, `InstallSucceeded` or `RollbackSucceeded` | reason is a `*Failed` reason |
| `simple` | Any HTTP client | `status` is absent or `succeeded` | `status` is `failed` |

The `simple` payload is a flat object: `service` and `environment` are
required; `version`, `commit`, `repository`, `branch`, `pipelineId`,
`pipelineUrl`, `deployer`, `author`, `timestamp`, `status`, `id` and `url` are
optional.

```bash
curl -X POST http://localhost:8080/api/v1/webhooks/simple -H 'Content-Type: application/json' -d '{
  "service": "checkout", "environment": "production", "version": "v2.4.0",
  "commit": "a1b2c3d4", "repository": "github.com/org/checkout", "pipelineId": "9001", "deployer": "jenkins"
}'
```

Responses:

| Status | Body | When |
|--------|------|------|
| `201` | `{"status":"accepted","adapter":"github","accepted":1,"duplicates":0,"events":[...]}` | At least one event was stored; each entry has the same shape as a `POST /api/v1/events` response |
| `200` | `{"status":"duplicate", ...}` | Every event in the payload had been seen before |
| `200` | `{"status":"ignored","reason":"..."}` | The payload is valid but not a terminal deployment (ping, in-progress, unrelated event type) |
| `400` | `invalid_webhook` | The body is not the expected payload |
| `404` | `unknown_adapter` | No adapter with that name; the message lists the available ones |

Failed deployments are stored as custom `dev.cdeventsx.<tool>-deployment.failed`
events and appear as changes of kind `deployment`; they never replace the
current deployment.

## GET /api/v1/deployments/{service}

Returns the deployment currently recorded for a service.

| Query parameter | Description |
|-----------------|-------------|
| `environment` | Optional. When omitted, the most recent deployment across all environments is returned. |

```bash
curl http://localhost:8080/api/v1/deployments/sample-app?environment=production
```

`200 OK`

```json
{
  "service": "sample-app",
  "deployment": {
    "id": "sample-app",
    "service": "sample-app",
    "version": "v1.0.0",
    "environment": "production",
    "commitSha": "abc123def456",
    "repository": "github.com/demo/sample-app",
    "branch": "main",
    "author": "developer@example.com",
    "pipelineId": "build-789",
    "pipelineUrl": "https://github.com/demo/sample-app/actions/runs/789",
    "deployedAt": "2026-01-15T10:30:00Z",
    "deployedBy": "github-actions",
    "eventId": "evt-deployed-001",
    "chainId": "chain-demo-001",
    "links": [{"linkType": "triggeredBy", "linkId": "evt-pipeline-run-001"}]
  },
  "links": {
    "self": "/api/v1/deployments/sample-app?environment=production",
    "event": "/api/v1/events/evt-deployed-001",
    "chain": "/api/v1/chain/evt-deployed-001"
  }
}
```

`404 Not Found` with `error: not_found` when nothing is recorded for the
service (or for that environment).

## GET /api/v1/deployments/{service}/history

Lists every deployment recorded for a service in one environment, newest
first, including deployments that were superseded or arrived late.

| Query parameter | Default | Description |
|-----------------|---------|-------------|
| `environment` | environment of the latest deployment | Which environment's history to return |
| `limit` | `50` | Maximum results, capped at `100` |

```json
{
  "service": "sample-app",
  "environment": "production",
  "deployments": [ { "version": "v1.1.0", "previousVersion": "v1.0.0", "compareUrl": "https://github.com/demo/sample-app/compare/abc123def456...9f8e7d6", "...": "..." } ],
  "total": 2,
  "limit": 50
}
```

`404 not_found` when the service has no deployment at all.

## GET /api/v1/deployments

Lists current deployment records, newest first.

| Query parameter | Default | Description |
|-----------------|---------|-------------|
| `environment` | | Only deployments in this environment |
| `since` | | Only deployments at or after this RFC 3339 timestamp |
| `limit` | `50` | Maximum results, capped at `100` |

`200 OK`

```json
{
  "deployments": [ { "...": "same shape as above" } ],
  "total": 1,
  "limit": 50
}
```

`400 invalid_request` for a non-positive `limit` or an unparsable `since`.

## GET /api/v1/events/{eventId}

Returns the stored form of any ingested event.

```json
{
  "event": {
    "id": "evt-deployed-001",
    "type": "dev.cdevents.service.deployed.0.1.1",
    "source": "https://github.com/demo/sample-app/actions",
    "timestamp": "2026-01-15T10:30:00Z",
    "subjectId": "sample-app",
    "subjectType": "service",
    "chainId": "chain-demo-001",
    "links": [{"linkType": "triggeredBy", "linkId": "evt-pipeline-run-001"}],
    "summary": "Deployed sample-app v1.0.0 to production",
    "rawData": {
      "content": {"environment": {"id": "production"}, "artifactId": "sample-app:v1.0.0"},
      "customData": {"commitSha": "abc123def456", "pipelineId": "build-789"}
    }
  }
}
```

`404 not_found` when the id is unknown.

## GET /api/v1/chain/{eventId}

Reconstructs the chain of events behind `eventId`:

1. every event reachable by following links (`triggeredBy`, `causedBy`, any type), up to 32 hops and 256 events;
2. every other event sharing the start event's `chainId`.

Events are returned newest first. `rootCause` is taken from the earliest
`change.merged` event that carries a commit, or, failing that, from the commit
recorded on the deployment event.

```bash
curl http://localhost:8080/api/v1/chain/evt-incident-001
```

`200 OK`

```json
{
  "chainId": "chain-demo-001",
  "startEvent": "evt-incident-001",
  "events": [
    {
      "id": "evt-incident-001",
      "type": "dev.cdevents.incident.detected.0.2.0",
      "timestamp": "2026-01-15T10:45:00Z",
      "summary": "Incident detected: High latency on /api/data",
      "links": [{"linkType": "causedBy", "linkId": "evt-deployed-001"}]
    },
    {
      "id": "evt-deployed-001",
      "type": "dev.cdevents.service.deployed.0.1.1",
      "timestamp": "2026-01-15T10:30:00Z",
      "summary": "Deployed sample-app v1.0.0 to production",
      "commit": "abc123def456",
      "links": [{"linkType": "triggeredBy", "linkId": "evt-pipeline-run-001"}]
    },
    {
      "id": "evt-pipeline-run-001",
      "type": "dev.cdevents.pipelinerun.finished.0.2.0",
      "timestamp": "2026-01-15T10:25:00Z",
      "summary": "Pipeline build-and-deploy finished (success)",
      "links": [{"linkType": "triggeredBy", "linkId": "evt-change-merged-001"}]
    },
    {
      "id": "evt-change-merged-001",
      "type": "dev.cdevents.change.merged.0.4.1",
      "timestamp": "2026-01-15T10:00:00Z",
      "summary": "Merged change pr-42 by developer@example.com",
      "commit": "abc123def456"
    }
  ],
  "rootCause": {
    "commit": "abc123def456",
    "author": "developer@example.com",
    "message": "Add new checkout feature",
    "repository": "github.com/demo/sample-app"
  }
}
```

`404 not_found` when the start event is unknown. Links that point at events the
bridge never received are skipped silently.

## GET /api/v1/health

```json
{
  "status": "healthy",
  "version": "v0.1.0",
  "uptime": "2h30m15s",
  "checks": {"storage": "ok"}
}
```

Returns `503` with `status: unhealthy` and the error text in `checks.storage`
when the storage backend does not answer within two seconds. Suitable for both
liveness and readiness probes.

## GET /metrics

Prometheus text exposition. Bridge-specific series:

```
cdevents_received_total{type="service.deployed"}        events accepted and stored, by short type
cdevents_rejected_total{reason="validation"}            rejected events (parse, validation, payload_too_large, unreadable_body, storage)
cdevents_duplicate_total                                replayed event ids ignored
cdevents_processing_duration_seconds_bucket{le="0.01"}  histogram of parse+validate+store time
```

Standard Go runtime and process collectors are included.

## Error envelope

```json
{
  "error": "validation_error",
  "message": "CDEvent validation failed: invalid event: context.id is required"
}
```

Every request is logged with a request id, the matched route pattern, status
and duration.
