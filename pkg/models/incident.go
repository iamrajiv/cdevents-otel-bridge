/*
Package models defines the core data structures for the CDEvents-OTel Bridge.

This file contains the Incident model, which represents an operational
problem detected in an environment. Incidents arrive either as CDEvents
(incident.detected, incident.reported, incident.resolved) or through the
incident webhooks (Alertmanager, PagerDuty, Opsgenie, incident.io), in which
case Source names the tool and URL points back at it. Incidents are the
"failure" half of change failure rate and recovery time, and the starting
point of the incident-to-commit chain.

The Duration method calculates the total time from detection to resolution.
*/
package models

import "time"

const (
	IncidentStatusDetected = "detected"
	IncidentStatusReported = "reported"
	IncidentStatusResolved = "resolved"
)

type Incident struct {
	ID               string            `json:"id"`
	Service          string            `json:"service"`
	Environment      string            `json:"environment"`
	Severity         string            `json:"severity"`
	Description      string            `json:"description"`
	Status           string            `json:"status"`
	Source           string            `json:"source,omitempty"`
	URL              string            `json:"url,omitempty"`
	Labels           map[string]string `json:"labels,omitempty"`
	DetectedAt       time.Time         `json:"detectedAt"`
	ResolvedAt       *time.Time        `json:"resolvedAt,omitempty"`
	RootCause        string            `json:"rootCause,omitempty"`
	EventID          string            `json:"eventId"`
	ChainID          string            `json:"chainId,omitempty"`
	DeploymentID     string            `json:"deploymentId,omitempty"`
	Links            []Link            `json:"links,omitempty"`
	LinkedDeployment *Deployment       `json:"linkedDeployment,omitempty"`
}

func (i *Incident) Duration() *time.Duration {
	if i.ResolvedAt == nil {
		return nil
	}
	d := i.ResolvedAt.Sub(i.DetectedAt)
	return &d
}
