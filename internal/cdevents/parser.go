/*
Package cdevents provides parsing utilities for CDEvents.

This file converts raw JSON into a CDEvent and then into the domain models
the bridge stores (Deployment, PipelineRun, Incident, Change, StoredEvent).

CI/CD tools are inconsistent about where they put metadata, so every field is
resolved through an ordered list of locations. For a deployment:

  - service:     subject.content.service.name, customData.service, subject.id
  - version:     subject.content.service.version, customData.version,
    derived from subject.content.artifactId
  - environment: subject.content.environment.id, subject.content.environment,
    customData.environment
  - commit, repository, author, branch, pipeline id/url, deployer, change id,
    artifact digest: customData first, then subject.content

Parse only fails on malformed JSON; use Validate for required-field checks.
*/
package cdevents

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/pkg/models"
)

var (
	commitKeys     = []string{"commitSha", "commit", "sha", "gitCommit", "revision"}
	repositoryKeys = []string{"repository", "repo", "repositoryUrl", "repoURL"}
	authorKeys     = []string{"author", "committer", "actor", "user"}
	messageKeys    = []string{"message", "commitMessage", "title", "description"}
	branchKeys     = []string{"branch", "ref"}
	pipelineIDKeys = []string{"pipelineId", "pipelineRunId", "buildId", "runId"}
	pipelineURLKey = []string{"pipelineUrl", "buildUrl", "workflowUrl", "runUrl"}
	deployerKeys   = []string{"deployer", "deployedBy"}
	serviceKeys    = []string{"service", "serviceName"}
	severityKeys   = []string{"severity", "priority"}
	descKeys       = []string{"description", "summary", "title", "message"}
	outcomeKeys    = []string{"outcome", "status", "result"}
	changeIDKeys   = []string{"changeId", "pullRequest", "mergeRequest", "prNumber"}
	digestKeys     = []string{"artifactDigest", "digest", "imageDigest"}
	urlKeys        = []string{"url", "link", "href"}
	changeKindKeys = []string{"changeType", "changeKind", "kind"}
)

type ChangeInfo struct {
	Commit     string
	Author     string
	Message    string
	Repository string
}

func Parse(data []byte) (*CDEvent, error) {
	var event CDEvent
	if err := json.Unmarshal(data, &event); err != nil {
		return nil, fmt.Errorf("failed to unmarshal CDEvent: %w", err)
	}

	Normalize(&event)
	return &event, nil
}

func Normalize(event *CDEvent) {
	if event == nil {
		return
	}
	if event.Context.Version == "" && event.Context.SpecVersion != "" {
		event.Context.Version = event.Context.SpecVersion
	}
	event.Context.SpecVersion = ""
	NormalizeLinks(event)
}

func ToDeployment(event *CDEvent) *models.Deployment {
	if event == nil {
		return nil
	}

	content := event.Subject.Content
	custom := event.CustomData

	service := firstNonEmpty(
		getNestedString(content, "service", "name"),
		stringFrom(serviceKeys, custom),
		event.Subject.ID,
	)

	artifactID := firstNonEmpty(getStringField(content, "artifactId"), getStringField(custom, "artifactId"))

	version := firstNonEmpty(
		getNestedString(content, "service", "version"),
		stringFrom([]string{"version"}, custom),
		versionFromArtifactID(artifactID),
	)

	environment := firstNonEmpty(
		getNestedString(content, "environment", "id"),
		getStringField(content, "environment"),
		identityFrom([]string{"environment"}, custom),
	)

	kind := models.DeploymentKindDeployed
	switch event.ShortType() {
	case KindServiceUpgraded:
		kind = models.DeploymentKindUpgraded
	case KindServiceRolledback:
		kind = models.DeploymentKindRolledback
	}

	return &models.Deployment{
		ID:             event.Subject.ID,
		Service:        service,
		Version:        version,
		Environment:    environment,
		Kind:           kind,
		Status:         models.DeploymentStatusSucceeded,
		ArtifactID:     artifactID,
		ArtifactDigest: firstNonEmpty(stringFrom(digestKeys, custom, content), digestFromArtifactID(artifactID)),
		CommitSha:      stringFrom(commitKeys, custom, content),
		Repository:     identityFrom(repositoryKeys, custom, content),
		Branch:         stringFrom(branchKeys, custom, content),
		Author:         stringFrom(authorKeys, custom, content),
		ChangeID:       stringFrom(changeIDKeys, custom, content),
		PipelineID:     stringFrom(pipelineIDKeys, custom, content),
		PipelineURL:    stringFrom(pipelineURLKey, custom, content),
		DeployedAt:     event.Context.Timestamp,
		DeployedBy:     stringFrom(deployerKeys, custom, content),
		EventID:        event.Context.ID,
		ChainID:        event.Context.ChainID,
		Links:          event.Context.Links,
	}
}

func ToPipelineRun(event *CDEvent) *models.PipelineRun {
	if event == nil {
		return nil
	}

	content := event.Subject.Content
	custom := event.CustomData

	status := "unknown"
	switch event.ShortType() {
	case KindPipelineRunQueued:
		status = "queued"
	case KindPipelineRunStarted:
		status = "started"
	case KindPipelineRunFinish:
		status = "finished"
	}

	run := &models.PipelineRun{
		ID:           event.Subject.ID,
		PipelineName: firstNonEmpty(getStringField(content, "pipelineName"), getStringField(content, "name")),
		Status:       status,
		Outcome:      stringFrom(outcomeKeys, content, custom),
		StartedAt:    parseTimeOr(getStringField(content, "startTime"), event.Context.Timestamp),
		Source:       event.Context.Source,
		PipelineURL:  firstNonEmpty(getStringField(content, "url"), stringFrom(pipelineURLKey, custom, content)),
		CommitSha:    stringFrom(commitKeys, custom, content),
		Branch:       stringFrom(branchKeys, custom, content),
		Repository:   identityFrom(repositoryKeys, custom, content),
		Author:       stringFrom(authorKeys, custom, content),
		EventID:      event.Context.ID,
		ChainID:      event.Context.ChainID,
		Links:        event.Context.Links,
	}

	if status == "finished" {
		finished := parseTimeOr(getStringField(content, "endTime"), event.Context.Timestamp)
		run.FinishedAt = &finished
	}

	return run
}

func ToIncident(event *CDEvent) *models.Incident {
	if event == nil {
		return nil
	}

	content := event.Subject.Content
	custom := event.CustomData

	status := "unknown"
	switch event.ShortType() {
	case KindIncidentDetected:
		status = models.IncidentStatusDetected
	case KindIncidentReported:
		status = models.IncidentStatusReported
	case KindIncidentResolved:
		status = models.IncidentStatusResolved
	}

	incident := &models.Incident{
		ID:          event.Subject.ID,
		Service:     firstNonEmpty(getNestedString(content, "service", "name"), identityFrom(serviceKeys, content, custom)),
		Environment: firstNonEmpty(getNestedString(content, "environment", "id"), identityFrom([]string{"environment"}, content, custom)),
		Severity:    stringFrom(severityKeys, content, custom),
		Description: stringFrom(descKeys, content, custom),
		Status:      status,
		Source:      firstNonEmpty(stringFrom([]string{"source", "tool"}, custom), event.Context.Source),
		URL:         firstNonEmpty(getStringField(content, "ticketURI"), stringFrom(urlKeys, content, custom)),
		DetectedAt:  event.Context.Timestamp,
		EventID:     event.Context.ID,
		ChainID:     event.Context.ChainID,
		Links:       event.Context.Links,
	}

	if labels, ok := custom["labels"].(map[string]any); ok {
		incident.Labels = make(map[string]string, len(labels))
		for k, v := range labels {
			if s, ok := v.(string); ok {
				incident.Labels[k] = s
			}
		}
	}

	if status == models.IncidentStatusResolved {
		resolved := event.Context.Timestamp
		incident.ResolvedAt = &resolved
	}

	return incident
}

func ToChange(event *CDEvent) *models.Change {
	if event == nil {
		return nil
	}

	content := event.Subject.Content
	custom := event.CustomData

	kind := stringFrom(changeKindKeys, custom, content)
	if kind == "" {
		kind = changeKindFromType(event)
	}

	change := &models.Change{
		ID:          event.Context.ID,
		Kind:        kind,
		Service:     firstNonEmpty(getNestedString(content, "service", "name"), identityFrom(serviceKeys, content, custom)),
		Environment: firstNonEmpty(getNestedString(content, "environment", "id"), identityFrom([]string{"environment"}, content, custom)),
		Summary:     firstNonEmpty(stringFrom(descKeys, content, custom), Summarize(event)),
		Actor:       stringFrom(authorKeys, custom, content),
		Source:      event.Context.Source,
		URL:         stringFrom(urlKeys, content, custom),
		Timestamp:   event.Context.Timestamp,
		EventID:     event.Context.ID,
	}

	attrs := make(map[string]string)
	for _, m := range []map[string]any{content, custom} {
		for k, v := range m {
			if s, ok := v.(string); ok && len(attrs) < 32 {
				attrs[k] = s
			}
		}
	}
	if len(attrs) > 0 {
		change.Attributes = attrs
	}

	return change
}

func changeKindFromType(event *CDEvent) string {
	subject := strings.ToLower(event.Subject.Type + " " + strings.SplitN(event.ShortType(), ".", 2)[0])
	switch {
	case strings.Contains(subject, "flag"):
		return models.ChangeKindFeatureFlag
	case strings.Contains(subject, "config"), strings.Contains(subject, "secret"):
		return models.ChangeKindConfig
	case strings.Contains(subject, "scale"), strings.Contains(subject, "replica"):
		return models.ChangeKindScale
	case strings.Contains(subject, "database"), strings.Contains(subject, "schema"), strings.Contains(subject, "migration"):
		return models.ChangeKindDatabase
	case strings.Contains(subject, "infra"), strings.Contains(subject, "cloud"):
		return models.ChangeKindInfra
	}
	return models.ChangeKindCustom
}

func ToStoredEvent(event *CDEvent) *StoredEvent {
	if event == nil {
		return nil
	}

	rawData := make(map[string]any)
	if event.Subject.Content != nil {
		rawData["content"] = event.Subject.Content
	}
	if event.CustomData != nil {
		rawData["customData"] = event.CustomData
	}
	if len(rawData) == 0 {
		rawData = nil
	}

	service, environment := subjectServiceEnvironment(event)

	return &StoredEvent{
		ID:          event.Context.ID,
		Type:        event.Context.Type,
		Kind:        event.ShortType(),
		Source:      event.Context.Source,
		Timestamp:   event.Context.Timestamp,
		SubjectID:   event.Subject.ID,
		SubjectType: event.Subject.Type,
		Service:     service,
		Environment: environment,
		ChainID:     event.Context.ChainID,
		Links:       event.Context.Links,
		Summary:     Summarize(event),
		RawData:     rawData,
	}
}

func subjectServiceEnvironment(event *CDEvent) (string, string) {
	switch {
	case event.IsDeployment(), event.ShortType() == KindServiceRemoved, event.ShortType() == KindServicePublished:
		d := ToDeployment(event)
		return d.Service, d.Environment
	case event.IsIncident():
		i := ToIncident(event)
		return i.Service, i.Environment
	}

	content := event.Subject.Content
	custom := event.CustomData
	service := firstNonEmpty(getNestedString(content, "service", "name"), identityFrom(serviceKeys, content, custom))
	environment := firstNonEmpty(getNestedString(content, "environment", "id"), identityFrom([]string{"environment"}, content, custom))
	return service, environment
}

func ExtractChangeInfo(event *StoredEvent) ChangeInfo {
	if event == nil || event.RawData == nil {
		return ChangeInfo{}
	}

	custom, _ := event.RawData["customData"].(map[string]any)
	content, _ := event.RawData["content"].(map[string]any)
	flat := event.RawData

	return ChangeInfo{
		Commit:     stringFrom(commitKeys, custom, content, flat),
		Author:     stringFrom(authorKeys, custom, content, flat),
		Message:    stringFrom(messageKeys, custom, content, flat),
		Repository: identityFrom(repositoryKeys, custom, content, flat),
	}
}

func Summarize(event *CDEvent) string {
	if event == nil {
		return ""
	}

	kind := event.ShortType()
	subjectType, predicate, _ := strings.Cut(kind, ".")
	content := event.Subject.Content
	custom := event.CustomData

	switch kind {
	case KindServiceDeployed, KindServiceUpgraded, KindServiceRolledback:
		d := ToDeployment(event)
		parts := []string{predicateVerb(predicate), d.Service}
		if d.Version != "" {
			parts = append(parts, d.Version)
		}
		if d.Environment != "" {
			parts = append(parts, "to", d.Environment)
		}
		return strings.Join(parts, " ")
	case KindServiceRemoved:
		d := ToDeployment(event)
		if d.Environment != "" {
			return fmt.Sprintf("Removed %s from %s", d.Service, d.Environment)
		}
		return "Removed " + d.Service
	case KindPipelineRunQueued, KindPipelineRunStarted, KindPipelineRunFinish:
		run := ToPipelineRun(event)
		name := firstNonEmpty(run.PipelineName, run.ID)
		summary := fmt.Sprintf("Pipeline %s %s", name, predicate)
		if run.Outcome != "" {
			summary += " (" + run.Outcome + ")"
		}
		return summary
	case KindChangeMerged:
		summary := "Merged change " + event.Subject.ID
		if author := stringFrom(authorKeys, custom, content); author != "" {
			summary += " by " + author
		}
		return summary
	case KindIncidentDetected, KindIncidentReported, KindIncidentResolved:
		inc := ToIncident(event)
		summary := "Incident " + predicate
		if inc.Description != "" {
			summary += ": " + inc.Description
		} else if inc.ID != "" {
			summary += ": " + inc.ID
		}
		return summary
	}

	if event.Subject.ID == "" {
		return fmt.Sprintf("%s %s", subjectType, predicate)
	}
	return fmt.Sprintf("%s %s: %s", subjectType, predicate, event.Subject.ID)
}

func predicateVerb(predicate string) string {
	switch predicate {
	case "deployed":
		return "Deployed"
	case "upgraded":
		return "Upgraded"
	case "rolledback":
		return "Rolled back"
	}
	return predicate
}

func parseTimeOr(value string, fallback time.Time) time.Time {
	if value == "" {
		return fallback
	}
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return t
	}
	return fallback
}
