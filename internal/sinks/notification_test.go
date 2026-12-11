/*
Tests for FromResult: every result shape maps to the right kind, service,
environment, timestamp, tags, link and wording.
*/
package sinks

import (
	"strings"
	"testing"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/ingest"
	"github.com/iamrajiv/cdevents-otel-bridge/pkg/models"
)

func TestFromResultDeployment(t *testing.T) {
	n := FromResult("acme", deploymentResult("checkout", "production", "v2.4.0"))
	if n.Kind != KindDeployment || n.Tenant != "acme" || n.Service != "checkout" || n.Environment != "production" {
		t.Fatalf("unexpected notification: %+v", n)
	}
	if n.Title != "checkout v2.4.0 deployed to production" {
		t.Fatalf("title = %q", n.Title)
	}
	for _, want := range []string{"Deployed by jenkins", "Commit a1b2c3d4e5f6 on main", "Previous version v1.0.0", "Compare https://github.com/org/checkout/compare/"} {
		if !strings.Contains(n.Text, want) {
			t.Fatalf("text missing %q:\n%s", want, n.Text)
		}
	}
	if n.URL != n.Deployment.CompareURL {
		t.Fatalf("url should be the compare URL, got %q", n.URL)
	}
	if strings.Join(n.Tags, ",") != "deployment,service:checkout,environment:production,version:v2.4.0" {
		t.Fatalf("tags = %v", n.Tags)
	}
	if !n.Timestamp.Equal(n.Deployment.DeployedAt) {
		t.Fatalf("timestamp should be the deployment time")
	}
}

func TestFromResultRollbackAndRemoval(t *testing.T) {
	result := deploymentResult("checkout", "production", "v2.3.9")
	result.Deployment.Kind = models.DeploymentKindRolledback
	n := FromResult("", result)
	if n.Kind != KindRollback || n.Title != "checkout rolled back to v2.3.9 in production" {
		t.Fatalf("unexpected rollback notification: %+v", n)
	}

	removed := &cdevents.CDEvent{
		Context: cdevents.EventContext{Version: "0.4.1", ID: "evt-removed", Source: "ci", Type: "dev.cdevents.service.removed.0.1.1", Timestamp: time.Now()},
		Subject: cdevents.EventSubject{ID: "checkout", Type: "service", Content: map[string]any{"environment": map[string]any{"id": "staging"}}},
	}
	n = FromResult("", &ingest.Result{Event: removed, Stored: cdevents.ToStoredEvent(removed), Removed: true})
	if n.Kind != KindRemoval || n.Title != "checkout removed from staging" || n.Environment != "staging" {
		t.Fatalf("unexpected removal notification: %+v", n)
	}
}

func TestFromResultIncident(t *testing.T) {
	n := FromResult("", incidentResult("checkout", "production", false))
	if n.Kind != KindIncident || n.Title != "critical incident on checkout in production" {
		t.Fatalf("unexpected incident notification: %+v", n)
	}
	if !strings.Contains(n.Text, "latency up") || n.URL != "https://alerts.example.com/inc-1" {
		t.Fatalf("incident text or url missing: %+v", n)
	}
	if !contains(n.Tags, "severity:critical") {
		t.Fatalf("tags should include severity: %v", n.Tags)
	}

	resolved := FromResult("", incidentResult("checkout", "production", true))
	if resolved.Kind != KindIncidentResolved || resolved.Title != "Incident on checkout in production resolved" {
		t.Fatalf("unexpected resolved notification: %+v", resolved)
	}
	if !resolved.Timestamp.Equal(*resolved.Incident.ResolvedAt) {
		t.Fatal("resolved notifications should use the resolution time")
	}
}

func TestFromResultChanges(t *testing.T) {
	ts := time.Now()
	event := &cdevents.CDEvent{
		Context: cdevents.EventContext{Version: "0.4.1", ID: "evt-flag", Source: "launchdarkly", Type: "dev.cdeventsx.launchdarkly-flag.updated.0.1.0", Timestamp: ts},
		Subject: cdevents.EventSubject{ID: "new-checkout", Type: "flag"},
	}
	change := &models.Change{ID: "evt-flag", Kind: models.ChangeKindFeatureFlag, Service: "checkout", Environment: "production", Summary: "new-checkout enabled", Actor: "alice", Timestamp: ts, URL: "https://ld.example.com/flags/new-checkout"}
	n := FromResult("", &ingest.Result{Event: event, Stored: cdevents.ToStoredEvent(event), Change: change})
	if n.Kind != KindChange || n.Title != "feature_flag change on checkout: new-checkout enabled" || !strings.Contains(n.Text, "By alice") {
		t.Fatalf("unexpected change notification: %+v", n)
	}

	failed := &models.Change{ID: "gh-1", Kind: models.ChangeKindDeployment, Service: "checkout", Environment: "production", Summary: "deployment failed", Actor: "bob", Timestamp: ts, Attributes: map[string]string{"version": "v2.4.1"}}
	n = FromResult("", &ingest.Result{Event: event, Stored: cdevents.ToStoredEvent(event), Change: failed})
	if n.Kind != KindDeploymentFailed || n.Title != "checkout deployment of v2.4.1 to production failed" {
		t.Fatalf("unexpected failed deployment notification: %+v", n)
	}
}

func TestFromResultPlainEvent(t *testing.T) {
	event := &cdevents.CDEvent{
		Context: cdevents.EventContext{Version: "0.4.1", ID: "evt-pipeline", Source: "ci", Type: "dev.cdevents.pipelinerun.finished.0.2.0", Timestamp: time.Now()},
		Subject: cdevents.EventSubject{ID: "run-1", Type: "pipelineRun", Content: map[string]any{"pipelineName": "build", "outcome": "success"}},
	}
	n := FromResult("", &ingest.Result{Event: event, Stored: cdevents.ToStoredEvent(event)})
	if n.Kind != KindEvent || n.Title == "" || n.Title == "CDEvent received" {
		t.Fatalf("plain events should be summarized: %+v", n)
	}
	if !contains(n.Tags, "type:pipelinerun.finished") {
		t.Fatalf("tags should carry the short type: %v", n.Tags)
	}
	if !KnownKind(n.Kind) || KnownKind("nope") {
		t.Fatal("KnownKind mismatch")
	}
}
