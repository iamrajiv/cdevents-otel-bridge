/*
Unit tests for SpanProcessor using a real tracer provider and the SDK's
in-memory exporter, so the attributes are checked on exported spans exactly
as a backend would see them.
*/
package otelbridge

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.24.0"

	"github.com/iamrajiv/cdevents-otel-bridge/pkg/models"
)

var deployedAt = time.Date(2024, 1, 15, 10, 30, 0, 0, time.UTC)

func sampleDeployment() *models.Deployment {
	return &models.Deployment{
		ID: "dep-1", Service: "checkout", Version: "v1.2.3", CommitSha: "abc123", Environment: "production",
		Kind: models.DeploymentKindDeployed, Status: models.DeploymentStatusSucceeded,
		ArtifactID: "pkg:docker/org/checkout@v1.2.3", ArtifactDigest: "sha256:0123",
		PipelineID: "build-42", PipelineURL: "https://ci.example.com/runs/42",
		Repository: "github.com/org/checkout", Branch: "main", ChangeID: "77",
		DeployedAt: deployedAt, DeployedBy: "jenkins", EventID: "evt-1",
	}
}

func newProvider(t *testing.T, serviceName string, processor sdktrace.SpanProcessor) (*sdktrace.TracerProvider, *tracetest.InMemoryExporter) {
	t.Helper()

	exporter := tracetest.NewInMemoryExporter()
	attrs := []attribute.KeyValue{}
	if serviceName != "" {
		attrs = append(attrs, semconv.ServiceName(serviceName))
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithResource(resource.NewWithAttributes(semconv.SchemaURL, attrs...)),
		sdktrace.WithSpanProcessor(processor),
		sdktrace.WithSyncer(exporter),
	)
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	return tp, exporter
}

func exportedAttributes(t *testing.T, exporter *tracetest.InMemoryExporter) map[attribute.Key]attribute.Value {
	t.Helper()
	spans := exporter.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("expected 1 exported span, got %d", len(spans))
	}
	result := make(map[attribute.Key]attribute.Value)
	for _, attr := range spans[0].Attributes {
		result[attr.Key] = attr.Value
	}
	return result
}

func startSpan(tp *sdktrace.TracerProvider) {
	_, span := tp.Tracer("test").Start(context.Background(), "op")
	span.End()
}

func TestSpanProcessorAddsSemanticConventionAttributes(t *testing.T) {
	resolver := ResolverFunc(func(_ context.Context, service string) (*models.Deployment, error) {
		if service != "checkout" {
			t.Errorf("resolver asked for %q, want checkout", service)
		}
		return sampleDeployment(), nil
	})

	processor := NewSpanProcessor(resolver, WithRecentWindow(0))
	tp, exporter := newProvider(t, "checkout", processor)
	startSpan(tp)

	attrs := exportedAttributes(t, exporter)
	want := map[attribute.Key]string{
		DeploymentEnvironmentNameKey: "production",
		DeploymentIDKey:              "dep-1",
		DeploymentNameKey:            "checkout",
		DeploymentStatusKey:          "succeeded",
		DeploymentKindKey:            "deployed",
		VCSRefHeadRevisionKey:        "abc123",
		VCSRefHeadNameKey:            "main",
		VCSRepositoryURLFullKey:      "https://github.com/org/checkout",
		VCSRepositoryNameKey:         "checkout",
		VCSChangeIDKey:               "77",
		CICDPipelineRunIDKey:         "build-42",
		CICDPipelineRunURLFullKey:    "https://ci.example.com/runs/42",
		ArtifactVersionKey:           "v1.2.3",
		ArtifactPurlKey:              "pkg:docker/org/checkout@v1.2.3",
		ArtifactHashKey:              "sha256:0123",
		DeploymentDeployedAtKey:      "2024-01-15T10:30:00Z",
		DeploymentDeployedByKey:      "jenkins",
		CDEventsEventIDKey:           "evt-1",
	}
	for key, value := range want {
		if attrs[key].AsString() != value {
			t.Errorf("%s = %q, want %q", key, attrs[key].AsString(), value)
		}
	}
	if _, ok := attrs[LegacyDeploymentVersionKey]; ok {
		t.Error("legacy attributes must be opt-in")
	}
	if _, ok := attrs[DeploymentAgeSecondsKey]; ok {
		t.Error("age attributes are disabled with a zero window")
	}
	if len(attrs) != len(want) {
		t.Errorf("expected exactly %d attributes, got %d: %v", len(want), len(attrs), attrs)
	}
}

func TestSpanProcessorLegacyAndAgeAttributes(t *testing.T) {
	resolver := ResolverFunc(func(context.Context, string) (*models.Deployment, error) { return sampleDeployment(), nil })
	processor := NewSpanProcessor(resolver, WithLegacyAttributes(), WithRecentWindow(10*time.Minute))
	processor.now = func() time.Time { return deployedAt.Add(4 * time.Minute) }

	tp, exporter := newProvider(t, "checkout", processor)
	startSpan(tp)

	attrs := exportedAttributes(t, exporter)
	for key, value := range map[attribute.Key]string{
		LegacyDeploymentVersionKey:     "v1.2.3",
		LegacyDeploymentCommitKey:      "abc123",
		LegacyDeploymentEnvironmentKey: "production",
		LegacyDeploymentPipelineIDKey:  "build-42",
		LegacyDeploymentRepositoryKey:  "github.com/org/checkout",
		LegacyDeploymentBranchKey:      "main",
		LegacyDeploymentEventIDKey:     "evt-1",
	} {
		if attrs[key].AsString() != value {
			t.Errorf("%s = %q, want %q", key, attrs[key].AsString(), value)
		}
	}
	if attrs[DeploymentAgeSecondsKey].AsInt64() != 240 {
		t.Errorf("age = %d, want 240", attrs[DeploymentAgeSecondsKey].AsInt64())
	}
	if !attrs[DeploymentRecentKey].AsBool() {
		t.Error("deployment should be recent inside the window")
	}

	processor.now = func() time.Time { return deployedAt.Add(time.Hour) }
	exporter.Reset()
	startSpan(tp)
	attrs = exportedAttributes(t, exporter)
	if attrs[DeploymentRecentKey].AsBool() {
		t.Error("deployment should not be recent after the window")
	}
	if attrs[DeploymentAgeSecondsKey].AsInt64() != 3600 {
		t.Errorf("age = %d, want 3600", attrs[DeploymentAgeSecondsKey].AsInt64())
	}
}

func TestAttributesRepositoryFallbackAndDefaults(t *testing.T) {
	d := &models.Deployment{Repository: "my-monorepo", Version: "1.0", EventID: "e"}
	attrs := Attributes(d)
	got := map[attribute.Key]string{}
	for _, a := range attrs {
		got[a.Key] = a.Value.AsString()
	}
	if got[VCSRepositoryNameKey] != "my-monorepo" {
		t.Errorf("non-URL repository should become vcs.repository.name, got %q", got[VCSRepositoryNameKey])
	}
	if _, ok := got[VCSRepositoryURLFullKey]; ok {
		t.Error("non-URL repository must not produce vcs.repository.url.full")
	}
	if got[DeploymentIDKey] != "e" {
		t.Error("deployment.id should fall back to the event id")
	}
	if got[DeploymentStatusKey] != models.DeploymentStatusSucceeded {
		t.Error("status should default to succeeded")
	}
	if _, ok := got[ArtifactPurlKey]; ok {
		t.Error("no purl without an artifact id")
	}
	if Attributes(nil) != nil || LegacyAttributes(nil) != nil || AgeAttributes(nil, time.Now(), time.Minute) != nil {
		t.Error("nil deployment should give nil attributes")
	}
	future := &models.Deployment{DeployedAt: time.Now().Add(time.Hour)}
	age := AgeAttributes(future, time.Now(), time.Minute)
	if age[0].Value.AsInt64() != 0 || !age[1].Value.AsBool() {
		t.Errorf("future deployment age should clamp to 0 and be recent: %v", age)
	}
}

func TestSpanProcessorServiceNameOverride(t *testing.T) {
	var asked string
	resolver := ResolverFunc(func(_ context.Context, service string) (*models.Deployment, error) {
		asked = service
		return &models.Deployment{Version: "v1"}, nil
	})

	tp, exporter := newProvider(t, "resource-name", NewSpanProcessor(resolver, WithServiceName("override")))
	startSpan(tp)

	if asked != "override" {
		t.Errorf("resolver asked for %q, want override", asked)
	}
	if exportedAttributes(t, exporter)[ArtifactVersionKey].AsString() != "v1" {
		t.Error("expected artifact.version attribute")
	}
}

func TestSpanProcessorSkipsWithoutServiceName(t *testing.T) {
	called := false
	resolver := ResolverFunc(func(context.Context, string) (*models.Deployment, error) {
		called = true
		return &models.Deployment{Version: "v1"}, nil
	})

	tp, exporter := newProvider(t, "", NewSpanProcessor(resolver))
	startSpan(tp)

	if called {
		t.Error("resolver should not be called without a service name")
	}
	if len(exportedAttributes(t, exporter)) != 0 {
		t.Error("expected no attributes")
	}
}

func TestSpanProcessorNoAttributesOnErrors(t *testing.T) {
	for name, err := range map[string]error{"not found": ErrNotFound, "other": errors.New("boom")} {
		t.Run(name, func(t *testing.T) {
			resolver := ResolverFunc(func(context.Context, string) (*models.Deployment, error) { return nil, err })
			tp, exporter := newProvider(t, "svc", NewSpanProcessor(resolver))
			startSpan(tp)

			if attrs := exportedAttributes(t, exporter); len(attrs) != 0 {
				t.Errorf("expected no attributes, got %v", attrs)
			}
		})
	}
}

func TestSpanProcessorLookupTimeout(t *testing.T) {
	resolver := ResolverFunc(func(ctx context.Context, _ string) (*models.Deployment, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})

	tp, exporter := newProvider(t, "svc", NewSpanProcessor(resolver, WithLookupTimeout(30*time.Millisecond)))

	start := time.Now()
	startSpan(tp)

	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Errorf("span start blocked for %v", elapsed)
	}
	if attrs := exportedAttributes(t, exporter); len(attrs) != 0 {
		t.Errorf("expected no attributes, got %v", attrs)
	}
}

func TestSpanProcessorNilSafety(t *testing.T) {
	p := NewSpanProcessor(nil)
	p.OnStart(context.Background(), nil)
	p.OnEnd(nil)
	if err := p.Shutdown(context.Background()); err != nil {
		t.Error(err)
	}
	if err := p.ForceFlush(context.Background()); err != nil {
		t.Error(err)
	}
}
