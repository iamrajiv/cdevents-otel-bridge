/*
Package ingest is the single pipeline every event source feeds into.

Whether an event arrives as a CDEvent over HTTP, as a CloudEvent, through a
native webhook adapter (GitHub, GitLab, Argo CD, Flux, Alertmanager, ...)
or from the Kubernetes watcher, it becomes a cdevents.CDEvent and passes
through Service.Ingest, which:

 1. validates the required fields,
 2. rejects duplicates by context.id so retries and replays are harmless,
 3. derives the records the bridge answers questions from: a deployment
    (with previous version, previous commit and compare URL) for deployment
    events, a removal for service.removed, an incident for incident events,
    a change for custom change events,
 4. stores the event itself for chain reconstruction,
 5. records metrics and hands the result to the sink dispatcher.

Handlers stay thin: they parse and authenticate, then call Ingest and map
the result to a response.
*/
package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/metrics"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/scm"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/storage"
	"github.com/iamrajiv/cdevents-otel-bridge/pkg/models"
)

var ErrInvalidEvent = cdevents.ErrInvalidEvent

type Dispatcher interface {
	Dispatch(ctx context.Context, result *Result)
}

type Result struct {
	Event      *cdevents.CDEvent
	Stored     *cdevents.StoredEvent
	Duplicate  bool
	Deployment *models.Deployment
	Current    bool
	Removed    bool
	Incident   *models.Incident
	Change     *models.Change
}

type Service struct {
	store      storage.Storage
	metrics    *metrics.Metrics
	logger     *slog.Logger
	dispatcher Dispatcher
	now        func() time.Time
}

type Option func(*Service)

func WithDispatcher(d Dispatcher) Option {
	return func(s *Service) { s.dispatcher = d }
}

func WithLogger(logger *slog.Logger) Option {
	return func(s *Service) {
		if logger != nil {
			s.logger = logger
		}
	}
}

func WithMetrics(m *metrics.Metrics) Option {
	return func(s *Service) {
		if m != nil {
			s.metrics = m
		}
	}
}

func NewService(store storage.Storage, opts ...Option) *Service {
	s := &Service{
		store:   store,
		metrics: metrics.New(),
		logger:  slog.Default(),
		now:     time.Now,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *Service) Ingest(ctx context.Context, event *cdevents.CDEvent) (*Result, error) {
	start := s.now()

	if err := cdevents.Validate(event); err != nil {
		s.metrics.EventRejected("validation")
		return nil, err
	}

	result := &Result{Event: event, Stored: cdevents.ToStoredEvent(event)}
	kind := event.ShortType()
	logger := s.logger.With("event_id", event.Context.ID, "event_type", kind, "subject", event.Subject.ID)

	if _, err := s.store.GetEvent(ctx, event.Context.ID); err == nil {
		result.Duplicate = true
		s.metrics.EventDuplicate()
		logger.Info("duplicate event ignored")
		return result, nil
	} else if !errors.Is(err, storage.ErrNotFound) {
		s.metrics.EventRejected("storage")
		return nil, fmt.Errorf("failed to check for duplicate event: %w", err)
	}

	switch {
	case event.IsDeployment():
		if err := s.recordDeployment(ctx, event, result, logger); err != nil {
			s.metrics.EventRejected("storage")
			return nil, err
		}
	case kind == cdevents.KindServiceRemoved:
		if err := s.recordRemoval(ctx, event, result, logger); err != nil {
			s.metrics.EventRejected("storage")
			return nil, err
		}
	case event.IsIncident():
		if err := s.recordIncident(ctx, event, result, logger); err != nil {
			s.metrics.EventRejected("storage")
			return nil, err
		}
	case event.IsCustom():
		if err := s.recordChange(ctx, event, result, logger); err != nil {
			s.metrics.EventRejected("storage")
			return nil, err
		}
	default:
		s.logEventDetails(logger, event, kind)
	}

	created, err := s.store.SaveEvent(ctx, result.Stored)
	if err != nil {
		s.metrics.EventRejected("storage")
		return nil, fmt.Errorf("failed to save event: %w", err)
	}
	if !created {
		result.Duplicate = true
		s.metrics.EventDuplicate()
		return result, nil
	}

	s.metrics.EventReceived(kind)
	s.metrics.ObserveProcessing(s.now().Sub(start))

	if s.dispatcher != nil {
		s.dispatcher.Dispatch(ctx, result)
	}

	return result, nil
}

func (s *Service) recordDeployment(ctx context.Context, event *cdevents.CDEvent, result *Result, logger *slog.Logger) error {
	deployment := cdevents.ToDeployment(event)

	previous, err := s.store.GetDeployment(ctx, deployment.Service, deployment.Environment)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return fmt.Errorf("failed to read previous deployment: %w", err)
	}
	if previous != nil && previous.DeployedAt.Before(deployment.DeployedAt) {
		deployment.PreviousVersion = previous.Version
		deployment.PreviousCommit = previous.CommitSha
		deployment.CompareURL = scm.CompareURL(firstNonEmpty(deployment.Repository, previous.Repository), previous.CommitSha, deployment.CommitSha)
	}

	saved, err := s.store.SaveDeployment(ctx, deployment)
	if err != nil {
		return fmt.Errorf("failed to save deployment: %w", err)
	}

	result.Deployment = deployment
	result.Current = saved.Current

	logger.Info("deployment recorded",
		"service", deployment.Service,
		"environment", deployment.Environment,
		"version", deployment.Version,
		"commit", deployment.CommitSha,
		"kind", deployment.Kind,
		"current", saved.Current,
	)
	return nil
}

func (s *Service) recordRemoval(ctx context.Context, event *cdevents.CDEvent, result *Result, logger *slog.Logger) error {
	deployment := cdevents.ToDeployment(event)
	err := s.store.DeleteDeployment(ctx, deployment.Service, deployment.Environment)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return fmt.Errorf("failed to remove deployment: %w", err)
	}
	result.Removed = err == nil
	logger.Info("service removed", "service", deployment.Service, "environment", deployment.Environment, "had_deployment", result.Removed)
	return nil
}

func (s *Service) recordIncident(ctx context.Context, event *cdevents.CDEvent, result *Result, logger *slog.Logger) error {
	incident := cdevents.ToIncident(event)

	if incident.Status == models.IncidentStatusResolved {
		existing, err := s.store.GetIncident(ctx, incident.ID)
		if err != nil && !errors.Is(err, storage.ErrNotFound) {
			return fmt.Errorf("failed to read incident: %w", err)
		}
		if existing != nil {
			resolvedAt := event.Context.Timestamp
			existing.Status = models.IncidentStatusResolved
			existing.ResolvedAt = &resolvedAt
			if existing.Description == "" {
				existing.Description = incident.Description
			}
			if existing.RootCause == "" {
				existing.RootCause = firstNonEmpty(rootCauseFrom(event), existing.RootCause)
			}
			existing.Links = append(existing.Links, incident.Links...)
			incident = existing
		}
	}

	if err := s.store.SaveIncident(ctx, incident); err != nil {
		return fmt.Errorf("failed to save incident: %w", err)
	}

	result.Incident = incident
	logger.Info("incident recorded",
		"incident", incident.ID,
		"service", incident.Service,
		"environment", incident.Environment,
		"severity", incident.Severity,
		"status", incident.Status,
	)
	return nil
}

func (s *Service) recordChange(ctx context.Context, event *cdevents.CDEvent, result *Result, logger *slog.Logger) error {
	change := cdevents.ToChange(event)
	if err := s.store.SaveChange(ctx, change); err != nil {
		return fmt.Errorf("failed to save change: %w", err)
	}
	result.Change = change
	logger.Info("change recorded", "kind", change.Kind, "service", change.Service, "environment", change.Environment, "summary", change.Summary)
	return nil
}

func (s *Service) logEventDetails(logger *slog.Logger, event *cdevents.CDEvent, kind string) {
	switch kind {
	case cdevents.KindPipelineRunQueued, cdevents.KindPipelineRunStarted, cdevents.KindPipelineRunFinish:
		run := cdevents.ToPipelineRun(event)
		logger.Info("pipeline run event received", "pipeline", run.PipelineName, "status", run.Status, "outcome", run.Outcome)
	default:
		logger.Info("event received")
	}
}

func rootCauseFrom(event *cdevents.CDEvent) string {
	for _, m := range []map[string]any{event.CustomData, event.Subject.Content} {
		if m == nil {
			continue
		}
		if v, ok := m["rootCause"].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
