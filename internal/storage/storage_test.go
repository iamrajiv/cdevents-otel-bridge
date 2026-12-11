/*
Shared conformance tests for Storage implementations.

Every backend must behave identically for the operations the bridge relies
on, so the same suite runs against MemoryStorage, RedisStorage (backed by
miniredis) and, when POSTGRES_URL is set, PostgresStorage. Backend-specific
behavior such as TTL expiry lives in the backend's own test file.
*/
package storage

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
	"github.com/iamrajiv/cdevents-otel-bridge/pkg/models"
)

type storageFactory func(t *testing.T) Storage

var base = time.Date(2024, 1, 15, 10, 0, 0, 0, time.UTC)

func mustSaveDeployment(t *testing.T, s Storage, ctx context.Context, d *models.Deployment) SaveResult {
	t.Helper()
	res, err := s.SaveDeployment(ctx, d)
	if err != nil {
		t.Fatalf("SaveDeployment failed: %v", err)
	}
	return res
}

func runStorageSuite(t *testing.T, newStorage storageFactory) {
	t.Helper()
	ctx := context.Background()

	t.Run("save and get deployment", func(t *testing.T) {
		s := newStorage(t)
		d := &models.Deployment{
			Service: "api-service", Environment: "production", Version: "v1.2.3", Kind: models.DeploymentKindDeployed,
			DeployedAt: base, EventID: "event-123", Status: models.DeploymentStatusSucceeded,
		}
		res := mustSaveDeployment(t, s, ctx, d)
		if !res.Current || res.Previous != nil {
			t.Errorf("first save should become current with no previous: %+v", res)
		}

		got, err := s.GetDeployment(ctx, "api-service", "production")
		if err != nil {
			t.Fatalf("GetDeployment failed: %v", err)
		}
		if got.Service != d.Service || got.Environment != d.Environment || got.Version != d.Version || got.EventID != d.EventID || got.Kind != d.Kind {
			t.Errorf("GetDeployment returned %+v, want %+v", got, d)
		}
	})

	t.Run("newer deployment replaces and reports previous", func(t *testing.T) {
		s := newStorage(t)
		mustSaveDeployment(t, s, ctx, &models.Deployment{Service: "svc", Environment: "prod", Version: "v1", DeployedAt: base, EventID: "e1"})
		res := mustSaveDeployment(t, s, ctx, &models.Deployment{Service: "svc", Environment: "prod", Version: "v2", DeployedAt: base.Add(time.Hour), EventID: "e2"})
		if !res.Current {
			t.Error("newer deployment should become current")
		}
		if res.Previous == nil || res.Previous.Version != "v1" {
			t.Errorf("previous should be v1, got %+v", res.Previous)
		}
		got, _ := s.GetDeployment(ctx, "svc", "prod")
		if got.Version != "v2" {
			t.Errorf("current = %q, want v2", got.Version)
		}
	})

	t.Run("older or replayed deployment never regresses current", func(t *testing.T) {
		s := newStorage(t)
		mustSaveDeployment(t, s, ctx, &models.Deployment{Service: "svc", Environment: "prod", Version: "v2", DeployedAt: base.Add(time.Hour), EventID: "e2"})
		res := mustSaveDeployment(t, s, ctx, &models.Deployment{Service: "svc", Environment: "prod", Version: "v1", DeployedAt: base, EventID: "e1"})
		if res.Current {
			t.Error("older deployment must not become current")
		}
		if res.Previous == nil || res.Previous.Version != "v2" {
			t.Errorf("previous should report the current v2, got %+v", res.Previous)
		}
		got, _ := s.GetDeployment(ctx, "svc", "prod")
		if got.Version != "v2" {
			t.Errorf("current = %q, want v2", got.Version)
		}

		history, err := s.ListDeploymentHistory(ctx, "svc", "prod", 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(history) != 2 || history[0].Version != "v2" || history[1].Version != "v1" {
			t.Errorf("history should contain both newest first, got %v", versions(history))
		}

		same := mustSaveDeployment(t, s, ctx, &models.Deployment{Service: "svc", Environment: "prod", Version: "v2b", DeployedAt: base.Add(time.Hour), EventID: "e3"})
		if !same.Current {
			t.Error("equal timestamp should replace")
		}
	})

	t.Run("history is ordered and limited", func(t *testing.T) {
		s := newStorage(t)
		for i := 0; i < 5; i++ {
			mustSaveDeployment(t, s, ctx, &models.Deployment{Service: "svc", Environment: "prod", Version: string(rune('a' + i)), DeployedAt: base.Add(time.Duration(i) * time.Minute), EventID: string(rune('a' + i))})
		}
		history, err := s.ListDeploymentHistory(ctx, "svc", "prod", 3)
		if err != nil {
			t.Fatal(err)
		}
		if got := versions(history); len(got) != 3 || got[0] != "e" || got[1] != "d" || got[2] != "c" {
			t.Errorf("history = %v, want [e d c]", got)
		}
		empty, err := s.ListDeploymentHistory(ctx, "svc", "staging", 0)
		if err != nil || len(empty) != 0 {
			t.Errorf("unknown pair should have empty history, got %v, %v", empty, err)
		}
	})

	t.Run("delete deployment keeps history", func(t *testing.T) {
		s := newStorage(t)
		mustSaveDeployment(t, s, ctx, &models.Deployment{Service: "svc", Environment: "prod", Version: "v1", DeployedAt: base, EventID: "e1"})
		if err := s.DeleteDeployment(ctx, "svc", "prod"); err != nil {
			t.Fatalf("DeleteDeployment failed: %v", err)
		}
		if _, err := s.GetDeployment(ctx, "svc", "prod"); !errors.Is(err, ErrNotFound) {
			t.Errorf("expected ErrNotFound after delete, got %v", err)
		}
		if err := s.DeleteDeployment(ctx, "svc", "prod"); !errors.Is(err, ErrNotFound) {
			t.Errorf("second delete should be ErrNotFound, got %v", err)
		}
		history, _ := s.ListDeploymentHistory(ctx, "svc", "prod", 0)
		if len(history) != 1 {
			t.Errorf("history should survive delete, got %d", len(history))
		}
		mustSaveDeployment(t, s, ctx, &models.Deployment{Service: "svc", Environment: "prod", Version: "v0", DeployedAt: base.Add(-time.Hour), EventID: "e0"})
		got, err := s.GetDeployment(ctx, "svc", "prod")
		if err != nil || got.Version != "v0" {
			t.Errorf("after delete any deployment should become current, got %+v %v", got, err)
		}
	})

	t.Run("update deployment impact", func(t *testing.T) {
		s := newStorage(t)
		mustSaveDeployment(t, s, ctx, &models.Deployment{Service: "svc", Environment: "prod", Version: "v1", DeployedAt: base, EventID: "e1"})
		mustSaveDeployment(t, s, ctx, &models.Deployment{Service: "svc", Environment: "prod", Version: "v2", DeployedAt: base.Add(time.Hour), EventID: "e2"})

		impact := &models.Impact{Verdict: models.VerdictDegraded, EvaluatedAt: base.Add(2 * time.Hour), Summary: "errors up"}
		if err := s.UpdateDeploymentImpact(ctx, "svc", "prod", "e2", impact); err != nil {
			t.Fatalf("UpdateDeploymentImpact failed: %v", err)
		}
		got, _ := s.GetDeployment(ctx, "svc", "prod")
		if got.Impact == nil || got.Impact.Verdict != models.VerdictDegraded {
			t.Errorf("current should carry impact, got %+v", got.Impact)
		}
		history, _ := s.ListDeploymentHistory(ctx, "svc", "prod", 0)
		if history[0].Impact == nil || history[1].Impact != nil {
			t.Errorf("only e2 history entry should carry impact: %+v / %+v", history[0].Impact, history[1].Impact)
		}

		old := &models.Impact{Verdict: models.VerdictHealthy, EvaluatedAt: base}
		if err := s.UpdateDeploymentImpact(ctx, "svc", "prod", "e1", old); err != nil {
			t.Fatalf("history-only update failed: %v", err)
		}
		got, _ = s.GetDeployment(ctx, "svc", "prod")
		if got.Impact.Verdict != models.VerdictDegraded {
			t.Error("updating an older event must not touch current")
		}
		if err := s.UpdateDeploymentImpact(ctx, "svc", "prod", "missing", old); !errors.Is(err, ErrNotFound) {
			t.Errorf("unknown event should be ErrNotFound, got %v", err)
		}
	})

	t.Run("get deployment not found", func(t *testing.T) {
		s := newStorage(t)
		if _, err := s.GetDeployment(ctx, "nonexistent", "production"); !errors.Is(err, ErrNotFound) {
			t.Errorf("expected ErrNotFound, got %v", err)
		}
	})

	t.Run("nil records are rejected", func(t *testing.T) {
		s := newStorage(t)
		if _, err := s.SaveDeployment(ctx, nil); err == nil {
			t.Error("SaveDeployment(nil) should fail")
		}
		if _, err := s.SaveEvent(ctx, nil); err == nil {
			t.Error("SaveEvent(nil) should fail")
		}
		if err := s.SaveIncident(ctx, nil); err == nil {
			t.Error("SaveIncident(nil) should fail")
		}
		if err := s.SaveChange(ctx, nil); err == nil {
			t.Error("SaveChange(nil) should fail")
		}
		if err := s.SaveValidation(ctx, nil); err == nil {
			t.Error("SaveValidation(nil) should fail")
		}
		if err := s.ScheduleImpactJob(ctx, nil); err == nil {
			t.Error("ScheduleImpactJob(nil) should fail")
		}
	})

	t.Run("get latest deployment across environments", func(t *testing.T) {
		s := newStorage(t)
		for _, d := range []*models.Deployment{
			{Service: "svc", Environment: "staging", Version: "v3", DeployedAt: base.Add(2 * time.Hour), EventID: "a"},
			{Service: "svc", Environment: "production", Version: "v2", DeployedAt: base.Add(time.Hour), EventID: "b"},
			{Service: "svc", Environment: "dev", Version: "v1", DeployedAt: base, EventID: "c"},
			{Service: "other", Environment: "production", Version: "v9", DeployedAt: base.Add(5 * time.Hour), EventID: "d"},
		} {
			mustSaveDeployment(t, s, ctx, d)
		}
		got, err := s.GetLatestDeployment(ctx, "svc")
		if err != nil {
			t.Fatalf("GetLatestDeployment failed: %v", err)
		}
		if got.Version != "v3" || got.Environment != "staging" {
			t.Errorf("GetLatestDeployment = %s/%s, want v3/staging", got.Version, got.Environment)
		}
		if _, err := s.GetLatestDeployment(ctx, "missing"); !errors.Is(err, ErrNotFound) {
			t.Errorf("expected ErrNotFound for unknown service, got %v", err)
		}
		mustSaveDeployment(t, s, ctx, &models.Deployment{Service: "svc-extended", Environment: "prod", DeployedAt: base, EventID: "x"})
		if _, err := s.GetLatestDeployment(ctx, "sv"); !errors.Is(err, ErrNotFound) {
			t.Errorf("prefix must not match, got %v", err)
		}
	})

	t.Run("list deployments filters and orders newest first", func(t *testing.T) {
		s := newStorage(t)
		for _, d := range []*models.Deployment{
			{Service: "service-a", Environment: "production", Version: "v1.0.0", DeployedAt: base, EventID: "event-1"},
			{Service: "service-b", Environment: "production", Version: "v2.0.0", DeployedAt: base.Add(2 * time.Hour), EventID: "event-2"},
			{Service: "service-c", Environment: "staging", Version: "v3.0.0", DeployedAt: base.Add(time.Hour), EventID: "event-3"},
		} {
			mustSaveDeployment(t, s, ctx, d)
		}

		tests := []struct {
			name      string
			filter    ListFilter
			wantOrder []string
		}{
			{"all", ListFilter{}, []string{"service-b", "service-c", "service-a"}},
			{"production only", ListFilter{Environment: "production"}, []string{"service-b", "service-a"}},
			{"with limit", ListFilter{Limit: 2}, []string{"service-b", "service-c"}},
			{"since", ListFilter{Since: base.Add(time.Hour)}, []string{"service-b", "service-c"}},
			{"no match", ListFilter{Environment: "qa"}, []string{}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				result, err := s.ListDeployments(ctx, tt.filter)
				if err != nil {
					t.Fatalf("ListDeployments failed: %v", err)
				}
				if len(result) != len(tt.wantOrder) {
					t.Fatalf("got %d deployments, want %d", len(result), len(tt.wantOrder))
				}
				for i, want := range tt.wantOrder {
					if result[i].Service != want {
						t.Errorf("position %d: got %s, want %s", i, result[i].Service, want)
					}
				}
			})
		}
	})

	t.Run("save event is idempotent", func(t *testing.T) {
		s := newStorage(t)
		event := &cdevents.StoredEvent{
			ID: "event-123", Type: "dev.cdevents.service.deployed.0.1.0", Kind: "service.deployed", Source: "github.com/myorg/myrepo",
			Timestamp: base, SubjectID: "api-service", SubjectType: "service", Service: "api-service", Environment: "production",
			ChainID: "chain-abc", Summary: "Deployed api-service",
			Links:   []models.Link{{LinkType: "triggeredBy", LinkID: "p-1"}},
			RawData: map[string]any{"customData": map[string]any{"commitSha": "abc"}},
		}
		created, err := s.SaveEvent(ctx, event)
		if err != nil || !created {
			t.Fatalf("first SaveEvent = %v, %v; want created", created, err)
		}
		created, err = s.SaveEvent(ctx, event)
		if err != nil || created {
			t.Fatalf("second SaveEvent = %v, %v; want duplicate", created, err)
		}

		got, err := s.GetEvent(ctx, "event-123")
		if err != nil {
			t.Fatalf("GetEvent failed: %v", err)
		}
		if got.ID != event.ID || got.Kind != "service.deployed" || got.Service != "api-service" || got.ChainID != event.ChainID {
			t.Errorf("GetEvent returned %+v", got)
		}
		if len(got.Links) != 1 || got.Links[0] != event.Links[0] {
			t.Errorf("Links = %v, want %v", got.Links, event.Links)
		}
		if cdevents.ExtractChangeInfo(got).Commit != "abc" {
			t.Errorf("RawData did not survive storage: %v", got.RawData)
		}
		if _, err := s.GetEvent(ctx, "nonexistent"); !errors.Is(err, ErrNotFound) {
			t.Errorf("expected ErrNotFound, got %v", err)
		}
	})

	t.Run("events by chain and list events", func(t *testing.T) {
		s := newStorage(t)
		events := []*cdevents.StoredEvent{
			{ID: "event-1", Type: "dev.cdevents.pipelinerun.started.0.1.0", Kind: "pipelinerun.started", Timestamp: base, ChainID: "chain-abc", Service: "svc", Environment: "prod"},
			{ID: "event-2", Type: "dev.cdevents.pipelinerun.finished.0.1.0", Kind: "pipelinerun.finished", Timestamp: base.Add(time.Minute), ChainID: "chain-abc", Service: "svc", Environment: "prod"},
			{ID: "event-3", Type: "dev.cdevents.service.deployed.0.1.0", Kind: "service.deployed", Timestamp: base.Add(2 * time.Minute), ChainID: "chain-xyz", Service: "svc", Environment: "prod"},
			{ID: "event-4", Type: "dev.cdevents.service.deployed.0.1.0", Kind: "service.deployed", Timestamp: base.Add(3 * time.Minute), Service: "other", Environment: "staging"},
		}
		for _, e := range events {
			if _, err := s.SaveEvent(ctx, e); err != nil {
				t.Fatalf("SaveEvent failed: %v", err)
			}
		}

		chainEvents, err := s.GetEventsByChain(ctx, "chain-abc")
		if err != nil {
			t.Fatalf("GetEventsByChain failed: %v", err)
		}
		if got := ids(chainEvents); len(got) != 2 || got[0] != "event-2" || got[1] != "event-1" {
			t.Errorf("chain events = %v, want [event-2 event-1]", got)
		}
		if none, err := s.GetEventsByChain(ctx, ""); err != nil || len(none) != 0 {
			t.Errorf("empty chain id should yield no events")
		}

		tests := []struct {
			name   string
			filter EventFilter
			want   []string
		}{
			{"all newest first", EventFilter{}, []string{"event-4", "event-3", "event-2", "event-1"}},
			{"by kind", EventFilter{Kinds: []string{"service.deployed"}}, []string{"event-4", "event-3"}},
			{"by service", EventFilter{Service: "svc"}, []string{"event-3", "event-2", "event-1"}},
			{"by environment", EventFilter{Environment: "staging"}, []string{"event-4"}},
			{"since until", EventFilter{Since: base.Add(time.Minute), Until: base.Add(2 * time.Minute)}, []string{"event-3", "event-2"}},
			{"limit", EventFilter{Limit: 1}, []string{"event-4"}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				got, err := s.ListEvents(ctx, tt.filter)
				if err != nil {
					t.Fatal(err)
				}
				if g := ids(got); !equalStrings(g, tt.want) {
					t.Errorf("ListEvents = %v, want %v", g, tt.want)
				}
			})
		}
	})

	t.Run("incidents", func(t *testing.T) {
		s := newStorage(t)
		resolved := base.Add(30 * time.Minute)
		incidents := []*models.Incident{
			{ID: "inc-1", Service: "svc", Environment: "prod", Status: models.IncidentStatusDetected, Severity: "critical", DetectedAt: base, EventID: "e1"},
			{ID: "inc-2", Service: "svc", Environment: "prod", Status: models.IncidentStatusResolved, DetectedAt: base.Add(time.Hour), ResolvedAt: &resolved, EventID: "e2"},
			{ID: "inc-3", Service: "other", Environment: "staging", Status: models.IncidentStatusDetected, DetectedAt: base.Add(2 * time.Hour), EventID: "e3"},
		}
		for _, i := range incidents {
			if err := s.SaveIncident(ctx, i); err != nil {
				t.Fatalf("SaveIncident failed: %v", err)
			}
		}
		got, err := s.GetIncident(ctx, "inc-2")
		if err != nil || got.ResolvedAt == nil || !got.ResolvedAt.Equal(resolved) {
			t.Errorf("GetIncident = %+v, %v", got, err)
		}
		if _, err := s.GetIncident(ctx, "nope"); !errors.Is(err, ErrNotFound) {
			t.Errorf("expected ErrNotFound, got %v", err)
		}

		updated := *incidents[0]
		updated.Status = models.IncidentStatusResolved
		if err := s.SaveIncident(ctx, &updated); err != nil {
			t.Fatal(err)
		}
		got, _ = s.GetIncident(ctx, "inc-1")
		if got.Status != models.IncidentStatusResolved {
			t.Error("SaveIncident should overwrite")
		}

		all, _ := s.ListIncidents(ctx, IncidentFilter{})
		if g := incidentIDs(all); !equalStrings(g, []string{"inc-3", "inc-2", "inc-1"}) {
			t.Errorf("ListIncidents all = %v", g)
		}
		svc, _ := s.ListIncidents(ctx, IncidentFilter{Service: "svc", Status: models.IncidentStatusResolved, Limit: 1})
		if g := incidentIDs(svc); !equalStrings(g, []string{"inc-2"}) {
			t.Errorf("ListIncidents filtered = %v", g)
		}
		windowed, _ := s.ListIncidents(ctx, IncidentFilter{Since: base.Add(90 * time.Minute)})
		if g := incidentIDs(windowed); !equalStrings(g, []string{"inc-3"}) {
			t.Errorf("ListIncidents since = %v", g)
		}
	})

	t.Run("changes", func(t *testing.T) {
		s := newStorage(t)
		for _, c := range []*models.Change{
			{ID: "c1", Kind: models.ChangeKindFeatureFlag, Service: "svc", Environment: "prod", Summary: "flag on", Timestamp: base},
			{ID: "c2", Kind: models.ChangeKindConfig, Service: "svc", Environment: "prod", Summary: "cm", Timestamp: base.Add(time.Hour)},
			{ID: "c3", Kind: models.ChangeKindScale, Service: "other", Environment: "prod", Summary: "scale", Timestamp: base.Add(2 * time.Hour)},
		} {
			if err := s.SaveChange(ctx, c); err != nil {
				t.Fatalf("SaveChange failed: %v", err)
			}
		}
		all, _ := s.ListChanges(ctx, ChangeFilter{})
		if g := changeIDs(all); !equalStrings(g, []string{"c3", "c2", "c1"}) {
			t.Errorf("ListChanges all = %v", g)
		}
		flags, _ := s.ListChanges(ctx, ChangeFilter{Kinds: []string{models.ChangeKindFeatureFlag, models.ChangeKindConfig}, Service: "svc", Until: base.Add(30 * time.Minute)})
		if g := changeIDs(flags); !equalStrings(g, []string{"c1"}) {
			t.Errorf("ListChanges filtered = %v", g)
		}
	})

	t.Run("dependencies merge and list", func(t *testing.T) {
		s := newStorage(t)
		if err := s.SaveDependencies(ctx, []models.Dependency{
			{Service: "checkout", DependsOn: "payments", Source: models.DependencySourceConfig, LastSeen: base},
			{Service: "checkout", DependsOn: "inventory", Source: models.DependencySourceLearned, Count: 3, LastSeen: base},
			{Service: "checkout", DependsOn: "checkout", Source: models.DependencySourceLearned},
			{Service: "", DependsOn: "x"},
		}); err != nil {
			t.Fatalf("SaveDependencies failed: %v", err)
		}
		if err := s.SaveDependencies(ctx, []models.Dependency{
			{Service: "checkout", DependsOn: "payments", Source: models.DependencySourceLearned, Count: 2, LastSeen: base.Add(time.Hour)},
			{Service: "web", DependsOn: "checkout", Source: models.DependencySourceAPI},
		}); err != nil {
			t.Fatal(err)
		}

		deps, err := s.ListDependencies(ctx, "checkout")
		if err != nil {
			t.Fatal(err)
		}
		if len(deps) != 2 {
			t.Fatalf("expected 2 dependencies, got %v", deps)
		}
		var payments models.Dependency
		for _, d := range deps {
			if d.DependsOn == "payments" {
				payments = d
			}
		}
		if payments.Count != 3 || payments.Source != models.DependencySourceConfig || !payments.LastSeen.Equal(base.Add(time.Hour)) {
			t.Errorf("merged dependency = %+v", payments)
		}
		all, _ := s.ListDependencies(ctx, "")
		if len(all) != 3 || all[0].Service != "checkout" || all[2].Service != "web" {
			t.Errorf("all dependencies = %+v", all)
		}
		none, _ := s.ListDependencies(ctx, "unknown")
		if len(none) != 0 {
			t.Errorf("unknown service should have no dependencies, got %v", none)
		}
	})

	t.Run("validations", func(t *testing.T) {
		s := newStorage(t)
		v := &models.Validation{ID: "val-1", Service: "svc", Environment: "prod", Status: models.ValidationStatusPending, RequestedAt: base}
		if err := s.SaveValidation(ctx, v); err != nil {
			t.Fatal(err)
		}
		done := base.Add(time.Minute)
		v.Status = models.ValidationStatusCompleted
		v.Verdict = models.VerdictHealthy
		v.CompletedAt = &done
		if err := s.SaveValidation(ctx, v); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetValidation(ctx, "val-1")
		if err != nil || got.Status != models.ValidationStatusCompleted || got.Verdict != models.VerdictHealthy || got.CompletedAt == nil {
			t.Errorf("GetValidation = %+v, %v", got, err)
		}
		if _, err := s.GetValidation(ctx, "nope"); !errors.Is(err, ErrNotFound) {
			t.Errorf("expected ErrNotFound, got %v", err)
		}
	})

	t.Run("impact jobs", func(t *testing.T) {
		s := newStorage(t)
		for _, job := range []*models.ImpactJob{
			{ID: "j2", Service: "svc", Environment: "prod", EventID: "e2", DueAt: base.Add(2 * time.Hour)},
			{ID: "j1", Service: "svc", Environment: "prod", EventID: "e1", DueAt: base.Add(time.Hour)},
			{ID: "j3", Service: "svc", Environment: "prod", EventID: "e3", DueAt: base.Add(3 * time.Hour)},
		} {
			if err := s.ScheduleImpactJob(ctx, job); err != nil {
				t.Fatalf("ScheduleImpactJob failed: %v", err)
			}
		}
		due, err := s.DueImpactJobs(ctx, base.Add(2*time.Hour), 0)
		if err != nil {
			t.Fatal(err)
		}
		if g := jobIDs(due); !equalStrings(g, []string{"j1", "j2"}) {
			t.Errorf("due jobs = %v, want [j1 j2]", g)
		}
		limited, _ := s.DueImpactJobs(ctx, base.Add(3*time.Hour), 1)
		if g := jobIDs(limited); !equalStrings(g, []string{"j1"}) {
			t.Errorf("limited due jobs = %v", g)
		}
		if err := s.RemoveImpactJob(ctx, "j1"); err != nil {
			t.Fatal(err)
		}
		if err := s.ScheduleImpactJob(ctx, &models.ImpactJob{ID: "j2", Service: "svc", Environment: "prod", EventID: "e2", DueAt: base.Add(4 * time.Hour), Attempts: 1}); err != nil {
			t.Fatal(err)
		}
		due, _ = s.DueImpactJobs(ctx, base.Add(3*time.Hour), 0)
		if g := jobIDs(due); !equalStrings(g, []string{"j3"}) {
			t.Errorf("after remove and reschedule due = %v, want [j3]", g)
		}
		all, _ := s.DueImpactJobs(ctx, base.Add(10*time.Hour), 0)
		if len(all) != 2 || all[1].Attempts != 1 {
			t.Errorf("rescheduled job should replace the old entry: %+v", all)
		}
	})

	t.Run("tenants are isolated", func(t *testing.T) {
		s := newStorage(t)
		a := WithTenant(ctx, "team-a")
		b := WithTenant(ctx, "team-b")
		mustSaveDeployment(t, s, a, &models.Deployment{Service: "svc", Environment: "prod", Version: "a", DeployedAt: base, EventID: "ea"})
		mustSaveDeployment(t, s, b, &models.Deployment{Service: "svc", Environment: "prod", Version: "b", DeployedAt: base.Add(-time.Hour), EventID: "eb"})
		if _, err := s.SaveEvent(a, &cdevents.StoredEvent{ID: "shared-id", Timestamp: base}); err != nil {
			t.Fatal(err)
		}

		gotA, _ := s.GetDeployment(a, "svc", "prod")
		gotB, _ := s.GetDeployment(b, "svc", "prod")
		if gotA.Version != "a" || gotB.Version != "b" {
			t.Errorf("tenant isolation broken: %v / %v", gotA.Version, gotB.Version)
		}
		if _, err := s.GetDeployment(ctx, "svc", "prod"); !errors.Is(err, ErrNotFound) {
			t.Errorf("default tenant should not see tenant data, got %v", err)
		}
		created, _ := s.SaveEvent(b, &cdevents.StoredEvent{ID: "shared-id", Timestamp: base})
		if !created {
			t.Error("same event id in another tenant must be a new record")
		}
		listA, _ := s.ListEvents(a, EventFilter{})
		if len(listA) != 1 {
			t.Errorf("tenant a should list 1 event, got %d", len(listA))
		}
	})

	t.Run("purge removes old records", func(t *testing.T) {
		s := newStorage(t)
		old := base
		recent := base.Add(48 * time.Hour)
		_, _ = s.SaveEvent(ctx, &cdevents.StoredEvent{ID: "old-e", Timestamp: old})
		_, _ = s.SaveEvent(ctx, &cdevents.StoredEvent{ID: "new-e", Timestamp: recent})
		_ = s.SaveIncident(ctx, &models.Incident{ID: "old-i", DetectedAt: old})
		_ = s.SaveIncident(ctx, &models.Incident{ID: "new-i", DetectedAt: recent})
		_ = s.SaveChange(ctx, &models.Change{ID: "old-c", Kind: "config", Timestamp: old})
		mustSaveDeployment(t, s, ctx, &models.Deployment{Service: "svc", Environment: "prod", Version: "old", DeployedAt: old, EventID: "od"})
		mustSaveDeployment(t, s, ctx, &models.Deployment{Service: "svc", Environment: "prod", Version: "new", DeployedAt: recent, EventID: "nd"})

		removed, err := s.Purge(ctx, base.Add(24*time.Hour))
		if err != nil {
			t.Fatalf("Purge failed: %v", err)
		}
		if removed != 4 {
			t.Errorf("removed = %d, want 4 (event, incident, change, history entry)", removed)
		}
		if _, err := s.GetEvent(ctx, "old-e"); !errors.Is(err, ErrNotFound) {
			t.Error("old event should be purged")
		}
		if _, err := s.GetEvent(ctx, "new-e"); err != nil {
			t.Error("recent event should survive")
		}
		if _, err := s.GetIncident(ctx, "old-i"); !errors.Is(err, ErrNotFound) {
			t.Error("old incident should be purged")
		}
		changes, _ := s.ListChanges(ctx, ChangeFilter{})
		if len(changes) != 0 {
			t.Error("old change should be purged")
		}
		history, _ := s.ListDeploymentHistory(ctx, "svc", "prod", 0)
		if len(history) != 1 || history[0].Version != "new" {
			t.Errorf("history after purge = %v", versions(history))
		}
		current, err := s.GetDeployment(ctx, "svc", "prod")
		if err != nil || current.Version != "new" {
			t.Error("current deployment must survive purge")
		}
	})

	t.Run("ping and close", func(t *testing.T) {
		s := newStorage(t)
		if err := s.Ping(ctx); err != nil {
			t.Errorf("Ping failed: %v", err)
		}
		if err := s.Close(); err != nil {
			t.Errorf("Close failed: %v", err)
		}
	})
}

func ids(events []*cdevents.StoredEvent) []string {
	result := make([]string, 0, len(events))
	for _, e := range events {
		result = append(result, e.ID)
	}
	return result
}

func versions(deployments []*models.Deployment) []string {
	result := make([]string, 0, len(deployments))
	for _, d := range deployments {
		result = append(result, d.Version)
	}
	return result
}

func incidentIDs(incidents []*models.Incident) []string {
	result := make([]string, 0, len(incidents))
	for _, i := range incidents {
		result = append(result, i.ID)
	}
	return result
}

func changeIDs(changes []*models.Change) []string {
	result := make([]string, 0, len(changes))
	for _, c := range changes {
		result = append(result, c.ID)
	}
	return result
}

func jobIDs(jobs []*models.ImpactJob) []string {
	result := make([]string, 0, len(jobs))
	for _, j := range jobs {
		result = append(result, j.ID)
	}
	return result
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
