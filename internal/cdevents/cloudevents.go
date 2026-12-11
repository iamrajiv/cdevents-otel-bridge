/*
Package cdevents provides parsing utilities for CDEvents.

This file implements the CloudEvents HTTP binding that CDEvents SDKs, Tekton
and the Jenkins plugin use when they send events:

  - Binary mode: the CloudEvents context travels in "ce-*" HTTP headers
    (ce-id, ce-type, ce-source, ce-time, ce-subject) and the body is the
    CDEvent JSON. Header values fill any context field the body omits.
  - Structured mode: Content-Type is application/cloudevents+json and the
    body is a CloudEvents envelope whose "data" member is the CDEvent.

Plain CDEvent JSON without any CloudEvents framing is accepted unchanged, so
ParseHTTP is the single entry point for every HTTP producer.
*/
package cdevents

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"strings"
	"time"
)

const (
	CloudEventsContentType = "application/cloudevents+json"

	headerCEID      = "Ce-Id"
	headerCEType    = "Ce-Type"
	headerCESource  = "Ce-Source"
	headerCETime    = "Ce-Time"
	headerCESubject = "Ce-Subject"
	headerCESpec    = "Ce-Specversion"
)

type cloudEventEnvelope struct {
	SpecVersion     string          `json:"specversion"`
	ID              string          `json:"id"`
	Source          string          `json:"source"`
	Type            string          `json:"type"`
	Time            string          `json:"time"`
	Subject         string          `json:"subject"`
	DataContentType string          `json:"datacontenttype"`
	Data            json.RawMessage `json:"data"`
}

func ParseHTTP(header http.Header, body []byte) (*CDEvent, error) {
	if isStructuredCloudEvent(header) {
		return parseStructured(body)
	}

	event, err := Parse(body)
	if err != nil {
		return nil, err
	}

	if header.Get(headerCESpec) != "" || header.Get(headerCEID) != "" || header.Get(headerCEType) != "" {
		applyContextDefaults(event, header.Get(headerCEID), header.Get(headerCEType), header.Get(headerCESource), header.Get(headerCETime), header.Get(headerCESubject))
	}

	return event, nil
}

func isStructuredCloudEvent(header http.Header) bool {
	contentType := header.Get("Content-Type")
	if contentType == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return strings.HasPrefix(strings.ToLower(contentType), CloudEventsContentType)
	}
	return strings.EqualFold(mediaType, CloudEventsContentType)
}

func parseStructured(body []byte) (*CDEvent, error) {
	var envelope cloudEventEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, fmt.Errorf("failed to unmarshal CloudEvent envelope: %w", err)
	}
	if len(envelope.Data) == 0 || string(envelope.Data) == "null" {
		return nil, fmt.Errorf("CloudEvent envelope has no data")
	}

	var event CDEvent
	if err := json.Unmarshal(envelope.Data, &event); err != nil {
		return nil, fmt.Errorf("failed to unmarshal CDEvent from CloudEvent data: %w", err)
	}

	Normalize(&event)
	applyContextDefaults(&event, envelope.ID, envelope.Type, envelope.Source, envelope.Time, envelope.Subject)
	return &event, nil
}

func applyContextDefaults(event *CDEvent, id, eventType, source, timestamp, subject string) {
	if event.Context.ID == "" {
		event.Context.ID = id
	}
	if event.Context.Type == "" {
		event.Context.Type = eventType
	}
	if event.Context.Source == "" {
		event.Context.Source = source
	}
	if event.Context.Timestamp.IsZero() && timestamp != "" {
		if t, err := time.Parse(time.RFC3339Nano, timestamp); err == nil {
			event.Context.Timestamp = t
		}
	}
	if event.Subject.ID == "" {
		event.Subject.ID = subject
	}
}
