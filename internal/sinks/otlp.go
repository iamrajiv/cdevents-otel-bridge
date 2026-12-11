/*
OTLP sink: emits one OpenTelemetry log record per notification so any
OTLP-capable backend (an OpenTelemetry Collector, Grafana Loki, Elastic,
Datadog, Dynatrace, ...) receives deployments as events without a
vendor-specific integration.

Each record has event.name set to the notification kind, the title as body,
a severity that reflects the kind (error for incidents and failed
deployments, warn for rollbacks, info otherwise) and the same semantic
convention attributes the span processor adds (deployment.*, vcs.*,
cicd.*, artifact.*). Records are attributed to the deployed service: a
logger provider per service and environment carries service.name and
deployment.environment.name as resource attributes.

Exports are synchronous and serialized so the dispatcher sees the real
outcome and can retry: a small processor exports on emit and hands the
exporter's error back through the context.
*/
package sinks

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"

	"github.com/iamrajiv/cdevents-otel-bridge/pkg/otelbridge"
)

const (
	ProtocolGRPC = "grpc"
	ProtocolHTTP = "http"

	scopeName = "github.com/iamrajiv/cdevents-otel-bridge/internal/sinks"
)

type OTLPOptions struct {
	Name     string
	Endpoint string
	Protocol string
	Insecure bool
	Headers  map[string]string
	Version  string
}

type OTLP struct {
	name      string
	version   string
	exporter  sdklog.Exporter
	exportMu  *sync.Mutex
	mu        sync.Mutex
	providers map[string]*sdklog.LoggerProvider
}

type exportErrorKey struct{}

type syncProcessor struct {
	exporter sdklog.Exporter
	mu       *sync.Mutex
}

func (p *syncProcessor) OnEmit(ctx context.Context, record *sdklog.Record) error {
	p.mu.Lock()
	err := p.exporter.Export(ctx, []sdklog.Record{*record})
	p.mu.Unlock()
	if target, ok := ctx.Value(exportErrorKey{}).(*error); ok {
		*target = err
	}
	return nil
}

func (p *syncProcessor) Enabled(context.Context, sdklog.EnabledParameters) bool { return true }

func (p *syncProcessor) Shutdown(context.Context) error { return nil }

func (p *syncProcessor) ForceFlush(ctx context.Context) error { return p.exporter.ForceFlush(ctx) }

func NewOTLP(ctx context.Context, opts OTLPOptions) (*OTLP, error) {
	exporter, err := newLogExporter(ctx, opts)
	if err != nil {
		return nil, err
	}
	return NewOTLPWithExporter(opts.Name, opts.Version, exporter), nil
}

func NewOTLPWithExporter(name, version string, exporter sdklog.Exporter) *OTLP {
	if name == "" {
		name = TypeOTLP
	}
	if version == "" {
		version = "dev"
	}
	return &OTLP{
		name:      name,
		version:   version,
		exporter:  exporter,
		exportMu:  &sync.Mutex{},
		providers: make(map[string]*sdklog.LoggerProvider),
	}
}

func newLogExporter(ctx context.Context, opts OTLPOptions) (sdklog.Exporter, error) {
	endpoint := strings.TrimSpace(opts.Endpoint)
	if endpoint == "" {
		return nil, errors.New("otlp sink: endpoint is required")
	}
	isURL := strings.Contains(endpoint, "://")

	switch strings.ToLower(opts.Protocol) {
	case "", ProtocolGRPC:
		var grpcOpts []otlploggrpc.Option
		if isURL {
			grpcOpts = append(grpcOpts, otlploggrpc.WithEndpointURL(endpoint))
		} else {
			grpcOpts = append(grpcOpts, otlploggrpc.WithEndpoint(endpoint))
			if opts.Insecure {
				grpcOpts = append(grpcOpts, otlploggrpc.WithInsecure())
			}
		}
		if len(opts.Headers) > 0 {
			grpcOpts = append(grpcOpts, otlploggrpc.WithHeaders(opts.Headers))
		}
		exporter, err := otlploggrpc.New(ctx, grpcOpts...)
		if err != nil {
			return nil, fmt.Errorf("otlp sink: %w", err)
		}
		return exporter, nil
	case ProtocolHTTP:
		var httpOpts []otlploghttp.Option
		if isURL {
			httpOpts = append(httpOpts, otlploghttp.WithEndpointURL(endpoint))
		} else {
			httpOpts = append(httpOpts, otlploghttp.WithEndpoint(endpoint))
			if opts.Insecure {
				httpOpts = append(httpOpts, otlploghttp.WithInsecure())
			}
		}
		if len(opts.Headers) > 0 {
			httpOpts = append(httpOpts, otlploghttp.WithHeaders(opts.Headers))
		}
		exporter, err := otlploghttp.New(ctx, httpOpts...)
		if err != nil {
			return nil, fmt.Errorf("otlp sink: %w", err)
		}
		return exporter, nil
	default:
		return nil, fmt.Errorf("otlp sink: unsupported protocol %q (grpc or http)", opts.Protocol)
	}
}

func (o *OTLP) Name() string { return o.name }

func (o *OTLP) Deliver(ctx context.Context, n *Notification) error {
	logger := o.provider(n.Service, n.Environment).Logger(scopeName, log.WithInstrumentationVersion(o.version))

	var record log.Record
	ts := n.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	record.SetTimestamp(ts)
	record.SetObservedTimestamp(time.Now())
	record.SetEventName(n.Kind)
	record.SetSeverity(severityFor(n.Kind))
	record.SetSeverityText(severityFor(n.Kind).String())
	record.SetBody(attribute.StringValue(n.Title))
	record.AddAttributes(recordAttributes(n)...)

	var exportErr error
	logger.Emit(context.WithValue(ctx, exportErrorKey{}, &exportErr), record)
	if exportErr != nil {
		return fmt.Errorf("%s: %w", o.name, exportErr)
	}
	return nil
}

func (o *OTLP) provider(service, environment string) *sdklog.LoggerProvider {
	key := service + "\x00" + environment
	o.mu.Lock()
	defer o.mu.Unlock()
	if provider, ok := o.providers[key]; ok {
		return provider
	}
	attrs := []attribute.KeyValue{attribute.String("service.name", firstNonEmpty(service, "unknown_service"))}
	if environment != "" {
		attrs = append(attrs, otelbridge.DeploymentEnvironmentNameKey.String(environment))
	}
	provider := sdklog.NewLoggerProvider(
		sdklog.WithResource(resource.NewSchemaless(attrs...)),
		sdklog.WithProcessor(&syncProcessor{exporter: o.exporter, mu: o.exportMu}),
	)
	o.providers[key] = provider
	return provider
}

func (o *OTLP) Close(ctx context.Context) error {
	o.mu.Lock()
	providers := make([]*sdklog.LoggerProvider, 0, len(o.providers))
	for _, provider := range o.providers {
		providers = append(providers, provider)
	}
	o.mu.Unlock()

	var errs []error
	for _, provider := range providers {
		if err := provider.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if err := o.exporter.Shutdown(ctx); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func severityFor(kind string) log.Severity {
	switch kind {
	case KindIncident, KindDeploymentFailed:
		return log.SeverityError
	case KindRollback:
		return log.SeverityWarn
	default:
		return log.SeverityInfo
	}
}

func recordAttributes(n *Notification) []attribute.KeyValue {
	attrs := []attribute.KeyValue{
		attribute.String("bridge.notification.kind", n.Kind),
	}
	if n.Tenant != "" {
		attrs = append(attrs, attribute.String("bridge.tenant", n.Tenant))
	}
	if n.Event != nil {
		attrs = append(attrs, attribute.String("cdevents.event.type", n.Event.Context.Type))
		attrs = append(attrs, otelbridge.CDEventsEventIDKey.String(n.Event.Context.ID))
	}
	if n.URL != "" {
		attrs = append(attrs, attribute.String("bridge.notification.url", n.URL))
	}
	if d := n.Deployment; d != nil {
		attrs = append(attrs, otelbridge.Attributes(d)...)
	}
	if i := n.Incident; i != nil {
		attrs = append(attrs,
			attribute.String("incident.id", i.ID),
			attribute.String("incident.severity", i.Severity),
			attribute.String("incident.status", i.Status),
		)
		if i.Description != "" {
			attrs = append(attrs, attribute.String("incident.description", i.Description))
		}
	}
	if c := n.Change; c != nil {
		attrs = append(attrs,
			attribute.String("change.id", c.ID),
			attribute.String("change.kind", c.Kind),
		)
		if c.Actor != "" {
			attrs = append(attrs, attribute.String("change.actor", c.Actor))
		}
		if c.Service != "" {
			attrs = append(attrs, attribute.String("deployment.name", c.Service))
		}
	}
	return attrs
}
