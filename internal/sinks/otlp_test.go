/*
Tests for the OTLP sink with a fake exporter: records carry the event name,
severity, body and semantic-convention attributes, the resource names the
deployed service, exporter failures surface as delivery errors, and Close
shuts the exporter down.
*/
package sinks

import (
	"context"
	"errors"
	"sync"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"

	"github.com/iamrajiv/cdevents-otel-bridge/pkg/otelbridge"
)

type fakeExporter struct {
	mu       sync.Mutex
	records  []sdklog.Record
	err      error
	shutdown bool
}

func (f *fakeExporter) Export(_ context.Context, records []sdklog.Record) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	for _, r := range records {
		f.records = append(f.records, r.Clone())
	}
	return nil
}

func (f *fakeExporter) Shutdown(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shutdown = true
	return nil
}

func (f *fakeExporter) ForceFlush(context.Context) error { return nil }

func attributeValue(record sdklog.Record, key attribute.Key) (string, bool) {
	var value string
	found := false
	record.WalkAttributes(func(kv attribute.KeyValue) bool {
		if kv.Key == key {
			value = kv.Value.String()
			found = true
			return false
		}
		return true
	})
	return value, found
}

func TestOTLPEmitsDeploymentEvent(t *testing.T) {
	exporter := &fakeExporter{}
	sink := NewOTLPWithExporter("", "9.9.9", exporter)
	n := FromResult("acme", deploymentResult("checkout", "production", "v2.4.0"))

	if err := sink.Deliver(context.Background(), n); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if sink.Name() != TypeOTLP {
		t.Fatalf("default name should be %s, got %s", TypeOTLP, sink.Name())
	}
	if len(exporter.records) != 1 {
		t.Fatalf("expected one record, got %d", len(exporter.records))
	}
	record := exporter.records[0]
	if record.EventName() != KindDeployment || record.Severity() != log.SeverityInfo || record.Body().AsString() != n.Title {
		t.Fatalf("unexpected record: name=%s severity=%v body=%s", record.EventName(), record.Severity(), record.Body().AsString())
	}
	if !record.Timestamp().Equal(n.Timestamp) {
		t.Fatalf("record timestamp should be the deployment time")
	}
	if v, ok := attributeValue(record, otelbridge.VCSRefHeadRevisionKey); !ok || v != "a1b2c3d4e5f6a7b8" {
		t.Fatalf("missing vcs revision attribute: %q %v", v, ok)
	}
	if v, ok := attributeValue(record, otelbridge.ArtifactVersionKey); !ok || v != "v2.4.0" {
		t.Fatalf("missing artifact version attribute: %q %v", v, ok)
	}
	if v, _ := attributeValue(record, "bridge.tenant"); v != "acme" {
		t.Fatalf("missing tenant attribute: %q", v)
	}
	resourceAttrs := record.Resource().Set()
	if v, ok := resourceAttrs.Value("service.name"); !ok || v.AsString() != "checkout" {
		t.Fatalf("resource should name the deployed service: %v", record.Resource())
	}
	if v, ok := resourceAttrs.Value(otelbridge.DeploymentEnvironmentNameKey); !ok || v.AsString() != "production" {
		t.Fatalf("resource should carry the environment: %v", record.Resource())
	}
	if record.InstrumentationScope().Version != "9.9.9" {
		t.Fatalf("scope version = %q", record.InstrumentationScope().Version)
	}
}

func TestOTLPSeverityAndIncidentAttributes(t *testing.T) {
	exporter := &fakeExporter{}
	sink := NewOTLPWithExporter("events", "", exporter)
	if err := sink.Deliver(context.Background(), FromResult("", incidentResult("checkout", "production", false))); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	record := exporter.records[0]
	if record.Severity() != log.SeverityError || record.EventName() != KindIncident {
		t.Fatalf("incident should be an error event: %v %s", record.Severity(), record.EventName())
	}
	if v, ok := attributeValue(record, "incident.severity"); !ok || v != "critical" {
		t.Fatalf("missing incident severity: %q", v)
	}
	if severityFor(KindRollback) != log.SeverityWarn || severityFor(KindDeploymentFailed) != log.SeverityError || severityFor(KindChange) != log.SeverityInfo {
		t.Fatal("severity mapping is wrong")
	}
}

func TestOTLPReportsExportErrorsAndCloses(t *testing.T) {
	exporter := &fakeExporter{err: errors.New("collector down")}
	sink := NewOTLPWithExporter("otlp", "", exporter)
	err := sink.Deliver(context.Background(), FromResult("", deploymentResult("checkout", "production", "v2.4.0")))
	if err == nil || !errors.Is(err, exporter.err) {
		t.Fatalf("export error should surface, got %v", err)
	}
	if Permanent(err) {
		t.Fatal("export errors are retryable")
	}
	if err := sink.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	if !exporter.shutdown {
		t.Fatal("exporter should be shut down")
	}
}
