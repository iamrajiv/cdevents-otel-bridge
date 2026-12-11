/*
Package storage provides the in-memory implementation of the Storage
interface.

MemoryStorage keeps every record in plain maps, one set per tenant, guarded
by a single read/write mutex. It is suitable for development, tests and
single-instance deployments where losing data on restart is acceptable.
Nothing is evicted except through Purge, so long-running instances that
receive many events should use the Redis or Postgres backend instead.
*/
package storage

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
	"github.com/iamrajiv/cdevents-otel-bridge/pkg/models"
)

type MemoryStorage struct {
	mu      sync.RWMutex
	tenants map[string]*tenantData
}

type tenantData struct {
	deployments map[string]*models.Deployment
	history     map[string][]*models.Deployment
	events      map[string]*cdevents.StoredEvent
	incidents   map[string]*models.Incident
	changes     map[string]*models.Change
	deps        map[string]map[string]models.Dependency
	validations map[string]*models.Validation
	jobs        map[string]*models.ImpactJob
}

func NewMemoryStorage() *MemoryStorage {
	return &MemoryStorage{tenants: make(map[string]*tenantData)}
}

func newTenantData() *tenantData {
	return &tenantData{
		deployments: make(map[string]*models.Deployment),
		history:     make(map[string][]*models.Deployment),
		events:      make(map[string]*cdevents.StoredEvent),
		incidents:   make(map[string]*models.Incident),
		changes:     make(map[string]*models.Change),
		deps:        make(map[string]map[string]models.Dependency),
		validations: make(map[string]*models.Validation),
		jobs:        make(map[string]*models.ImpactJob),
	}
}

func (m *MemoryStorage) tenant(ctx context.Context) *tenantData {
	name := TenantFrom(ctx)
	if data, ok := m.tenants[name]; ok {
		return data
	}
	data := newTenantData()
	m.tenants[name] = data
	return data
}

func (m *MemoryStorage) tenantRead(ctx context.Context) *tenantData {
	if data, ok := m.tenants[TenantFrom(ctx)]; ok {
		return data
	}
	return newTenantData()
}

func deploymentKey(service, environment string) string {
	return service + "\x00" + environment
}

func (m *MemoryStorage) SaveDeployment(ctx context.Context, d *models.Deployment) (SaveResult, error) {
	if err := ctx.Err(); err != nil {
		return SaveResult{}, err
	}
	if d == nil {
		return SaveResult{}, errors.New("deployment is nil")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	data := m.tenant(ctx)
	key := deploymentKey(d.Service, d.Environment)
	result := SaveResult{Previous: data.deployments[key]}

	history := append([]*models.Deployment{d}, data.history[key]...)
	sortDeploymentsNewestFirst(history)
	data.history[key] = history

	if result.Previous == nil || !d.DeployedAt.Before(result.Previous.DeployedAt) {
		data.deployments[key] = d
		result.Current = true
	}
	return result, nil
}

func (m *MemoryStorage) GetDeployment(ctx context.Context, service, environment string) (*models.Deployment, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	d, ok := m.tenantRead(ctx).deployments[deploymentKey(service, environment)]
	if !ok {
		return nil, ErrNotFound
	}
	return d, nil
}

func (m *MemoryStorage) GetLatestDeployment(ctx context.Context, service string) (*models.Deployment, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	var candidates []*models.Deployment
	for _, d := range m.tenantRead(ctx).deployments {
		if d.Service == service {
			candidates = append(candidates, d)
		}
	}
	return latestDeployment(candidates)
}

func (m *MemoryStorage) ListDeployments(ctx context.Context, filter ListFilter) ([]*models.Deployment, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	data := m.tenantRead(ctx)
	all := make([]*models.Deployment, 0, len(data.deployments))
	for _, d := range data.deployments {
		all = append(all, d)
	}
	m.mu.RUnlock()

	return applyFilter(all, filter), nil
}

func (m *MemoryStorage) ListDeploymentHistory(ctx context.Context, service, environment string, limit int) ([]*models.Deployment, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	history := m.tenantRead(ctx).history[deploymentKey(service, environment)]
	result := make([]*models.Deployment, len(history))
	copy(result, history)
	return limitDeployments(result, limit), nil
}

func (m *MemoryStorage) DeleteDeployment(ctx context.Context, service, environment string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	data := m.tenant(ctx)
	key := deploymentKey(service, environment)
	if _, ok := data.deployments[key]; !ok {
		return ErrNotFound
	}
	delete(data.deployments, key)
	return nil
}

func (m *MemoryStorage) UpdateDeploymentImpact(ctx context.Context, service, environment, eventID string, impact *models.Impact) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	data := m.tenant(ctx)
	key := deploymentKey(service, environment)
	updated := false
	if current, ok := data.deployments[key]; ok && current.EventID == eventID {
		current.Impact = impact
		updated = true
	}
	for _, d := range data.history[key] {
		if d.EventID == eventID {
			d.Impact = impact
			updated = true
		}
	}
	if !updated {
		return ErrNotFound
	}
	return nil
}

func (m *MemoryStorage) SaveEvent(ctx context.Context, event *cdevents.StoredEvent) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if event == nil {
		return false, errors.New("event is nil")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	data := m.tenant(ctx)
	if _, exists := data.events[event.ID]; exists {
		return false, nil
	}
	data.events[event.ID] = event
	return true, nil
}

func (m *MemoryStorage) GetEvent(ctx context.Context, eventID string) (*cdevents.StoredEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	event, ok := m.tenantRead(ctx).events[eventID]
	if !ok {
		return nil, ErrNotFound
	}
	return event, nil
}

func (m *MemoryStorage) GetEventsByChain(ctx context.Context, chainID string) ([]*cdevents.StoredEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if chainID == "" {
		return []*cdevents.StoredEvent{}, nil
	}

	m.mu.RLock()
	events := make([]*cdevents.StoredEvent, 0)
	for _, event := range m.tenantRead(ctx).events {
		if event.ChainID == chainID {
			events = append(events, event)
		}
	}
	m.mu.RUnlock()

	sortEventsNewestFirst(events)
	return events, nil
}

func (m *MemoryStorage) ListEvents(ctx context.Context, filter EventFilter) ([]*cdevents.StoredEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	data := m.tenantRead(ctx)
	all := make([]*cdevents.StoredEvent, 0, len(data.events))
	for _, e := range data.events {
		all = append(all, e)
	}
	m.mu.RUnlock()

	return filterEvents(all, filter), nil
}

func (m *MemoryStorage) SaveIncident(ctx context.Context, incident *models.Incident) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if incident == nil {
		return errors.New("incident is nil")
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.tenant(ctx).incidents[incident.ID] = incident
	return nil
}

func (m *MemoryStorage) GetIncident(ctx context.Context, id string) (*models.Incident, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	incident, ok := m.tenantRead(ctx).incidents[id]
	if !ok {
		return nil, ErrNotFound
	}
	return incident, nil
}

func (m *MemoryStorage) ListIncidents(ctx context.Context, filter IncidentFilter) ([]*models.Incident, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	data := m.tenantRead(ctx)
	all := make([]*models.Incident, 0, len(data.incidents))
	for _, i := range data.incidents {
		all = append(all, i)
	}
	m.mu.RUnlock()

	return filterIncidents(all, filter), nil
}

func (m *MemoryStorage) SaveChange(ctx context.Context, change *models.Change) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if change == nil {
		return errors.New("change is nil")
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.tenant(ctx).changes[change.ID] = change
	return nil
}

func (m *MemoryStorage) ListChanges(ctx context.Context, filter ChangeFilter) ([]*models.Change, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	data := m.tenantRead(ctx)
	all := make([]*models.Change, 0, len(data.changes))
	for _, c := range data.changes {
		all = append(all, c)
	}
	m.mu.RUnlock()

	return filterChanges(all, filter), nil
}

func (m *MemoryStorage) SaveDependencies(ctx context.Context, deps []models.Dependency) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	data := m.tenant(ctx)
	for _, dep := range deps {
		if dep.Service == "" || dep.DependsOn == "" || dep.Service == dep.DependsOn {
			continue
		}
		byTarget, ok := data.deps[dep.Service]
		if !ok {
			byTarget = make(map[string]models.Dependency)
			data.deps[dep.Service] = byTarget
		}
		var existing *models.Dependency
		if current, ok := byTarget[dep.DependsOn]; ok {
			existing = &current
		}
		byTarget[dep.DependsOn] = mergeDependency(existing, dep)
	}
	return nil
}

func (m *MemoryStorage) ListDependencies(ctx context.Context, service string) ([]models.Dependency, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make([]models.Dependency, 0)
	for svc, byTarget := range m.tenantRead(ctx).deps {
		if service != "" && svc != service {
			continue
		}
		for _, dep := range byTarget {
			result = append(result, dep)
		}
	}
	sortDependencies(result)
	return result, nil
}

func (m *MemoryStorage) SaveValidation(ctx context.Context, v *models.Validation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if v == nil {
		return errors.New("validation is nil")
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.tenant(ctx).validations[v.ID] = v
	return nil
}

func (m *MemoryStorage) GetValidation(ctx context.Context, id string) (*models.Validation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	v, ok := m.tenantRead(ctx).validations[id]
	if !ok {
		return nil, ErrNotFound
	}
	return v, nil
}

func (m *MemoryStorage) ScheduleImpactJob(ctx context.Context, job *models.ImpactJob) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if job == nil {
		return errors.New("job is nil")
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.tenant(ctx).jobs[job.ID] = job
	return nil
}

func (m *MemoryStorage) DueImpactJobs(ctx context.Context, before time.Time, limit int) ([]*models.ImpactJob, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	due := make([]*models.ImpactJob, 0)
	for _, job := range m.tenantRead(ctx).jobs {
		if !job.DueAt.After(before) {
			due = append(due, job)
		}
	}
	sortJobsByDue(due)
	if limit > 0 && len(due) > limit {
		due = due[:limit]
	}
	return due, nil
}

func (m *MemoryStorage) RemoveImpactJob(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.tenant(ctx).jobs, id)
	return nil
}

func (m *MemoryStorage) Purge(ctx context.Context, before time.Time) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	data := m.tenant(ctx)
	removed := 0
	for id, e := range data.events {
		if e.Timestamp.Before(before) {
			delete(data.events, id)
			removed++
		}
	}
	for id, i := range data.incidents {
		if i.DetectedAt.Before(before) {
			delete(data.incidents, id)
			removed++
		}
	}
	for id, c := range data.changes {
		if c.Timestamp.Before(before) {
			delete(data.changes, id)
			removed++
		}
	}
	for key, history := range data.history {
		kept := make([]*models.Deployment, 0, len(history))
		for _, d := range history {
			if d.DeployedAt.Before(before) {
				removed++
				continue
			}
			kept = append(kept, d)
		}
		data.history[key] = kept
	}
	for id, v := range data.validations {
		if v.RequestedAt.Before(before) {
			delete(data.validations, id)
			removed++
		}
	}
	return removed, nil
}

func (m *MemoryStorage) Ping(ctx context.Context) error {
	return ctx.Err()
}

func (m *MemoryStorage) Close() error {
	return nil
}
