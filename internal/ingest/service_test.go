/*
Unit tests for the ingest pipeline: validation, duplicate handling,
deployment derivation with previous version and compare URL, removal,
incident lifecycle, custom changes, and dispatcher notification.
*/
package ingest

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/storage"
	"github.com/iamrajiv/cdevents-otel-bridge/pkg/models"
)

type recordingDispatcher struct {
	results []*Result
}

func (r *recordingDispatcher) Dispatch(_ context.Context, result *Result) {
	r.results = append(r.results, result)
}

func newService(t *testing.T) (*Service, storage.Storage, *recordingDispatcher) {
	t.Helper()
	store := storage.NewMemoryStorage()
	dispatcher := &recordingDispatcher{}
	svc := NewService(store,
		WithDispatcher(dispatcher),
		WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
	)
	return svc, store, dispatcher
}

func parse(t *testing.T, raw string) *cdevents.CDEvent {
	t.Helper()
	event, err := cdevents.Parse([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return event
}

func deployed(id, service, env, version, commit, ts string) string {
	return `{"context": {"id": "` + id + `", "source": "ci", "type": "dev.cdevents.service.deployed.0.1.1", "timestamp": "` + ts + `"},
		"subject": {"id": "` + service + `", "type": "service", "content": {"environment": {"id": "` + env + `"}, "artifactId": "` + service + `:` + version + `"}},
		"customData": {"commitSha": "` + commit + `", "repository": "github.com/org/` + service + `"}}`
}

func TestIngestValidation(t *testing.T) {
	svc, _, dispatcher := newService(t)
	_, err := svc.Ingest(context.Background(), parse(t, `{"context": {"id": "x"}, "subject": {}}`))
	if !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("expected ErrInvalidEvent, got %v", err)
	}
	if len(dispatcher.results) != 0 {
		t.Error("invalid events must not be dispatched")
	}
}

func TestIngestDeploymentLifecycle(t *testing.T) {
	svc, store, dispatcher := newService(t)
	ctx := context.Background()

	first, err := svc.Ingest(ctx, parse(t, deployed("e1", "api", "prod", "v1", "aaa", "2024-01-15T10:00:00Z")))
	if err != nil {
		t.Fatal(err)
	}
	if first.Duplicate || first.Deployment == nil || !first.Current || first.Deployment.PreviousVersion != "" {
		t.Errorf("unexpected first result: %+v", first)
	}

	second, err := svc.Ingest(ctx, parse(t, deployed("e2", "api", "prod", "v2", "bbb", "2024-01-15T11:00:00Z")))
	if err != nil {
		t.Fatal(err)
	}
	if !second.Current || second.Deployment.PreviousVersion != "v1" || second.Deployment.PreviousCommit != "aaa" {
		t.Errorf("previous not recorded: %+v", second.Deployment)
	}
	if second.Deployment.CompareURL != "https://github.com/org/api/compare/aaa...bbb" {
		t.Errorf("CompareURL = %q", second.Deployment.CompareURL)
	}

	late, err := svc.Ingest(ctx, parse(t, deployed("e0", "api", "prod", "v0", "000", "2024-01-15T09:00:00Z")))
	if err != nil {
		t.Fatal(err)
	}
	if late.Current {
		t.Error("older event must not become current")
	}
	if late.Deployment.PreviousVersion != "" {
		t.Error("an older event has no meaningful previous version")
	}
	current, _ := store.GetDeployment(ctx, "api", "prod")
	if current.Version != "v2" {
		t.Errorf("current = %q, want v2", current.Version)
	}
	history, _ := store.ListDeploymentHistory(ctx, "api", "prod", 0)
	if len(history) != 3 {
		t.Errorf("history should have 3 entries, got %d", len(history))
	}

	dup, err := svc.Ingest(ctx, parse(t, deployed("e2", "api", "prod", "v2", "bbb", "2024-01-15T11:00:00Z")))
	if err != nil {
		t.Fatal(err)
	}
	if !dup.Duplicate || dup.Deployment != nil {
		t.Errorf("replay should be reported as duplicate without derivation: %+v", dup)
	}
	history, _ = store.ListDeploymentHistory(ctx, "api", "prod", 0)
	if len(history) != 3 {
		t.Errorf("duplicate must not add history, got %d", len(history))
	}
	if len(dispatcher.results) != 3 {
		t.Errorf("dispatcher should see 3 results, got %d", len(dispatcher.results))
	}

	removed, err := svc.Ingest(ctx, parse(t, `{"context": {"id": "r1", "source": "ci", "type": "dev.cdevents.service.removed.0.1.1", "timestamp": "2024-01-15T12:00:00Z"},
		"subject": {"id": "api", "type": "service", "content": {"environment": {"id": "prod"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !removed.Removed {
		t.Error("removal should report that a deployment was removed")
	}
	if _, err := store.GetDeployment(ctx, "api", "prod"); !errors.Is(err, storage.ErrNotFound) {
		t.Error("deployment should be gone after removal")
	}
	again, _ := svc.Ingest(ctx, parse(t, `{"context": {"id": "r2", "source": "ci", "type": "dev.cdevents.service.removed.0.1.1", "timestamp": "2024-01-15T12:01:00Z"},
		"subject": {"id": "api", "type": "service", "content": {"environment": {"id": "prod"}}}}`))
	if again.Removed {
		t.Error("second removal should report nothing removed")
	}
}

func TestIngestRollbackRecordsPrevious(t *testing.T) {
	svc, _, _ := newService(t)
	ctx := context.Background()
	_, _ = svc.Ingest(ctx, parse(t, deployed("e1", "api", "prod", "v1", "aaa", "2024-01-15T10:00:00Z")))
	_, _ = svc.Ingest(ctx, parse(t, deployed("e2", "api", "prod", "v2", "bbb", "2024-01-15T11:00:00Z")))

	rollback, err := svc.Ingest(ctx, parse(t, `{"context": {"id": "rb", "source": "ci", "type": "dev.cdevents.service.rolledback.0.1.1", "timestamp": "2024-01-15T11:30:00Z"},
		"subject": {"id": "api", "type": "service", "content": {"environment": {"id": "prod"}, "artifactId": "api:v1"}}, "customData": {"commitSha": "aaa"}}`))
	if err != nil {
		t.Fatal(err)
	}
	d := rollback.Deployment
	if d.Kind != models.DeploymentKindRolledback || d.Version != "v1" || d.PreviousVersion != "v2" || d.PreviousCommit != "bbb" {
		t.Errorf("rollback record: %+v", d)
	}
	if d.CompareURL != "https://github.com/org/api/compare/bbb...aaa" {
		t.Errorf("rollback compare URL = %q", d.CompareURL)
	}
}

func TestIngestIncidentLifecycle(t *testing.T) {
	svc, store, _ := newService(t)
	ctx := context.Background()

	detected, err := svc.Ingest(ctx, parse(t, `{"context": {"id": "i1", "source": "alerts", "type": "dev.cdevents.incident.detected.0.2.0", "timestamp": "2024-01-15T11:00:00Z"},
		"subject": {"id": "inc-101", "type": "incident", "content": {"description": "latency", "severity": "critical", "service": "api", "environment": "prod"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if detected.Incident == nil || detected.Incident.Status != models.IncidentStatusDetected {
		t.Fatalf("unexpected incident: %+v", detected.Incident)
	}

	resolved, err := svc.Ingest(ctx, parse(t, `{"context": {"id": "i2", "source": "alerts", "type": "dev.cdevents.incident.resolved.0.2.0", "timestamp": "2024-01-15T11:45:00Z"},
		"subject": {"id": "inc-101", "type": "incident"}, "customData": {"rootCause": "bad config"}}`))
	if err != nil {
		t.Fatal(err)
	}
	inc := resolved.Incident
	if inc.Status != models.IncidentStatusResolved || inc.ResolvedAt == nil || inc.Description != "latency" || inc.Service != "api" {
		t.Errorf("resolution should update the existing incident: %+v", inc)
	}
	if inc.RootCause != "bad config" || inc.Duration() == nil || *inc.Duration() != 45*time.Minute {
		t.Errorf("root cause/duration: %q %v", inc.RootCause, inc.Duration())
	}
	stored, _ := store.GetIncident(ctx, "inc-101")
	if stored.Status != models.IncidentStatusResolved {
		t.Error("stored incident should be resolved")
	}

	orphan, err := svc.Ingest(ctx, parse(t, `{"context": {"id": "i3", "source": "alerts", "type": "dev.cdevents.incident.resolved.0.2.0", "timestamp": "2024-01-15T12:00:00Z"},
		"subject": {"id": "inc-999", "type": "incident", "content": {"service": "api"}}}`))
	if err != nil || orphan.Incident == nil || orphan.Incident.ResolvedAt == nil {
		t.Errorf("resolution without detection should still be stored: %+v %v", orphan.Incident, err)
	}
}

func TestIngestCustomChange(t *testing.T) {
	svc, store, _ := newService(t)
	ctx := context.Background()

	result, err := svc.Ingest(ctx, parse(t, `{"context": {"id": "f1", "source": "launchdarkly", "type": "dev.cdeventsx.launchdarkly-flag.changed.0.1.0", "timestamp": "2024-01-15T11:00:00Z"},
		"subject": {"id": "checkout-v2", "type": "flag", "content": {"service": "checkout", "environment": "production", "description": "Flag enabled"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.Change == nil || result.Change.Kind != models.ChangeKindFeatureFlag {
		t.Fatalf("unexpected change: %+v", result.Change)
	}
	changes, _ := store.ListChanges(ctx, storage.ChangeFilter{Service: "checkout"})
	if len(changes) != 1 {
		t.Errorf("change should be stored, got %d", len(changes))
	}
}

func TestIngestOtherEventsAreStored(t *testing.T) {
	svc, store, dispatcher := newService(t)
	ctx := context.Background()

	result, err := svc.Ingest(ctx, parse(t, `{"context": {"id": "p1", "source": "ci", "type": "dev.cdevents.pipelinerun.finished.0.2.0", "timestamp": "2024-01-15T10:00:00Z"},
		"subject": {"id": "run-1", "type": "pipelineRun", "content": {"pipelineName": "build", "outcome": "success"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.Deployment != nil || result.Incident != nil || result.Change != nil || result.Duplicate {
		t.Errorf("pipeline events derive nothing: %+v", result)
	}
	if _, err := store.GetEvent(ctx, "p1"); err != nil {
		t.Error("event should be stored")
	}
	if len(dispatcher.results) != 1 {
		t.Error("dispatcher should be notified")
	}
}

type failingStore struct {
	storage.Storage
	failGet  bool
	failSave bool
}

func (f *failingStore) GetEvent(ctx context.Context, id string) (*cdevents.StoredEvent, error) {
	if f.failGet {
		return nil, errors.New("boom")
	}
	return f.Storage.GetEvent(ctx, id)
}

func (f *failingStore) SaveEvent(ctx context.Context, e *cdevents.StoredEvent) (bool, error) {
	if f.failSave {
		return false, errors.New("boom")
	}
	return f.Storage.SaveEvent(ctx, e)
}

func TestIngestStorageErrors(t *testing.T) {
	ctx := context.Background()
	event := parse(t, deployed("e1", "api", "prod", "v1", "aaa", "2024-01-15T10:00:00Z"))

	svc := NewService(&failingStore{Storage: storage.NewMemoryStorage(), failGet: true}, WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if _, err := svc.Ingest(ctx, event); err == nil || errors.Is(err, ErrInvalidEvent) {
		t.Errorf("expected storage error, got %v", err)
	}

	svc = NewService(&failingStore{Storage: storage.NewMemoryStorage(), failSave: true}, WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if _, err := svc.Ingest(ctx, event); err == nil {
		t.Error("expected save error")
	}
}
