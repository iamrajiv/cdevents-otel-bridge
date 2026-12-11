/*
Package api provides the HTTP API for the CDEvents-OTel Bridge.

This file implements the request handlers:

	POST /api/v1/events                         ingest a CDEvent (plain, CloudEvents binary or structured)
	POST /api/v1/webhooks/{adapter}             ingest a native webhook (see webhooks.go)
	GET  /api/v1/events/{eventId}               fetch a stored event
	GET  /api/v1/deployments                    list current deployments (environment, since, limit)
	GET  /api/v1/deployments/{service}          current deployment of a service
	GET  /api/v1/deployments/{service}/history  deployment history for a service (environment, limit)
	GET  /api/v1/chain/{eventId}                reconstruct the chain behind an event
	GET  /api/v1/health                         liveness/readiness with a storage check

Ingestion authenticates the caller (API key or webhook signature), parses the
body, and hands the event to the ingest service, which validates, dedupes,
derives records and dispatches sinks. A replayed event id answers 200 with
status "duplicate"; a new event answers 201. Client mistakes produce 4xx
responses with a machine-readable error code; storage failures produce 5xx.
*/
package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/adapters"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/correlator"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/ingest"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/metrics"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/storage"
	"github.com/iamrajiv/cdevents-otel-bridge/pkg/models"
)

const (
	maxBodyBytes       = 1 << 20
	defaultListLimit   = 50
	maxListLimit       = 100
	healthCheckTimeout = 2 * time.Second
	statusHealthy      = "healthy"
	statusUnhealthy    = "unhealthy"
	errInvalidRequest  = "invalid_request"
	errInvalidEvent    = "invalid_event"
	errValidation      = "validation_error"
	errPayloadTooLarge = "payload_too_large"
	errNotFound        = "not_found"
	errStorage         = "storage_error"
	errCorrelation     = "correlation_error"
	rejectTooLarge     = "payload_too_large"
	rejectUnreadable   = "unreadable_body"
	rejectParse        = "parse"
)

type Handler struct {
	storage    storage.Storage
	correlator *correlator.Correlator
	ingest     *ingest.Service
	auth       *Authenticator
	adapters   *adapters.Registry
	metrics    *metrics.Metrics
	logger     *slog.Logger
	version    string
	startTime  time.Time
}

func NewHandler(store storage.Storage, corr *correlator.Correlator, ing *ingest.Service, auth *Authenticator, registry *adapters.Registry, m *metrics.Metrics, logger *slog.Logger, version string) *Handler {
	if registry == nil {
		registry = adapters.DefaultRegistry()
	}
	return &Handler{
		storage:    store,
		correlator: corr,
		ingest:     ing,
		auth:       auth,
		adapters:   registry,
		metrics:    m,
		logger:     logger,
		version:    version,
		startTime:  time.Now(),
	}
}

func (h *Handler) readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			h.metrics.EventRejected(rejectTooLarge)
			respondError(w, http.StatusRequestEntityTooLarge, errPayloadTooLarge,
				fmt.Sprintf("Request body exceeds %d bytes", maxBodyBytes))
			return nil, false
		}
		h.metrics.EventRejected(rejectUnreadable)
		respondError(w, http.StatusBadRequest, errInvalidRequest, "Failed to read request body")
		return nil, false
	}
	return body, true
}

func (h *Handler) authorizeIngest(w http.ResponseWriter, r *http.Request, body []byte) (context.Context, bool) {
	principal, err := h.auth.AuthorizeIngest(r, body)
	if err != nil {
		respondAuthError(w, err)
		return nil, false
	}
	return storage.WithTenant(r.Context(), principal.Tenant), true
}

func (h *Handler) HandlePostEvent(w http.ResponseWriter, r *http.Request) {
	body, ok := h.readBody(w, r)
	if !ok {
		return
	}
	ctx, ok := h.authorizeIngest(w, r, body)
	if !ok {
		return
	}

	event, err := cdevents.ParseHTTP(r.Header, body)
	if err != nil {
		h.metrics.EventRejected(rejectParse)
		h.logger.Warn("rejected CDEvent: parse failure", "error", err)
		respondError(w, http.StatusBadRequest, errInvalidEvent, fmt.Sprintf("Failed to parse CDEvent: %v", err))
		return
	}

	h.ingestAndRespond(w, ctx, event)
}

func (h *Handler) ingestAndRespond(w http.ResponseWriter, ctx context.Context, event *cdevents.CDEvent) {
	result, err := h.ingest.Ingest(ctx, event)
	if err != nil {
		if errors.Is(err, ingest.ErrInvalidEvent) {
			h.logger.Warn("rejected CDEvent: validation failure", "error", err, "id", event.Context.ID)
			respondError(w, http.StatusBadRequest, errValidation, fmt.Sprintf("CDEvent validation failed: %v", err))
			return
		}
		h.logger.Error("failed to ingest event", "error", err, "id", event.Context.ID)
		respondError(w, http.StatusInternalServerError, errStorage, "Failed to store event")
		return
	}

	response := SuccessResponse{
		Status:    StatusAccepted,
		EventID:   event.Context.ID,
		EventType: event.Context.Type,
		Timestamp: event.Context.Timestamp.UTC().Format(time.RFC3339),
	}
	if result.Duplicate {
		response.Status = StatusDuplicate
		respondJSON(w, http.StatusOK, response)
		return
	}
	if result.Deployment != nil {
		response.Deployment = &DeploymentOutcome{
			Service:     result.Deployment.Service,
			Environment: result.Deployment.Environment,
			Version:     result.Deployment.Version,
			Kind:        result.Deployment.Kind,
			Current:     result.Current,
		}
	}
	if result.Incident != nil {
		response.Incident = &IncidentOutcome{ID: result.Incident.ID, Service: result.Incident.Service, Status: result.Incident.Status}
	}
	if result.Change != nil {
		response.Change = &ChangeOutcome{ID: result.Change.ID, Kind: result.Change.Kind, Service: result.Change.Service}
	}
	respondJSON(w, http.StatusCreated, response)
}

func (h *Handler) HandleGetDeployment(w http.ResponseWriter, r *http.Request) {
	service := chi.URLParam(r, "service")
	if service == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest, "Service name is required")
		return
	}

	environment := r.URL.Query().Get("environment")

	var (
		deployment *models.Deployment
		err        error
	)
	if environment == "" {
		deployment, err = h.storage.GetLatestDeployment(r.Context(), service)
	} else {
		deployment, err = h.storage.GetDeployment(r.Context(), service, environment)
	}

	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			message := fmt.Sprintf("No deployment found for service '%s'", service)
			if environment != "" {
				message += fmt.Sprintf(" in environment '%s'", environment)
			}
			respondError(w, http.StatusNotFound, errNotFound, message)
			return
		}
		h.logger.Error("failed to get deployment", "error", err, "service", service, "environment", environment)
		respondError(w, http.StatusInternalServerError, errStorage, "Failed to retrieve deployment")
		return
	}

	type deploymentResponse struct {
		Service    string             `json:"service"`
		Deployment *models.Deployment `json:"deployment"`
		Links      map[string]string  `json:"links"`
	}

	respondJSON(w, http.StatusOK, deploymentResponse{
		Service:    service,
		Deployment: deployment,
		Links: map[string]string{
			"self":    fmt.Sprintf("/api/v1/deployments/%s?environment=%s", service, deployment.Environment),
			"history": fmt.Sprintf("/api/v1/deployments/%s/history?environment=%s", service, deployment.Environment),
			"event":   "/api/v1/events/" + deployment.EventID,
			"chain":   "/api/v1/chain/" + deployment.EventID,
		},
	})
}

func parseLimit(w http.ResponseWriter, r *http.Request, fallback int) (int, bool) {
	limitStr := r.URL.Query().Get("limit")
	if limitStr == "" {
		return fallback, true
	}
	limit, err := strconv.Atoi(limitStr)
	if err != nil || limit < 1 {
		respondError(w, http.StatusBadRequest, errInvalidRequest, "Invalid limit parameter: must be a positive integer")
		return 0, false
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}
	return limit, true
}

func parseTimeParam(w http.ResponseWriter, r *http.Request, name string) (time.Time, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return time.Time{}, true
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest, fmt.Sprintf("Invalid %s parameter: must be an RFC 3339 timestamp", name))
		return time.Time{}, false
	}
	return t, true
}

func (h *Handler) HandleListDeployments(w http.ResponseWriter, r *http.Request) {
	filter := storage.ListFilter{Environment: r.URL.Query().Get("environment")}

	limit, ok := parseLimit(w, r, defaultListLimit)
	if !ok {
		return
	}
	filter.Limit = limit

	since, ok := parseTimeParam(w, r, "since")
	if !ok {
		return
	}
	filter.Since = since

	deployments, err := h.storage.ListDeployments(r.Context(), filter)
	if err != nil {
		h.logger.Error("failed to list deployments", "error", err, "environment", filter.Environment)
		respondError(w, http.StatusInternalServerError, errStorage, "Failed to list deployments")
		return
	}

	type listResponse struct {
		Deployments []*models.Deployment `json:"deployments"`
		Total       int                  `json:"total"`
		Limit       int                  `json:"limit"`
	}

	respondJSON(w, http.StatusOK, listResponse{Deployments: deployments, Total: len(deployments), Limit: filter.Limit})
}

func (h *Handler) HandleDeploymentHistory(w http.ResponseWriter, r *http.Request) {
	service := chi.URLParam(r, "service")
	if service == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest, "Service name is required")
		return
	}

	limit, ok := parseLimit(w, r, defaultListLimit)
	if !ok {
		return
	}

	environment := r.URL.Query().Get("environment")
	if environment == "" {
		latest, err := h.storage.GetLatestDeployment(r.Context(), service)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				respondError(w, http.StatusNotFound, errNotFound, fmt.Sprintf("No deployment found for service '%s'", service))
				return
			}
			h.logger.Error("failed to resolve environment", "error", err, "service", service)
			respondError(w, http.StatusInternalServerError, errStorage, "Failed to retrieve deployment history")
			return
		}
		environment = latest.Environment
	}

	history, err := h.storage.ListDeploymentHistory(r.Context(), service, environment, limit)
	if err != nil {
		h.logger.Error("failed to list deployment history", "error", err, "service", service, "environment", environment)
		respondError(w, http.StatusInternalServerError, errStorage, "Failed to retrieve deployment history")
		return
	}

	type historyResponse struct {
		Service     string               `json:"service"`
		Environment string               `json:"environment"`
		Deployments []*models.Deployment `json:"deployments"`
		Total       int                  `json:"total"`
		Limit       int                  `json:"limit"`
	}

	respondJSON(w, http.StatusOK, historyResponse{Service: service, Environment: environment, Deployments: history, Total: len(history), Limit: limit})
}

func (h *Handler) HandleGetEvent(w http.ResponseWriter, r *http.Request) {
	eventID := chi.URLParam(r, "eventId")
	if eventID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest, "Event ID is required")
		return
	}

	event, err := h.storage.GetEvent(r.Context(), eventID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			respondError(w, http.StatusNotFound, errNotFound, fmt.Sprintf("Event not found: %s", eventID))
			return
		}
		h.logger.Error("failed to get event", "error", err, "event_id", eventID)
		respondError(w, http.StatusInternalServerError, errStorage, "Failed to retrieve event")
		return
	}

	respondJSON(w, http.StatusOK, map[string]any{"event": event})
}

func (h *Handler) HandleGetChain(w http.ResponseWriter, r *http.Request) {
	eventID := chi.URLParam(r, "eventId")
	if eventID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest, "Event ID is required")
		return
	}

	chain, err := h.correlator.BuildChain(r.Context(), eventID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			respondError(w, http.StatusNotFound, errNotFound, fmt.Sprintf("Event not found: %s", eventID))
			return
		}
		h.logger.Error("failed to build chain", "error", err, "event_id", eventID)
		respondError(w, http.StatusInternalServerError, errCorrelation, "Failed to build event chain")
		return
	}

	respondJSON(w, http.StatusOK, chain)
}

func (h *Handler) HandleHealth(w http.ResponseWriter, r *http.Request) {
	type healthResponse struct {
		Status  string            `json:"status"`
		Version string            `json:"version"`
		Uptime  string            `json:"uptime"`
		Checks  map[string]string `json:"checks"`
	}

	ctx, cancel := context.WithTimeout(r.Context(), healthCheckTimeout)
	defer cancel()

	status := statusHealthy
	code := http.StatusOK
	checks := map[string]string{"storage": "ok"}

	if err := h.storage.Ping(ctx); err != nil {
		status = statusUnhealthy
		code = http.StatusServiceUnavailable
		checks["storage"] = err.Error()
		h.logger.Warn("health check failed", "check", "storage", "error", err)
	}

	respondJSON(w, code, healthResponse{
		Status:  status,
		Version: h.version,
		Uptime:  time.Since(h.startTime).Round(time.Second).String(),
		Checks:  checks,
	})
}
