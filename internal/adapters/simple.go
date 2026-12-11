/*
Package adapters translates native webhooks into CDEvents.

This file handles the bridge's own "simple deploy" JSON, for teams that will
never write a CDEvent by hand. One flat object per request:

	{
	  "service":     "checkout",             required
	  "environment": "production",           required
	  "version":     "v1.2.3",               recommended
	  "commit":      "abc123",               recommended
	  "repository":  "github.com/org/checkout",
	  "branch":      "main",
	  "pipelineId":  "42",
	  "pipelineUrl": "https://ci.example.com/runs/42",
	  "deployer":    "jenkins",
	  "author":      "dev@example.com",
	  "timestamp":   "2026-01-15T10:30:00Z", defaults to now
	  "status":      "succeeded",            or "failed"
	  "id":          "my-unique-id",         defaults to a deterministic id
	  "url":         "https://..."
	}

"succeeded" (or no status) becomes service.deployed; "failed" becomes a
custom simple-deployment.failed change record.
*/
package adapters

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
)

type SimpleAdapter struct {
	now func() time.Time
}

func NewSimpleAdapter(now func() time.Time) *SimpleAdapter {
	return &SimpleAdapter{now: now}
}

func (a *SimpleAdapter) Name() string { return toolSimple }

type simplePayload struct {
	ID          string `json:"id"`
	Service     string `json:"service"`
	Environment string `json:"environment"`
	Version     string `json:"version"`
	Commit      string `json:"commit"`
	CommitSha   string `json:"commitSha"`
	Repository  string `json:"repository"`
	Branch      string `json:"branch"`
	PipelineID  string `json:"pipelineId"`
	PipelineURL string `json:"pipelineUrl"`
	Deployer    string `json:"deployer"`
	Author      string `json:"author"`
	Timestamp   string `json:"timestamp"`
	Status      string `json:"status"`
	URL         string `json:"url"`
	ArtifactID  string `json:"artifactId"`
	Message     string `json:"message"`
}

func (a *SimpleAdapter) Translate(_ *http.Request, body []byte) ([]*cdevents.CDEvent, error) {
	var payload simplePayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, invalid("not a simple deploy payload: " + err.Error())
	}
	if payload.Service == "" || payload.Environment == "" {
		return nil, invalid("service and environment are required")
	}

	commit := firstNonEmpty(payload.Commit, payload.CommitSha)
	version := firstNonEmpty(payload.Version, shortSHA(commit))
	ts := parseTime(payload.Timestamp, []string{time.RFC3339, time.RFC3339Nano}, a.now())
	id := payload.ID
	if id == "" {
		id = "simple-" + payload.Service + "-" + payload.Environment + "-" + sanitizeID(firstNonEmpty(version, "unknown")) + "-" + ts.UTC().Format("20060102T150405Z")
	}
	source := firstNonEmpty(payload.URL, payload.PipelineURL, "simple://"+payload.Service)
	artifact := firstNonEmpty(payload.ArtifactID, payload.Service+":"+version)

	custom := map[string]any{
		keyCommitSha:   commit,
		keyRepository:  payload.Repository,
		keyBranch:      payload.Branch,
		keyPipelineID:  payload.PipelineID,
		keyPipelineURL: payload.PipelineURL,
		keyDeployer:    firstNonEmpty(payload.Deployer, toolSimple),
		keyAuthor:      payload.Author,
		keyMessage:     payload.Message,
		"url":          payload.URL,
	}

	switch strings.ToLower(payload.Status) {
	case "", "succeeded", stateSuccess, "ok":
		return []*cdevents.CDEvent{deployedEvent(id, source, ts, payload.Service, payload.Environment, version, artifact, custom)}, nil
	case stateFailed, "failure", stateError:
		custom["state"] = payload.Status
		return []*cdevents.CDEvent{failedDeploymentEvent(toolSimple, id, source, ts, payload.Service, payload.Environment, version, custom)}, nil
	default:
		return nil, invalid("status must be succeeded or failed, got " + payload.Status)
	}
}
