/*
Package api provides the HTTP API for the CDEvents-OTel Bridge.

This file exposes the native webhook adapters:

	POST /api/v1/webhooks/{adapter}   accept a producer's own payload
	GET  /api/v1/webhooks             list the available adapters

A webhook request is authenticated like any ingest request (API key or
signature), translated by the named adapter into zero or more CDEvents and
fed through the ingest pipeline one by one. Payloads the adapter does not
care about (pings, in-progress deployments) are acknowledged with 200 and
"ignored" so the producer does not retry; malformed payloads answer 400.
*/
package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/adapters"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/ingest"
)

type WebhookResponse struct {
	Status     string            `json:"status"`
	Adapter    string            `json:"adapter"`
	Accepted   int               `json:"accepted"`
	Duplicates int               `json:"duplicates"`
	Reason     string            `json:"reason,omitempty"`
	Events     []SuccessResponse `json:"events,omitempty"`
}

func (h *Handler) HandleWebhook(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "adapter")
	adapter, ok := h.adapters.Get(name)
	if !ok {
		respondError(w, http.StatusNotFound, "unknown_adapter",
			fmt.Sprintf("Unknown webhook adapter %q; available: %v", name, h.adapters.Names()))
		return
	}

	body, ok := h.readBody(w, r)
	if !ok {
		return
	}
	ctx, ok := h.authorizeIngest(w, r, body)
	if !ok {
		return
	}

	events, err := adapter.Translate(r, body)
	if err != nil {
		switch {
		case errors.Is(err, adapters.ErrIgnored):
			respondJSON(w, http.StatusOK, WebhookResponse{Status: "ignored", Adapter: adapter.Name(), Reason: err.Error()})
		case errors.Is(err, adapters.ErrInvalid):
			h.metrics.EventRejected(rejectParse)
			h.logger.Warn("rejected webhook", "adapter", adapter.Name(), "error", err)
			respondError(w, http.StatusBadRequest, "invalid_webhook", err.Error())
		default:
			h.logger.Error("webhook translation failed", "adapter", adapter.Name(), "error", err)
			respondError(w, http.StatusInternalServerError, "adapter_error", "Failed to translate webhook")
		}
		return
	}

	response := WebhookResponse{Status: StatusAccepted, Adapter: adapter.Name()}
	for _, event := range events {
		result, err := h.ingest.Ingest(ctx, event)
		if err != nil {
			if errors.Is(err, ingest.ErrInvalidEvent) {
				h.logger.Error("adapter produced an invalid event", "adapter", adapter.Name(), "error", err)
				respondError(w, http.StatusInternalServerError, "adapter_error", fmt.Sprintf("Adapter produced an invalid event: %v", err))
				return
			}
			h.logger.Error("failed to ingest webhook event", "adapter", adapter.Name(), "error", err)
			respondError(w, http.StatusInternalServerError, errStorage, "Failed to store event")
			return
		}

		entry := SuccessResponse{
			Status:    StatusAccepted,
			EventID:   event.Context.ID,
			EventType: event.Context.Type,
			Timestamp: event.Context.Timestamp.UTC().Format(time.RFC3339),
		}
		if result.Duplicate {
			entry.Status = StatusDuplicate
			response.Duplicates++
		} else {
			response.Accepted++
			if result.Deployment != nil {
				entry.Deployment = &DeploymentOutcome{
					Service:     result.Deployment.Service,
					Environment: result.Deployment.Environment,
					Version:     result.Deployment.Version,
					Kind:        result.Deployment.Kind,
					Current:     result.Current,
				}
			}
			if result.Change != nil {
				entry.Change = &ChangeOutcome{ID: result.Change.ID, Kind: result.Change.Kind, Service: result.Change.Service}
			}
		}
		response.Events = append(response.Events, entry)
	}

	if response.Accepted == 0 && response.Duplicates > 0 {
		response.Status = StatusDuplicate
	}
	status := http.StatusOK
	if response.Accepted > 0 {
		status = http.StatusCreated
	}
	respondJSON(w, status, response)
}

func (h *Handler) HandleListWebhooks(w http.ResponseWriter, _ *http.Request) {
	respondJSON(w, http.StatusOK, map[string]any{"adapters": h.adapters.Names()})
}
