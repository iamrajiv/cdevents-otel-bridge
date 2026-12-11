/*
Unit tests for the CloudEvents HTTP binding and the specversion alias.
*/
package cdevents

import (
	"net/http"
	"testing"
)

const bareEvent = `{
	"context": {"specversion": "0.4.1", "id": "evt-1", "source": "https://ci.example.com", "type": "dev.cdevents.service.deployed.0.1.1", "timestamp": "2024-01-15T10:30:00Z"},
	"subject": {"id": "api", "type": "service", "content": {"environment": {"id": "production"}, "artifactId": "api:v1"}}
}`

func TestParseHTTPPlainBody(t *testing.T) {
	header := http.Header{}
	header.Set("Content-Type", "application/json")

	event, err := ParseHTTP(header, []byte(bareEvent))
	if err != nil {
		t.Fatalf("ParseHTTP failed: %v", err)
	}
	if event.Context.ID != "evt-1" || event.Context.Version != "0.4.1" || event.Context.SpecVersion != "" {
		t.Errorf("specversion alias not applied: %+v", event.Context)
	}
	if err := Validate(event); err != nil {
		t.Errorf("event should validate: %v", err)
	}
}

func TestParseHTTPBinaryMode(t *testing.T) {
	header := http.Header{}
	header.Set("Content-Type", "application/json; charset=utf-8")
	header.Set("Ce-Specversion", "1.0")
	header.Set("Ce-Id", "header-id")
	header.Set("Ce-Type", "dev.cdevents.service.deployed.0.1.1")
	header.Set("Ce-Source", "https://tekton.example.com")
	header.Set("Ce-Time", "2024-01-15T10:30:00Z")
	header.Set("Ce-Subject", "api")

	body := `{"subject": {"type": "service", "content": {"environment": {"id": "production"}, "artifactId": "api:v2"}}, "customData": {"commitSha": "abc"}}`
	event, err := ParseHTTP(header, []byte(body))
	if err != nil {
		t.Fatalf("ParseHTTP failed: %v", err)
	}
	if event.Context.ID != "header-id" || event.Context.Type != "dev.cdevents.service.deployed.0.1.1" || event.Context.Source != "https://tekton.example.com" {
		t.Errorf("context not filled from headers: %+v", event.Context)
	}
	if event.Context.Timestamp.IsZero() || event.Subject.ID != "api" {
		t.Errorf("time or subject not filled from headers: %+v %+v", event.Context, event.Subject)
	}
	if err := Validate(event); err != nil {
		t.Errorf("binary-mode event should validate: %v", err)
	}

	bodyWins := `{"context": {"id": "body-id", "source": "body", "type": "dev.cdevents.service.upgraded.0.1.1", "timestamp": "2024-02-01T00:00:00Z"}, "subject": {"id": "svc", "type": "service"}}`
	event, err = ParseHTTP(header, []byte(bodyWins))
	if err != nil {
		t.Fatal(err)
	}
	if event.Context.ID != "body-id" || event.Subject.ID != "svc" || event.ShortType() != KindServiceUpgraded {
		t.Errorf("body values must win over headers: %+v", event.Context)
	}
}

func TestParseHTTPStructuredMode(t *testing.T) {
	header := http.Header{}
	header.Set("Content-Type", "application/cloudevents+json; charset=utf-8")

	body := `{
		"specversion": "1.0", "id": "ce-id", "source": "https://jenkins.example.com", "type": "dev.cdevents.service.deployed.0.1.1",
		"time": "2024-01-15T10:30:00Z", "subject": "api", "datacontenttype": "application/json",
		"data": {"subject": {"type": "service", "content": {"environment": {"id": "staging"}}}, "customData": {"commitSha": "def"}}
	}`
	event, err := ParseHTTP(header, []byte(body))
	if err != nil {
		t.Fatalf("ParseHTTP failed: %v", err)
	}
	if event.Context.ID != "ce-id" || event.Context.Source != "https://jenkins.example.com" || event.Subject.ID != "api" {
		t.Errorf("envelope not applied: %+v %+v", event.Context, event.Subject)
	}
	if err := Validate(event); err != nil {
		t.Errorf("structured-mode event should validate: %v", err)
	}
	if ToDeployment(event).Environment != "staging" {
		t.Error("data payload should be parsed as the CDEvent")
	}

	for name, bad := range map[string]string{
		"invalid envelope": `{not json`,
		"missing data":     `{"specversion": "1.0", "id": "x"}`,
		"null data":        `{"specversion": "1.0", "id": "x", "data": null}`,
		"data not object":  `{"specversion": "1.0", "id": "x", "data": "text"}`,
	} {
		if _, err := ParseHTTP(header, []byte(bad)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestParseHTTPInvalidJSON(t *testing.T) {
	if _, err := ParseHTTP(http.Header{}, []byte(`{bad`)); err == nil {
		t.Error("expected error for invalid JSON")
	}
	header := http.Header{}
	header.Set("Content-Type", "not/a valid; type=")
	if _, err := ParseHTTP(header, []byte(bareEvent)); err != nil {
		t.Errorf("unparsable content type should fall back to plain parsing: %v", err)
	}
}
