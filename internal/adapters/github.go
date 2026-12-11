/*
Package adapters translates native webhooks into CDEvents.

This file handles GitHub. Point a repository or organization webhook at
POST /api/v1/webhooks/github with the "Deployment statuses" event selected
(and optionally a secret configured as a github-sha256 webhook secret). A
deployment_status with state "success" becomes service.deployed; "failure"
or "error" becomes a custom github-deployment.failed change record; every
other state, and every other event type, is acknowledged and ignored.

Field mapping:

  - service:     deployment.payload.service or .service_name when the
    payload is an object, otherwise the repository name
  - environment: deployment.environment
  - version:     deployment.ref when it looks like a version tag, otherwise
    the first 12 characters of deployment.sha
  - commit:      deployment.sha; branch from the ref or the workflow run
  - pipeline:    workflow_run.id and workflow_run.html_url, falling back to
    deployment_status.log_url
  - event id:    github-deployment-{deployment.id}-{deployment_status.id}
*/
package adapters

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
)

type GitHubAdapter struct {
	now func() time.Time
}

func NewGitHubAdapter(now func() time.Time) *GitHubAdapter {
	return &GitHubAdapter{now: now}
}

func (a *GitHubAdapter) Name() string { return toolGitHub }

type githubPayload struct {
	Action           string `json:"action"`
	DeploymentStatus struct {
		ID             json.Number `json:"id"`
		State          string      `json:"state"`
		Description    string      `json:"description"`
		Environment    string      `json:"environment"`
		TargetURL      string      `json:"target_url"`
		LogURL         string      `json:"log_url"`
		EnvironmentURL string      `json:"environment_url"`
		CreatedAt      string      `json:"created_at"`
		Creator        struct {
			Login string `json:"login"`
		} `json:"creator"`
	} `json:"deployment_status"`
	Deployment struct {
		ID          json.Number     `json:"id"`
		SHA         string          `json:"sha"`
		Ref         string          `json:"ref"`
		Task        string          `json:"task"`
		Environment string          `json:"environment"`
		Description string          `json:"description"`
		Payload     json.RawMessage `json:"payload"`
		URL         string          `json:"url"`
		Creator     struct {
			Login string `json:"login"`
		} `json:"creator"`
	} `json:"deployment"`
	WorkflowRun *struct {
		ID         json.Number `json:"id"`
		Name       string      `json:"name"`
		HTMLURL    string      `json:"html_url"`
		HeadBranch string      `json:"head_branch"`
		HeadSHA    string      `json:"head_sha"`
	} `json:"workflow_run"`
	Repository struct {
		Name     string `json:"name"`
		FullName string `json:"full_name"`
		HTMLURL  string `json:"html_url"`
	} `json:"repository"`
	Sender struct {
		Login string `json:"login"`
	} `json:"sender"`
}

func (a *GitHubAdapter) Translate(r *http.Request, body []byte) ([]*cdevents.CDEvent, error) {
	eventName := r.Header.Get("X-GitHub-Event")
	if eventName != "" && eventName != "deployment_status" {
		return nil, ignored("GitHub event " + eventName + " is not a deployment status")
	}

	var payload githubPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, invalid("not a GitHub webhook payload: " + err.Error())
	}
	if payload.DeploymentStatus.State == "" || payload.Deployment.SHA == "" {
		return nil, invalid("payload has no deployment_status.state or deployment.sha")
	}

	service := firstNonEmpty(payloadService(payload.Deployment.Payload), payload.Repository.Name)
	if service == "" {
		return nil, invalid("cannot determine the service name")
	}

	environment := firstNonEmpty(payload.Deployment.Environment, payload.DeploymentStatus.Environment)
	version, branch := versionFromRef(payload.Deployment.Ref, payload.Deployment.SHA)
	if payload.WorkflowRun != nil && branch == "" {
		branch = payload.WorkflowRun.HeadBranch
	}
	ts := parseTime(payload.DeploymentStatus.CreatedAt, []string{time.RFC3339, time.RFC3339Nano}, a.now())
	id := "github-deployment-" + payload.Deployment.ID.String() + "-" + payload.DeploymentStatus.ID.String()
	source := firstNonEmpty(payload.Repository.HTMLURL, "https://github.com")

	custom := map[string]any{
		keyCommitSha:         payload.Deployment.SHA,
		keyBranch:            branch,
		keyRepository:        payload.Repository.HTMLURL,
		keyDeployer:          toolGitHub,
		keyAuthor:            firstNonEmpty(payload.Deployment.Creator.Login, payload.Sender.Login),
		"deploymentUrl":      payload.DeploymentStatus.EnvironmentURL,
		"githubDeploymentId": payload.Deployment.ID.String(),
		"task":               payload.Deployment.Task,
	}
	if payload.WorkflowRun != nil {
		custom[keyPipelineID] = payload.WorkflowRun.ID.String()
		custom[keyPipelineURL] = payload.WorkflowRun.HTMLURL
		custom["pipelineName"] = payload.WorkflowRun.Name
	} else if payload.DeploymentStatus.LogURL != "" {
		custom[keyPipelineURL] = payload.DeploymentStatus.LogURL
	}

	switch strings.ToLower(payload.DeploymentStatus.State) {
	case stateSuccess:
		artifact := service + ":" + version
		return []*cdevents.CDEvent{deployedEvent(id, source, ts, service, environment, version, artifact, custom)}, nil
	case "failure", stateError:
		custom["state"] = payload.DeploymentStatus.State
		custom["description"] = payload.DeploymentStatus.Description
		custom["logUrl"] = payload.DeploymentStatus.LogURL
		return []*cdevents.CDEvent{failedDeploymentEvent(toolGitHub, id, source, ts, service, environment, version, custom)}, nil
	default:
		return nil, ignored("deployment status " + payload.DeploymentStatus.State + " is not terminal")
	}
}

func payloadService(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		var asString string
		if json.Unmarshal(raw, &asString) == nil && asString != "" {
			if json.Unmarshal([]byte(asString), &obj) != nil {
				return ""
			}
		} else {
			return ""
		}
	}
	return firstNonEmpty(getString(obj, "service"), getString(obj, "service_name"), getString(obj, "serviceName"), getString(obj, "app"))
}
