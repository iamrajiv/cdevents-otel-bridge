/*
Unit tests for MemoryStorage.

Runs the shared storage conformance suite and adds memory-specific checks
for context cancellation handling and tenant helpers.
*/
package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
	"github.com/iamrajiv/cdevents-otel-bridge/pkg/models"
)

func TestMemoryStorage(t *testing.T) {
	runStorageSuite(t, func(t *testing.T) Storage {
		t.Helper()
		return NewMemoryStorage()
	})
}

func TestMemoryStorageHonorsCanceledContext(t *testing.T) {
	s := NewMemoryStorage()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	checks := map[string]error{}
	_, checks["SaveDeployment"] = s.SaveDeployment(ctx, &models.Deployment{Service: "svc"})
	_, checks["GetDeployment"] = s.GetDeployment(ctx, "svc", "prod")
	_, checks["GetLatestDeployment"] = s.GetLatestDeployment(ctx, "svc")
	_, checks["ListDeployments"] = s.ListDeployments(ctx, ListFilter{})
	_, checks["ListDeploymentHistory"] = s.ListDeploymentHistory(ctx, "svc", "prod", 0)
	checks["DeleteDeployment"] = s.DeleteDeployment(ctx, "svc", "prod")
	checks["UpdateDeploymentImpact"] = s.UpdateDeploymentImpact(ctx, "svc", "prod", "e", nil)
	_, checks["SaveEvent"] = s.SaveEvent(ctx, &cdevents.StoredEvent{ID: "e"})
	_, checks["GetEvent"] = s.GetEvent(ctx, "e")
	_, checks["GetEventsByChain"] = s.GetEventsByChain(ctx, "c")
	_, checks["ListEvents"] = s.ListEvents(ctx, EventFilter{})
	checks["SaveIncident"] = s.SaveIncident(ctx, &models.Incident{ID: "i"})
	_, checks["GetIncident"] = s.GetIncident(ctx, "i")
	_, checks["ListIncidents"] = s.ListIncidents(ctx, IncidentFilter{})
	checks["SaveChange"] = s.SaveChange(ctx, &models.Change{ID: "c"})
	_, checks["ListChanges"] = s.ListChanges(ctx, ChangeFilter{})
	checks["SaveDependencies"] = s.SaveDependencies(ctx, nil)
	_, checks["ListDependencies"] = s.ListDependencies(ctx, "")
	checks["SaveValidation"] = s.SaveValidation(ctx, &models.Validation{ID: "v"})
	_, checks["GetValidation"] = s.GetValidation(ctx, "v")
	checks["ScheduleImpactJob"] = s.ScheduleImpactJob(ctx, &models.ImpactJob{ID: "j"})
	_, checks["DueImpactJobs"] = s.DueImpactJobs(ctx, base, 0)
	checks["RemoveImpactJob"] = s.RemoveImpactJob(ctx, "j")
	_, checks["Purge"] = s.Purge(ctx, base)
	checks["Ping"] = s.Ping(ctx)

	for name, err := range checks {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%s: expected context.Canceled, got %v", name, err)
		}
	}
}

func TestTenantHelpers(t *testing.T) {
	if TenantFrom(context.Background()) != DefaultTenant {
		t.Error("background context should resolve to the default tenant")
	}
	if TenantFrom(WithTenant(context.Background(), "  ")) != DefaultTenant {
		t.Error("blank tenant should resolve to the default tenant")
	}
	if TenantFrom(WithTenant(context.Background(), "acme")) != "acme" {
		t.Error("tenant should round trip")
	}
}
