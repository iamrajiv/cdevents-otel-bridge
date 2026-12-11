/*
Package models defines the core data structures for the CDEvents-OTel Bridge.

This file contains the records that surround deployments in the "what
changed?" question:

  - Change is any tracked modification that is not a deployment: a feature
    flag toggle, a configuration or secret update, a scaling event, a database
    migration, or a custom change reported through the generic change webhook.
  - Dependency is a directed edge "Service depends on DependsOn", supplied by
    configuration or the API or learned from spans, used to rank upstream
    changes as suspects for a downstream incident.
  - Validation is the result of a release gate: an on-demand impact analysis
    for a service and version that a pipeline can block on.
*/
package models

import "time"

const (
	ChangeKindDeployment  = "deployment"
	ChangeKindFeatureFlag = "feature_flag"
	ChangeKindConfig      = "config"
	ChangeKindScale       = "scale"
	ChangeKindDatabase    = "database"
	ChangeKindInfra       = "infrastructure"
	ChangeKindCustom      = "custom"

	DependencySourceConfig  = "config"
	DependencySourceAPI     = "api"
	DependencySourceLearned = "learned"

	ValidationStatusPending   = "pending"
	ValidationStatusCompleted = "completed"
	ValidationStatusFailed    = "failed"
)

type Change struct {
	ID          string            `json:"id"`
	Kind        string            `json:"kind"`
	Service     string            `json:"service,omitempty"`
	Environment string            `json:"environment,omitempty"`
	Summary     string            `json:"summary"`
	Actor       string            `json:"actor,omitempty"`
	Source      string            `json:"source,omitempty"`
	URL         string            `json:"url,omitempty"`
	Timestamp   time.Time         `json:"timestamp"`
	EventID     string            `json:"eventId,omitempty"`
	Attributes  map[string]string `json:"attributes,omitempty"`
}

type Dependency struct {
	Service   string    `json:"service"`
	DependsOn string    `json:"dependsOn"`
	Source    string    `json:"source"`
	Count     int64     `json:"count,omitempty"`
	LastSeen  time.Time `json:"lastSeen"`
}

type Validation struct {
	ID          string        `json:"id"`
	Service     string        `json:"service"`
	Environment string        `json:"environment"`
	Version     string        `json:"version,omitempty"`
	EventID     string        `json:"eventId,omitempty"`
	Status      string        `json:"status"`
	Verdict     string        `json:"verdict,omitempty"`
	Summary     string        `json:"summary,omitempty"`
	Checks      []ImpactCheck `json:"checks,omitempty"`
	RequestedAt time.Time     `json:"requestedAt"`
	CompletedAt *time.Time    `json:"completedAt,omitempty"`
}
