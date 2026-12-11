/*
Package adapters translates native webhooks into CDEvents.

This file handles Flux notification-controller events sent by a Provider of
type "generic" (optionally signed with a generic-sha256 secret via the
Provider's secretRef). Flux emits an Event for every reconciliation, so the
event id is derived from the object and its revision: repeated reconciliations
of the same revision are duplicates, and only a new revision creates a new
deployment.

Reasons ReconciliationSucceeded, UpgradeSucceeded and InstallSucceeded
become service.deployed; ReconciliationFailed, UpgradeFailed, InstallFailed
and HealthCheckFailed become a custom flux-deployment.failed change record;
other reasons are ignored. The service is the involved object's name, the
environment is metadata.environment (or the "environment" label) with the
namespace as fallback. Revisions such as "main@sha1:abcdef" yield branch,
commit and a short-commit version; a Helm chart revision such as "6.5.4"
becomes the version directly.
*/
package adapters

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
)

type FluxAdapter struct {
	now func() time.Time
}

func NewFluxAdapter(now func() time.Time) *FluxAdapter {
	return &FluxAdapter{now: now}
}

func (a *FluxAdapter) Name() string { return toolFlux }

type fluxPayload struct {
	InvolvedObject struct {
		Kind       string `json:"kind"`
		Namespace  string `json:"namespace"`
		Name       string `json:"name"`
		APIVersion string `json:"apiVersion"`
	} `json:"involvedObject"`
	Severity            string            `json:"severity"`
	Timestamp           string            `json:"timestamp"`
	Message             string            `json:"message"`
	Reason              string            `json:"reason"`
	Metadata            map[string]string `json:"metadata"`
	ReportingController string            `json:"reportingController"`
}

func (a *FluxAdapter) Translate(_ *http.Request, body []byte) ([]*cdevents.CDEvent, error) {
	var payload fluxPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, invalid("not a Flux event payload: " + err.Error())
	}
	if payload.InvolvedObject.Name == "" || payload.Reason == "" {
		return nil, invalid("payload has no involvedObject.name or reason")
	}

	revision := payload.Metadata["revision"]
	if revision == "" {
		revision = payload.Metadata[strings.ToLower(payload.InvolvedObject.APIVersion)+"/revision"]
	}
	branch, commit, version := parseFluxRevision(revision)
	service := payload.InvolvedObject.Name
	environment := firstNonEmpty(payload.Metadata["environment"], payload.Metadata["labels.environment"], payload.InvolvedObject.Namespace)
	ts := parseTime(payload.Timestamp, []string{time.RFC3339, time.RFC3339Nano}, a.now())
	source := "flux://" + payload.InvolvedObject.Namespace + "/" + strings.ToLower(payload.InvolvedObject.Kind) + "/" + service
	id := "flux-" + strings.ToLower(payload.InvolvedObject.Kind) + "-" + payload.InvolvedObject.Namespace + "-" + service + "-" + sanitizeID(firstNonEmpty(revision, "none"))

	custom := map[string]any{
		keyCommitSha:   commit,
		keyBranch:      branch,
		keyRepository:  payload.Metadata["repository"],
		keyDeployer:    toolFlux,
		"fluxRevision": revision,
		"kind":         payload.InvolvedObject.Kind,
		"namespace":    payload.InvolvedObject.Namespace,
		"controller":   payload.ReportingController,
		keyMessage:     payload.Message,
	}

	switch payload.Reason {
	case "ReconciliationSucceeded", "UpgradeSucceeded", "InstallSucceeded", "RollbackSucceeded":
		return []*cdevents.CDEvent{deployedEvent(id, source, ts, service, environment, version, "", custom)}, nil
	case "ReconciliationFailed", "UpgradeFailed", "InstallFailed", "HealthCheckFailed", "BuildFailed", "ValidationFailed":
		custom["state"] = payload.Reason
		return []*cdevents.CDEvent{failedDeploymentEvent(toolFlux, id+"-"+strings.ToLower(payload.Reason), source, ts, service, environment, version, custom)}, nil
	default:
		return nil, ignored("Flux reason " + payload.Reason + " is not a deployment outcome")
	}
}

func parseFluxRevision(revision string) (branch, commit, version string) {
	revision = strings.TrimSpace(revision)
	if revision == "" {
		return "", "", ""
	}
	if at := strings.Index(revision, "@"); at >= 0 {
		branch = revision[:at]
		rest := revision[at+1:]
		if colon := strings.Index(rest, ":"); colon >= 0 {
			commit = rest[colon+1:]
		} else {
			commit = rest
		}
		return branch, commit, shortSHA(commit)
	}
	if slash := strings.Index(revision, "/"); slash >= 0 && len(revision) > slash+1 {
		branch = revision[:slash]
		commit = revision[slash+1:]
		return branch, commit, shortSHA(commit)
	}
	if semverLike.MatchString(revision) {
		return "", "", revision
	}
	return "", revision, shortSHA(revision)
}

func sanitizeID(s string) string {
	return strings.NewReplacer("@", "-", ":", "-", "/", "-", " ", "-").Replace(s)
}
