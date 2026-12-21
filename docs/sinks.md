# Sinks

Sinks push what the bridge learns to the tools your team already watches.
Deployments become Grafana annotations and Honeycomb markers, incidents reach
Slack or PagerDuty, and every event can be forwarded as an OpenTelemetry log
record, a signed webhook or a CDEvent for another consumer.

Sinks are optional. With none configured the bridge behaves exactly as before.

| Type | What appears there |
|------|--------------------|
| `grafana` | An annotation on dashboards, tagged with kind, service, environment and version or severity |
| `honeycomb` | A marker on query graphs |
| `otlp` | One OpenTelemetry log record per notification, for any OTLP backend |
| `webhook` | The full notification as JSON, signed with HMAC-SHA256 |
| `slack` | A short message through an incoming webhook |
| `pagerduty` | A Change Event next to the alerts it may have caused |
| `cdevents` | The original CDEvent, sent on as a CloudEvent in binary mode |

## Quick example

Annotate every Grafana dashboard with production deployments and rollbacks,
and post incidents to Slack:

```yaml
sinks:
  targets:
    - type: grafana
      url: http://grafana:3000
      tokenEnv: GRAFANA_TOKEN
      events: [deployment, rollback]
      environments: [production]
    - type: slack
      urlEnv: SLACK_WEBHOOK_URL
      events: [incident, incident_resolved]
```

Without a configuration file, environment variables add the common sinks:

```bash
BRIDGE_GRAFANA_URL=http://grafana:3000 \
BRIDGE_GRAFANA_TOKEN=glsa_... \
BRIDGE_SLACK_WEBHOOK_URL=https://hooks.slack.com/services/T000/B000/XXXX \
./bin/bridge
```

## What gets sent

Every accepted event becomes one notification. Its kind says what happened:

| Kind | Produced by |
|------|-------------|
| `deployment` | `service.deployed` and `service.upgraded`, and successful deployments from the webhook adapters |
| `rollback` | `service.rolledback` |
| `deployment_failed` | A failed deployment reported by the GitHub or GitLab adapter |
| `removal` | `service.removed` |
| `incident` | `incident.detected` and `incident.reported` |
| `incident_resolved` | `incident.resolved` |
| `change` | Other `dev.cdeventsx.*` change events, such as feature flag or configuration changes |
| `event` | Every other CDEvent: pipeline runs, merged changes, builds and so on |

A replayed event id is a duplicate: it is stored once and never sent again.

Each notification carries a title (for example `checkout v2.4.0 deployed to
production`), descriptive lines (deployer, commit, previous version, compare
and pipeline links), a link, tags and the underlying deployment, incident or
change record. Each sink renders it in its own format.

## Filters

Each target receives only the notifications that match all of its filters.

| Field | Matches | When empty |
|-------|---------|------------|
| `events` | Notification kinds from the table above | Every kind except `event` |
| `services` | Exact service names | Every service |
| `environments` | Exact environment names | Every environment |

The `event` kind is opt-in because it can be noisy: list it in `events` to
receive pipeline runs and other raw CDEvents.

## Target fields

| Field | Used by | Notes |
|-------|---------|-------|
| `type` | all | Required. One of the seven types above |
| `name` | all | Defaults to the type. Must be unique; it is the `sink` label in metrics and logs |
| `url` / `urlEnv` | `grafana`, `honeycomb`, `webhook`, `slack`, `pagerduty`, `cdevents` | Required for `grafana`, `webhook`, `slack` and `cdevents`. Honeycomb defaults to `https://api.honeycomb.io`, PagerDuty to `https://events.pagerduty.com` |
| `token` / `tokenEnv` | `grafana`, `honeycomb`, `pagerduty` | Grafana service account token (optional), Honeycomb API key (required), PagerDuty routing key (required) |
| `secret` / `secretEnv` | `webhook` | Key for the `X-Bridge-Signature-256` HMAC |
| `endpoint` | `otlp` | Required. `host:port`, or a full URL whose scheme decides TLS |
| `protocol` | `otlp` | `grpc` (default) or `http` |
| `insecure` | `otlp` | For `host:port` endpoints: connect without TLS |
| `headers` | `otlp`, `webhook`, `cdevents` | Extra static headers, for receivers with their own authentication |
| `dataset` | `honeycomb` | Defaults to `__all__`, which puts markers on every dataset of the environment |
| `dashboardUID`, `panelId` | `grafana` | Pin annotations to one dashboard or panel instead of the organization |
| `events`, `services`, `environments` | all | Filters, see above |
| `timeout` | all | Seconds allowed for one delivery attempt. Defaults to 10 |

The `...Env` variants name an environment variable that holds the value, so
secrets stay out of the file. Naming a variable that is not set is a startup
error, as is a missing required field, an unknown type or event kind, or a
duplicate name.

## Sink by sink

### Grafana

Creates an annotation through the Grafana HTTP API (`POST /api/annotations`).
Tags look like `deployment`, `service:checkout`, `environment:production`,
`version:v2.4.0`, so a dashboard annotation query that filters by tags can
show one service or one environment. A resolved incident becomes a region
from detection to resolution.

Authenticate with a service account token that can write annotations, or put
basic auth credentials in the URL (`http://user:pass@grafana:3000`).

```yaml
sinks:
  targets:
    - type: grafana
      url: http://grafana:3000
      tokenEnv: GRAFANA_TOKEN
      dashboardUID: checkout-overview
      panelId: 2
      services: [checkout]
```

### Honeycomb

Creates a marker through the Markers API. The marker type is the kind, the
message is the title and the URL is the notification link. A resolved
incident gets a start and an end time.

```yaml
sinks:
  targets:
    - type: honeycomb
      tokenEnv: HONEYCOMB_API_KEY
      dataset: checkout
```

### OTLP

Emits one log record per notification to any OTLP receiver, such as an
OpenTelemetry Collector, Grafana Loki, Elastic, Datadog or Dynatrace.

- `event.name` is the kind and the body is the title.
- Severity is error for `incident` and `deployment_failed`, warn for
  `rollback` and info for everything else.
- The resource names the deployed service (`service.name`) and its
  environment (`deployment.environment.name`), so records sit next to that
  service's own telemetry.
- Attributes are the same `deployment.*`, `vcs.*`, `cicd.*` and `artifact.*`
  semantic-convention attributes the span processor adds, plus
  `bridge.notification.kind`, `cdevents.event.type`, `cdevents.event.id`, and
  `incident.*` or `change.*` details.

Each record is exported as soon as it is emitted, so a collector that is down
shows up as a failed delivery and is retried.

```yaml
sinks:
  targets:
    - type: otlp
      endpoint: otel-collector:4317
      insecure: true
    - name: otlp-http
      type: otlp
      protocol: http
      endpoint: https://otlp.example.com:4318
      headers:
        Authorization: Bearer example-token
```

### Webhook

Posts the full notification as JSON to any HTTP endpoint:

```json
{
  "kind": "deployment",
  "tenant": "default",
  "timestamp": "2026-01-15T10:30:00Z",
  "service": "checkout",
  "environment": "production",
  "title": "checkout v2.4.0 deployed to production",
  "text": "Deployed by jenkins\nCommit a1b2c3d4e5f6 on main",
  "url": "https://github.com/org/checkout/compare/0000000000ff...a1b2c3d4e5f6",
  "tags": ["deployment", "service:checkout", "environment:production", "version:v2.4.0"],
  "deployment": {"service": "checkout", "environment": "production", "version": "v2.4.0"},
  "event": {"context": {"id": "evt-42", "type": "dev.cdevents.service.deployed.0.1.1"}}
}
```

The `text`, `deployment` and `event` values are shortened here; real
deliveries carry every descriptive line, every field of the deployment record
and the original CDEvent. Incidents and changes carry an `incident` or
`change` object instead of `deployment`. `tenant` is the tenant of the API key
or webhook secret that sent the event (`default` without one).

| Header | Value |
|--------|-------|
| `X-Bridge-Event` | The kind |
| `X-Bridge-Delivery` | The CDEvent id. It stays the same across retries, so receivers can deduplicate |
| `X-Bridge-Timestamp` | When this attempt was sent (RFC 3339) |
| `X-Bridge-Signature-256` | `sha256=<hex>`, an HMAC-SHA256 of the raw body with the configured secret. Sent only when a secret is set |

```yaml
sinks:
  targets:
    - name: audit
      type: webhook
      url: https://audit.example.com/hooks/deployments
      secretEnv: AUDIT_WEBHOOK_SECRET
      timeout: 5
```

To verify a delivery, compute the HMAC over the raw request body before
parsing it, and compare in constant time:

```go
func valid(secret string, body []byte, header string) bool {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(want), []byte(header))
}
```

This is the same format GitHub uses, so existing GitHub signature checks work
unchanged.

### Slack

Posts to a Slack [incoming webhook](https://api.slack.com/messaging/webhooks):
the title in bold, the descriptive lines below it and a "Details" link.

```yaml
sinks:
  targets:
    - type: slack
      urlEnv: SLACK_WEBHOOK_URL
      events: [deployment, rollback, deployment_failed, incident, incident_resolved]
      environments: [production]
```

### PagerDuty

Sends a Change Event to the PagerDuty Events API v2
(`POST /v2/change/enqueue`). The summary is the title, the custom details
carry the kind, service, environment, version, commit, deployer and previous
version (severity and status for incidents), and the link points to the
compare or pipeline URL. The routing key comes from a Change Events
integration on the PagerDuty service.

```yaml
sinks:
  targets:
    - type: pagerduty
      tokenEnv: PAGERDUTY_ROUTING_KEY
      events: [deployment, rollback, deployment_failed]
      services: [checkout, payments]
```

### CDEvents

Forwards the original CDEvent as a CloudEvent in HTTP binary mode: `ce-id`,
`ce-type`, `ce-source`, `ce-time` and `ce-subject` headers, with the CDEvent
as the JSON body. Use it to feed another bridge (`/api/v1/events` accepts
binary mode), a CDEvents-aware pipeline tool or any CloudEvents receiver.

To forward everything, list every kind, including `event`:

```yaml
sinks:
  targets:
    - name: downstream-bridge
      type: cdevents
      url: http://bridge.other-cluster:8080/api/v1/events
      headers:
        X-API-Key: example-key
      events: [deployment, rollback, deployment_failed, removal, incident, incident_resolved, change, event]
```

## Delivery

Sending never slows down ingestion. The bridge answers the CI/CD tool as soon
as the event is stored; deliveries happen in the background.

- **Queue**: matching notifications wait in one in-memory queue shared by all
  targets (`sinks.queueSize`, default 1024). When it is full, new
  notifications are dropped and counted rather than making ingestion wait.
- **Workers**: `sinks.workers` (default 4) deliver in parallel, so the order
  in which a sink receives notifications is not guaranteed.
- **Retries**: a failed attempt is retried with exponential backoff (0.5 s,
  doubling up to 30 s, with ±20% jitter) until `sinks.maxAttempts` (default
  5) attempts have been made.
- **Permanent errors** are not retried: a 4xx response other than 408 and
  429, an invalid URL or a payload that cannot be encoded.
- **Shutdown**: on SIGINT or SIGTERM the bridge stops accepting events and
  waits for queued deliveries and pending retries, within the 15 s graceful
  shutdown timeout. Deliveries still running when it expires are canceled,
  and the log reports how many notifications were not delivered.

The queue is not persisted: notifications that are still queued when the
bridge stops are lost. Events themselves are stored, so they remain available
through the API.

```yaml
sinks:
  queueSize: 4096
  workers: 8
  maxAttempts: 3
  targets:
    - type: slack
      urlEnv: SLACK_WEBHOOK_URL
```

## Metrics

| Metric | Meaning |
|--------|---------|
| `bridge_sink_deliveries_total{sink,result}` | Delivery attempts by outcome: `delivered`, `retried`, `failed` (permanent error or out of attempts) or `dropped` (queue full, or canceled at shutdown) |
| `bridge_sink_queue_depth` | Notifications waiting for a worker |

An alert on failing sinks:

```promql
sum by (sink) (rate(bridge_sink_deliveries_total{result=~"failed|dropped"}[10m])) > 0
```

## Environment variables

Each variable adds one sink on top of any in the file:

| Variable | Adds | Name |
|----------|------|------|
| `BRIDGE_GRAFANA_URL`, with optional `BRIDGE_GRAFANA_TOKEN` | Grafana annotations | `grafana-env` |
| `BRIDGE_SLACK_WEBHOOK_URL` | Slack messages | `slack-env` |
| `BRIDGE_SINK_WEBHOOK_URL`, with optional `BRIDGE_SINK_WEBHOOK_SECRET` | Signed webhook | `webhook-env` |
| `BRIDGE_SINK_OTLP_ENDPOINT` | OTLP log records over gRPC, plain text unless the endpoint is an `https://` URL | `otlp-env` |

Sinks added this way use the default filters: every kind except `event`, for
every service and environment.
