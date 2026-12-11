/*
Package storage provides the abstraction for persisting everything the
bridge knows.

The Storage interface is implemented by an in-memory backend (development,
tests, single instance), a Redis backend and a Postgres backend. It holds
several kinds of records, all scoped by the tenant carried in the context
(see tenant.go; the default tenant is "default"):

  - Deployments: the current deployment per service and environment plus a
    per-pair history. SaveDeployment is compare-and-set on DeployedAt so a
    late or replayed older event never replaces a newer one; the history
    always receives the event.
  - Events: every ingested CDEvent by id, with a time index for listing and a
    chainId index for correlation. SaveEvent reports whether the id was new,
    which makes ingestion idempotent.
  - Incidents, Changes (non-deployment changes), Dependencies (service
    graph), Validations (release gates) and ImpactJobs (pending impact
    analyses).

Implementations must return ErrNotFound (possibly wrapped) when a record does
not exist. Listing operations return newest first so API output is stable
regardless of backend.
*/
package storage

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
	"github.com/iamrajiv/cdevents-otel-bridge/pkg/models"
)

var ErrNotFound = errors.New("not found")

type ListFilter struct {
	Environment string
	Since       time.Time
	Limit       int
}

type EventFilter struct {
	Kinds       []string
	Service     string
	Environment string
	Since       time.Time
	Until       time.Time
	Limit       int
}

type IncidentFilter struct {
	Service     string
	Environment string
	Status      string
	Since       time.Time
	Until       time.Time
	Limit       int
}

type ChangeFilter struct {
	Kinds       []string
	Service     string
	Environment string
	Since       time.Time
	Until       time.Time
	Limit       int
}

type SaveResult struct {
	Current  bool
	Previous *models.Deployment
}

type Storage interface {
	SaveDeployment(ctx context.Context, d *models.Deployment) (SaveResult, error)
	GetDeployment(ctx context.Context, service, environment string) (*models.Deployment, error)
	GetLatestDeployment(ctx context.Context, service string) (*models.Deployment, error)
	ListDeployments(ctx context.Context, filter ListFilter) ([]*models.Deployment, error)
	ListDeploymentHistory(ctx context.Context, service, environment string, limit int) ([]*models.Deployment, error)
	DeleteDeployment(ctx context.Context, service, environment string) error
	UpdateDeploymentImpact(ctx context.Context, service, environment, eventID string, impact *models.Impact) error

	SaveEvent(ctx context.Context, event *cdevents.StoredEvent) (bool, error)
	GetEvent(ctx context.Context, eventID string) (*cdevents.StoredEvent, error)
	GetEventsByChain(ctx context.Context, chainID string) ([]*cdevents.StoredEvent, error)
	ListEvents(ctx context.Context, filter EventFilter) ([]*cdevents.StoredEvent, error)

	SaveIncident(ctx context.Context, incident *models.Incident) error
	GetIncident(ctx context.Context, id string) (*models.Incident, error)
	ListIncidents(ctx context.Context, filter IncidentFilter) ([]*models.Incident, error)

	SaveChange(ctx context.Context, change *models.Change) error
	ListChanges(ctx context.Context, filter ChangeFilter) ([]*models.Change, error)

	SaveDependencies(ctx context.Context, deps []models.Dependency) error
	ListDependencies(ctx context.Context, service string) ([]models.Dependency, error)

	SaveValidation(ctx context.Context, v *models.Validation) error
	GetValidation(ctx context.Context, id string) (*models.Validation, error)

	ScheduleImpactJob(ctx context.Context, job *models.ImpactJob) error
	DueImpactJobs(ctx context.Context, before time.Time, limit int) ([]*models.ImpactJob, error)
	RemoveImpactJob(ctx context.Context, id string) error

	Purge(ctx context.Context, before time.Time) (int, error)
	Ping(ctx context.Context) error
	Close() error
}

func (f ListFilter) matches(d *models.Deployment) bool {
	if f.Environment != "" && d.Environment != f.Environment {
		return false
	}
	if !f.Since.IsZero() && d.DeployedAt.Before(f.Since) {
		return false
	}
	return true
}

func (f EventFilter) matches(e *cdevents.StoredEvent) bool {
	if len(f.Kinds) > 0 && !containsString(f.Kinds, e.ShortType()) {
		return false
	}
	if f.Service != "" && e.Service != f.Service {
		return false
	}
	if f.Environment != "" && e.Environment != f.Environment {
		return false
	}
	if !f.Since.IsZero() && e.Timestamp.Before(f.Since) {
		return false
	}
	if !f.Until.IsZero() && e.Timestamp.After(f.Until) {
		return false
	}
	return true
}

func (f IncidentFilter) matches(i *models.Incident) bool {
	if f.Service != "" && i.Service != f.Service {
		return false
	}
	if f.Environment != "" && i.Environment != f.Environment {
		return false
	}
	if f.Status != "" && i.Status != f.Status {
		return false
	}
	if !f.Since.IsZero() && i.DetectedAt.Before(f.Since) {
		return false
	}
	if !f.Until.IsZero() && i.DetectedAt.After(f.Until) {
		return false
	}
	return true
}

func (f ChangeFilter) matches(c *models.Change) bool {
	if len(f.Kinds) > 0 && !containsString(f.Kinds, c.Kind) {
		return false
	}
	if f.Service != "" && c.Service != f.Service {
		return false
	}
	if f.Environment != "" && c.Environment != f.Environment {
		return false
	}
	if !f.Since.IsZero() && c.Timestamp.Before(f.Since) {
		return false
	}
	if !f.Until.IsZero() && c.Timestamp.After(f.Until) {
		return false
	}
	return true
}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func applyFilter(deployments []*models.Deployment, filter ListFilter) []*models.Deployment {
	result := make([]*models.Deployment, 0, len(deployments))
	for _, d := range deployments {
		if filter.matches(d) {
			result = append(result, d)
		}
	}
	sortDeploymentsNewestFirst(result)
	return limitDeployments(result, filter.Limit)
}

func limitDeployments(deployments []*models.Deployment, limit int) []*models.Deployment {
	if limit > 0 && len(deployments) > limit {
		return deployments[:limit]
	}
	return deployments
}

func sortDeploymentsNewestFirst(deployments []*models.Deployment) {
	sort.SliceStable(deployments, func(i, j int) bool {
		if !deployments[i].DeployedAt.Equal(deployments[j].DeployedAt) {
			return deployments[i].DeployedAt.After(deployments[j].DeployedAt)
		}
		if deployments[i].Service != deployments[j].Service {
			return deployments[i].Service < deployments[j].Service
		}
		if deployments[i].Environment != deployments[j].Environment {
			return deployments[i].Environment < deployments[j].Environment
		}
		return deployments[i].EventID < deployments[j].EventID
	})
}

func latestDeployment(deployments []*models.Deployment) (*models.Deployment, error) {
	if len(deployments) == 0 {
		return nil, ErrNotFound
	}
	sortDeploymentsNewestFirst(deployments)
	return deployments[0], nil
}

func sortEventsNewestFirst(events []*cdevents.StoredEvent) {
	sort.SliceStable(events, func(i, j int) bool {
		if !events[i].Timestamp.Equal(events[j].Timestamp) {
			return events[i].Timestamp.After(events[j].Timestamp)
		}
		return events[i].ID < events[j].ID
	})
}

func filterEvents(events []*cdevents.StoredEvent, filter EventFilter) []*cdevents.StoredEvent {
	result := make([]*cdevents.StoredEvent, 0, len(events))
	for _, e := range events {
		if filter.matches(e) {
			result = append(result, e)
		}
	}
	sortEventsNewestFirst(result)
	if filter.Limit > 0 && len(result) > filter.Limit {
		result = result[:filter.Limit]
	}
	return result
}

func sortIncidentsNewestFirst(incidents []*models.Incident) {
	sort.SliceStable(incidents, func(i, j int) bool {
		if !incidents[i].DetectedAt.Equal(incidents[j].DetectedAt) {
			return incidents[i].DetectedAt.After(incidents[j].DetectedAt)
		}
		return incidents[i].ID < incidents[j].ID
	})
}

func filterIncidents(incidents []*models.Incident, filter IncidentFilter) []*models.Incident {
	result := make([]*models.Incident, 0, len(incidents))
	for _, i := range incidents {
		if filter.matches(i) {
			result = append(result, i)
		}
	}
	sortIncidentsNewestFirst(result)
	if filter.Limit > 0 && len(result) > filter.Limit {
		result = result[:filter.Limit]
	}
	return result
}

func sortChangesNewestFirst(changes []*models.Change) {
	sort.SliceStable(changes, func(i, j int) bool {
		if !changes[i].Timestamp.Equal(changes[j].Timestamp) {
			return changes[i].Timestamp.After(changes[j].Timestamp)
		}
		return changes[i].ID < changes[j].ID
	})
}

func filterChanges(changes []*models.Change, filter ChangeFilter) []*models.Change {
	result := make([]*models.Change, 0, len(changes))
	for _, c := range changes {
		if filter.matches(c) {
			result = append(result, c)
		}
	}
	sortChangesNewestFirst(result)
	if filter.Limit > 0 && len(result) > filter.Limit {
		result = result[:filter.Limit]
	}
	return result
}

func sortDependencies(deps []models.Dependency) {
	sort.SliceStable(deps, func(i, j int) bool {
		if deps[i].Service != deps[j].Service {
			return deps[i].Service < deps[j].Service
		}
		return deps[i].DependsOn < deps[j].DependsOn
	})
}

func mergeDependency(existing *models.Dependency, incoming models.Dependency) models.Dependency {
	merged := incoming
	if existing != nil {
		merged.Count = existing.Count + maxInt64(incoming.Count, 1)
		if incoming.LastSeen.Before(existing.LastSeen) {
			merged.LastSeen = existing.LastSeen
		}
		if incoming.Source == models.DependencySourceLearned && existing.Source != models.DependencySourceLearned {
			merged.Source = existing.Source
		}
	} else if merged.Count == 0 {
		merged.Count = 1
	}
	if merged.LastSeen.IsZero() {
		merged.LastSeen = time.Now().UTC()
	}
	return merged
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func sortJobsByDue(jobs []*models.ImpactJob) {
	sort.SliceStable(jobs, func(i, j int) bool {
		if !jobs[i].DueAt.Equal(jobs[j].DueAt) {
			return jobs[i].DueAt.Before(jobs[j].DueAt)
		}
		return jobs[i].ID < jobs[j].ID
	})
}
