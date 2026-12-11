/*
Package adapters translates native webhooks into CDEvents.

This file handles Argo CD notifications. Argo CD posts whatever the
notification template renders, so the bridge documents one template
(examples/ci-integrations/argocd/notifications.yaml) that produces:

	{
	  "application": "{{.app.metadata.name}}",
	  "project":     "{{.app.spec.project}}",
	  "namespace":   "{{.app.spec.destination.namespace}}",
	  "environment": "{{index .app.metadata.labels \"environment\"}}",
	  "revision":    "{{.app.status.sync.revision}}",
	  "repoURL":     "{{.app.spec.source.repoURL}}",
	  "phase":       "{{.app.status.operationState.phase}}",
	  "message":     "{{.app.status.operationState.message}}",
	  "finishedAt":  "{{.app.status.operationState.finishedAt}}",
	  "url":         "{{.context.argocdUrl}}/applications/{{.app.metadata.name}}",
	  "images":      [...]
	}

Phase "Succeeded" becomes service.deployed; "Failed" and "Error" become a
custom argocd-deployment.failed change record; anything else is ignored.
The service is the application name, the environment is the environment
label with the destination namespace as fallback, and the version is the tag
of the first image when known, otherwise the short revision.
*/
package adapters

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
)

type ArgoCDAdapter struct {
	now func() time.Time
}

func NewArgoCDAdapter(now func() time.Time) *ArgoCDAdapter {
	return &ArgoCDAdapter{now: now}
}

func (a *ArgoCDAdapter) Name() string { return toolArgoCD }

type argoPayload struct {
	Application  string   `json:"application"`
	Project      string   `json:"project"`
	Namespace    string   `json:"namespace"`
	Environment  string   `json:"environment"`
	Revision     string   `json:"revision"`
	RepoURL      string   `json:"repoURL"`
	Path         string   `json:"path"`
	Phase        string   `json:"phase"`
	SyncStatus   string   `json:"syncStatus"`
	HealthStatus string   `json:"healthStatus"`
	Message      string   `json:"message"`
	StartedAt    string   `json:"startedAt"`
	FinishedAt   string   `json:"finishedAt"`
	URL          string   `json:"url"`
	Images       []string `json:"images"`
	Author       string   `json:"author"`
}

func (a *ArgoCDAdapter) Translate(_ *http.Request, body []byte) ([]*cdevents.CDEvent, error) {
	var payload argoPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, invalid("not an Argo CD notification payload: " + err.Error())
	}
	if payload.Application == "" {
		return nil, invalid("payload has no application")
	}

	environment := firstNonEmpty(payload.Environment, payload.Namespace)
	version := imageTag(payload.Images)
	if version == "" && payload.Revision != "" {
		version = shortSHA(payload.Revision)
	}
	ts := parseTime(firstNonEmpty(payload.FinishedAt, payload.StartedAt), []string{time.RFC3339, time.RFC3339Nano}, a.now())
	id := "argocd-" + payload.Application + "-" + shortSHA(payload.Revision) + "-" + ts.UTC().Format("20060102T150405Z")
	source := firstNonEmpty(payload.URL, "argocd://"+payload.Application)

	artifact := ""
	if len(payload.Images) > 0 {
		artifact = payload.Images[0]
	}

	custom := map[string]any{
		keyCommitSha:   payload.Revision,
		keyRepository:  payload.RepoURL,
		keyDeployer:    toolArgoCD,
		keyAuthor:      payload.Author,
		keyPipelineURL: payload.URL,
		"project":      payload.Project,
		"namespace":    payload.Namespace,
		"path":         payload.Path,
		"syncStatus":   payload.SyncStatus,
		"health":       payload.HealthStatus,
		keyMessage:     payload.Message,
	}

	switch strings.ToLower(payload.Phase) {
	case "succeeded":
		return []*cdevents.CDEvent{deployedEvent(id, source, ts, payload.Application, environment, version, artifact, custom)}, nil
	case stateFailed, stateError:
		custom["state"] = payload.Phase
		return []*cdevents.CDEvent{failedDeploymentEvent(toolArgoCD, id, source, ts, payload.Application, environment, version, custom)}, nil
	default:
		return nil, ignored("Argo CD phase " + payload.Phase + " is not terminal")
	}
}

func imageTag(images []string) string {
	if len(images) == 0 {
		return ""
	}
	image := images[0]
	if at := strings.LastIndex(image, "@"); at >= 0 {
		return image[at+1:]
	}
	slash := strings.LastIndex(image, "/")
	colon := strings.LastIndex(image, ":")
	if colon > slash && colon < len(image)-1 {
		return image[colon+1:]
	}
	return ""
}
