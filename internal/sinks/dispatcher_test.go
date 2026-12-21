/*
Tests for the dispatcher: successful delivery, retries with a bounded
number of attempts, permanent errors that stop retries, per-target filters,
dropping when the queue is full, duplicate results being ignored, and a
Close that respects its deadline and cancels deliveries in progress. Retry
timers are replaced with immediate goroutines so the tests never sleep.
Workers run concurrently, so tests compare delivered kinds without assuming
an order.
*/
package sinks

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/ingest"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/metrics"
	"github.com/iamrajiv/cdevents-otel-bridge/pkg/models"
)

type fakeSink struct {
	name     string
	mu       sync.Mutex
	got      []*Notification
	failures int
	err      error
	block    chan struct{}
	started  chan struct{}
}

func (f *fakeSink) Name() string { return f.name }

func (f *fakeSink) Deliver(_ context.Context, n *Notification) error {
	if f.started != nil {
		f.started <- struct{}{}
	}
	if f.block != nil {
		<-f.block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failures > 0 {
		f.failures--
		return f.err
	}
	f.got = append(f.got, n)
	return nil
}

func (f *fakeSink) delivered() []*Notification {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*Notification(nil), f.got...)
}

type cancelableSink struct {
	started  chan struct{}
	canceled chan struct{}
}

func (s *cancelableSink) Name() string { return "cancelable" }

func (s *cancelableSink) Deliver(ctx context.Context, _ *Notification) error {
	close(s.started)
	<-ctx.Done()
	close(s.canceled)
	return ctx.Err()
}

func sortedKinds(notifications []*Notification) []string {
	kinds := make([]string, 0, len(notifications))
	for _, n := range notifications {
		kinds = append(kinds, n.Kind)
	}
	slices.Sort(kinds)
	return kinds
}

func immediate(_ time.Duration, fn func()) { go fn() }

func deploymentResult(service, environment, version string) *ingest.Result {
	ts := time.Date(2026, 1, 15, 10, 30, 0, 0, time.UTC)
	event := &cdevents.CDEvent{
		Context: cdevents.EventContext{
			Version:   "0.4.1",
			ID:        "evt-" + service + "-" + version,
			Source:    "https://ci.example.com/run/42",
			Type:      "dev.cdevents.service.deployed.0.1.1",
			Timestamp: ts,
		},
		Subject: cdevents.EventSubject{ID: service, Type: "service", Content: map[string]any{
			"environment": map[string]any{"id": environment},
			"artifactId":  service + ":" + version,
		}},
	}
	return &ingest.Result{
		Event:  event,
		Stored: cdevents.ToStoredEvent(event),
		Deployment: &models.Deployment{
			ID: service, Service: service, Environment: environment, Version: version,
			Kind: models.DeploymentKindDeployed, CommitSha: "a1b2c3d4e5f6a7b8", Branch: "main",
			Repository: "github.com/org/" + service, DeployedAt: ts, DeployedBy: "jenkins",
			EventID: event.Context.ID, PreviousVersion: "v1.0.0", PreviousCommit: "0000000000ff",
			CompareURL:  "https://github.com/org/" + service + "/compare/0000000000ff...a1b2c3d4e5f6a7b8",
			PipelineURL: "https://ci.example.com/run/42",
		},
		Current: true,
	}
}

func incidentResult(service, environment string, resolved bool) *ingest.Result {
	ts := time.Date(2026, 1, 15, 11, 0, 0, 0, time.UTC)
	event := &cdevents.CDEvent{
		Context: cdevents.EventContext{Version: "0.4.1", ID: "evt-incident-" + service, Source: "alerts", Type: "dev.cdevents.incident.detected.0.2.0", Timestamp: ts},
		Subject: cdevents.EventSubject{ID: "inc-1", Type: "incident"},
	}
	incident := &models.Incident{ID: "inc-1", Service: service, Environment: environment, Severity: "critical", Description: "latency up", Status: models.IncidentStatusDetected, DetectedAt: ts, EventID: event.Context.ID, URL: "https://alerts.example.com/inc-1"}
	if resolved {
		resolvedAt := ts.Add(20 * time.Minute)
		incident.Status = models.IncidentStatusResolved
		incident.ResolvedAt = &resolvedAt
	}
	return &ingest.Result{Event: event, Stored: cdevents.ToStoredEvent(event), Incident: incident}
}

func counter(t *testing.T, m *metrics.Metrics, sink, result string) float64 {
	t.Helper()
	families, err := m.Registry().Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, family := range families {
		if family.GetName() != "bridge_sink_deliveries_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			labels := map[string]string{}
			for _, pair := range metric.GetLabel() {
				labels[pair.GetName()] = pair.GetValue()
			}
			if labels["sink"] == sink && labels["result"] == result {
				return metric.GetCounter().GetValue()
			}
		}
	}
	return 0
}

func closeDispatcher(t *testing.T, d *Dispatcher) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestDispatcherDeliversAfterRetries(t *testing.T) {
	sink := &fakeSink{name: "test", failures: 2, err: errors.New("boom")}
	m := metrics.New()
	d := New(Config{MaxAttempts: 3}, []Target{{Sink: sink}}, WithMetrics(m), WithAfterFunc(immediate))

	d.Dispatch(context.Background(), deploymentResult("checkout", "production", "v2.4.0"))
	closeDispatcher(t, d)

	got := sink.delivered()
	if len(got) != 1 {
		t.Fatalf("expected one delivery, got %d", len(got))
	}
	if got[0].Kind != KindDeployment || got[0].Service != "checkout" || got[0].Title != "checkout v2.4.0 deployed to production" {
		t.Fatalf("unexpected notification: %+v", got[0])
	}
	if counter(t, m, "test", ResultRetried) != 2 || counter(t, m, "test", ResultDelivered) != 1 {
		t.Fatalf("unexpected metrics: retried=%v delivered=%v", counter(t, m, "test", ResultRetried), counter(t, m, "test", ResultDelivered))
	}
}

func TestDispatcherGivesUpAfterMaxAttempts(t *testing.T) {
	sink := &fakeSink{name: "flaky", failures: 10, err: errors.New("boom")}
	m := metrics.New()
	d := New(Config{MaxAttempts: 2}, []Target{{Sink: sink}}, WithMetrics(m), WithAfterFunc(immediate))

	d.Dispatch(context.Background(), deploymentResult("checkout", "production", "v2.4.0"))
	closeDispatcher(t, d)

	if len(sink.delivered()) != 0 {
		t.Fatal("delivery should not have succeeded")
	}
	if counter(t, m, "flaky", ResultRetried) != 1 || counter(t, m, "flaky", ResultFailed) != 1 {
		t.Fatalf("expected 1 retry and 1 failure, got retried=%v failed=%v", counter(t, m, "flaky", ResultRetried), counter(t, m, "flaky", ResultFailed))
	}
}

func TestDispatcherDoesNotRetryPermanentErrors(t *testing.T) {
	sink := &fakeSink{name: "strict", failures: 10, err: &StatusError{Sink: "strict", Status: 400, Body: "bad"}}
	m := metrics.New()
	d := New(Config{MaxAttempts: 5}, []Target{{Sink: sink}}, WithMetrics(m), WithAfterFunc(immediate))

	d.Dispatch(context.Background(), deploymentResult("checkout", "production", "v2.4.0"))
	closeDispatcher(t, d)

	if counter(t, m, "strict", ResultRetried) != 0 || counter(t, m, "strict", ResultFailed) != 1 {
		t.Fatalf("permanent error should fail once without retries: retried=%v failed=%v", counter(t, m, "strict", ResultRetried), counter(t, m, "strict", ResultFailed))
	}
}

func TestDispatcherFilters(t *testing.T) {
	production := &fakeSink{name: "production"}
	incidents := &fakeSink{name: "incidents"}
	everything := &fakeSink{name: "everything"}
	d := New(Config{}, []Target{
		{Sink: production, Filter: Filter{Environments: []string{"production"}}},
		{Sink: incidents, Filter: Filter{Events: []string{KindIncident, KindIncidentResolved}}},
		{Sink: everything, Filter: Filter{Events: Kinds}},
	}, WithAfterFunc(immediate))

	d.Dispatch(context.Background(), deploymentResult("checkout", "staging", "v2.4.0"))
	d.Dispatch(context.Background(), deploymentResult("checkout", "production", "v2.4.1"))
	d.Dispatch(context.Background(), incidentResult("checkout", "production", false))
	d.Dispatch(context.Background(), incidentResult("checkout", "production", true))

	pipeline := &cdevents.CDEvent{
		Context: cdevents.EventContext{Version: "0.4.1", ID: "evt-pipeline", Source: "ci", Type: "dev.cdevents.pipelinerun.finished.0.2.0", Timestamp: time.Now()},
		Subject: cdevents.EventSubject{ID: "run-1", Type: "pipelineRun", Content: map[string]any{"pipelineName": "build", "outcome": "success"}},
	}
	d.Dispatch(context.Background(), &ingest.Result{Event: pipeline, Stored: cdevents.ToStoredEvent(pipeline)})
	closeDispatcher(t, d)

	if got := production.delivered(); len(got) != 3 {
		t.Fatalf("production sink should receive the production deployment and both incidents, got %d", len(got))
	}
	if got := sortedKinds(incidents.delivered()); !slices.Equal(got, []string{KindIncident, KindIncidentResolved}) {
		t.Fatalf("incident sink should receive both incident kinds, got %v", got)
	}
	if got := sortedKinds(everything.delivered()); !slices.Equal(got, []string{KindDeployment, KindDeployment, KindEvent, KindIncident, KindIncidentResolved}) {
		t.Fatalf("catch-all sink should receive all five notifications including the raw event, got %v", got)
	}
}

func TestDispatcherDropsWhenQueueIsFull(t *testing.T) {
	sink := &fakeSink{name: "slow", block: make(chan struct{}), started: make(chan struct{}, 1)}
	m := metrics.New()
	d := New(Config{QueueSize: 1, Workers: 1}, []Target{{Sink: sink}}, WithMetrics(m), WithAfterFunc(immediate))

	d.Dispatch(context.Background(), deploymentResult("a", "production", "v1"))
	<-sink.started
	d.Dispatch(context.Background(), deploymentResult("b", "production", "v1"))
	d.Dispatch(context.Background(), deploymentResult("c", "production", "v1"))

	if counter(t, m, "slow", ResultDropped) != 1 {
		t.Fatalf("expected exactly one drop, got %v", counter(t, m, "slow", ResultDropped))
	}
	close(sink.block)
	closeDispatcher(t, d)

	if len(sink.delivered()) != 2 {
		t.Fatalf("expected the first two notifications delivered, got %d", len(sink.delivered()))
	}
}

func TestDispatcherIgnoresDuplicatesAndNil(t *testing.T) {
	sink := &fakeSink{name: "test"}
	d := New(Config{}, []Target{{Sink: sink}}, WithAfterFunc(immediate))
	result := deploymentResult("checkout", "production", "v2.4.0")
	result.Duplicate = true
	d.Dispatch(context.Background(), result)
	d.Dispatch(context.Background(), nil)
	closeDispatcher(t, d)
	if len(sink.delivered()) != 0 {
		t.Fatal("duplicates must not reach sinks")
	}
}

func TestDispatcherCloseHonorsDeadline(t *testing.T) {
	sink := &fakeSink{name: "stuck", block: make(chan struct{}), started: make(chan struct{}, 1)}
	d := New(Config{Workers: 1}, []Target{{Sink: sink}}, WithAfterFunc(immediate))
	d.Dispatch(context.Background(), deploymentResult("checkout", "production", "v2.4.0"))
	<-sink.started

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := d.Close(ctx)
	close(sink.block)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline error, got %v", err)
	}
}

func TestDispatcherCloseCancelsDeliveriesInProgress(t *testing.T) {
	sink := &cancelableSink{started: make(chan struct{}), canceled: make(chan struct{})}
	m := metrics.New()
	d := New(Config{Workers: 1}, []Target{{Sink: sink, Timeout: time.Minute}}, WithMetrics(m), WithAfterFunc(immediate))
	d.Dispatch(context.Background(), deploymentResult("checkout", "production", "v2.4.0"))
	<-sink.started

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := d.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline error, got %v", err)
	}
	select {
	case <-sink.canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("close should cancel the delivery in progress")
	}
	d.workers.Wait()
	if counter(t, m, "cancelable", ResultDropped) != 1 || counter(t, m, "cancelable", ResultRetried) != 0 {
		t.Fatalf("a canceled delivery should be dropped, not retried: dropped=%v retried=%v", counter(t, m, "cancelable", ResultDropped), counter(t, m, "cancelable", ResultRetried))
	}
}

func TestBackoffGrowsAndCaps(t *testing.T) {
	d := New(Config{InitialBackoff: 100 * time.Millisecond, MaxBackoff: 350 * time.Millisecond}, nil)
	defer closeDispatcher(t, d)
	first := d.backoff(1)
	if first < 80*time.Millisecond || first > 120*time.Millisecond {
		t.Fatalf("first backoff outside jitter range: %v", first)
	}
	capped := d.backoff(10)
	if capped > 420*time.Millisecond {
		t.Fatalf("backoff should be capped near 350ms, got %v", capped)
	}
}
