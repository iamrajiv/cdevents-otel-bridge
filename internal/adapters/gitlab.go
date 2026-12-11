/*
Package adapters translates native webhooks into CDEvents.

This file handles GitLab deployment hooks. Enable "Deployment events" on a
project webhook pointing at POST /api/v1/webhooks/gitlab and set the
webhook's secret token as a gitlab-token webhook secret. Status "success"
becomes service.deployed; "failed" and "canceled" become a custom
gitlab-deployment.failed change record; "running" and "created" are ignored.

Field mapping:

  - service:     project.name
  - environment: environment (environment_tier is kept in customData)
  - version:     ref when it looks like a version tag, otherwise the short SHA
  - commit:      full SHA from commit_url when present, else short_sha
  - pipeline:    deployable_id and deployable_url (the CI job)
  - event id:    gitlab-deployment-{project.id}-{deployment_id}-{status}
*/
package adapters

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
)

type GitLabAdapter struct {
	now func() time.Time
}

func NewGitLabAdapter(now func() time.Time) *GitLabAdapter {
	return &GitLabAdapter{now: now}
}

func (a *GitLabAdapter) Name() string { return toolGitLab }

type gitlabPayload struct {
	ObjectKind             string      `json:"object_kind"`
	Status                 string      `json:"status"`
	StatusChangedAt        string      `json:"status_changed_at"`
	DeploymentID           json.Number `json:"deployment_id"`
	DeployableID           json.Number `json:"deployable_id"`
	DeployableURL          string      `json:"deployable_url"`
	Environment            string      `json:"environment"`
	EnvironmentTier        string      `json:"environment_tier"`
	EnvironmentExternalURL string      `json:"environment_external_url"`
	ShortSHA               string      `json:"short_sha"`
	CommitURL              string      `json:"commit_url"`
	CommitTitle            string      `json:"commit_title"`
	Ref                    string      `json:"ref"`
	User                   struct {
		Name     string `json:"name"`
		Username string `json:"username"`
		Email    string `json:"email"`
	} `json:"user"`
	Project struct {
		ID                json.Number `json:"id"`
		Name              string      `json:"name"`
		WebURL            string      `json:"web_url"`
		PathWithNamespace string      `json:"path_with_namespace"`
	} `json:"project"`
}

var gitlabTimeLayouts = []string{"2006-01-02 15:04:05 -0700", "2006-01-02 15:04:05 MST", time.RFC3339, time.RFC3339Nano}

func (a *GitLabAdapter) Translate(r *http.Request, body []byte) ([]*cdevents.CDEvent, error) {
	eventName := r.Header.Get("X-Gitlab-Event")
	if eventName != "" && !strings.EqualFold(eventName, "Deployment Hook") {
		return nil, ignored("GitLab event " + eventName + " is not a deployment hook")
	}

	var payload gitlabPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, invalid("not a GitLab webhook payload: " + err.Error())
	}
	if payload.ObjectKind != "" && payload.ObjectKind != subjectDeployment {
		return nil, ignored("GitLab object_kind " + payload.ObjectKind + " is not a deployment")
	}
	if payload.Status == "" || payload.Project.Name == "" {
		return nil, invalid("payload has no status or project")
	}

	commit := firstNonEmpty(commitFromURL(payload.CommitURL), payload.ShortSHA)
	version, branch := versionFromRef(payload.Ref, commit)
	ts := parseTime(payload.StatusChangedAt, gitlabTimeLayouts, a.now())
	id := "gitlab-deployment-" + payload.Project.ID.String() + "-" + payload.DeploymentID.String() + "-" + strings.ToLower(payload.Status)
	source := firstNonEmpty(payload.Project.WebURL, "https://gitlab.com")
	service := payload.Project.Name

	custom := map[string]any{
		keyCommitSha:         commit,
		keyBranch:            branch,
		keyRepository:        payload.Project.WebURL,
		keyDeployer:          toolGitLab,
		keyAuthor:            firstNonEmpty(payload.User.Username, payload.User.Name),
		keyPipelineID:        payload.DeployableID.String(),
		keyPipelineURL:       payload.DeployableURL,
		"deploymentUrl":      payload.EnvironmentExternalURL,
		keyMessage:           payload.CommitTitle,
		"environmentTier":    payload.EnvironmentTier,
		"gitlabDeploymentId": payload.DeploymentID.String(),
	}

	switch strings.ToLower(payload.Status) {
	case stateSuccess:
		return []*cdevents.CDEvent{deployedEvent(id, source, ts, service, payload.Environment, version, service+":"+version, custom)}, nil
	case stateFailed, "canceled":
		custom["state"] = payload.Status
		return []*cdevents.CDEvent{failedDeploymentEvent(toolGitLab, id, source, ts, service, payload.Environment, version, custom)}, nil
	default:
		return nil, ignored("deployment status " + payload.Status + " is not terminal")
	}
}

func commitFromURL(commitURL string) string {
	if commitURL == "" {
		return ""
	}
	idx := strings.LastIndex(commitURL, "/")
	if idx < 0 || idx == len(commitURL)-1 {
		return ""
	}
	return commitURL[idx+1:]
}
