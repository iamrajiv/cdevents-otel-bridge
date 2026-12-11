/*
Package models defines the core data structures for the CDEvents-OTel Bridge.

This file contains the models produced by deployment impact analysis. An
Impact is the bridge's judgement of how a deployment behaved once it had been
running for a while: one ImpactCheck per configured signal (error rate, p95
latency, restarts, ...) comparing a window before the deployment with a window
after it, an overall verdict, and, when the verdict is degraded, a
RollbackAdvice naming the previous artifact and the commands that would
restore it. ImpactJob is the persisted schedule entry that makes the analysis
survive a restart.
*/
package models

import "time"

const (
	VerdictPending  = "pending"
	VerdictHealthy  = "healthy"
	VerdictDegraded = "degraded"
	VerdictUnknown  = "unknown"
)

type Impact struct {
	Verdict     string          `json:"verdict"`
	EvaluatedAt time.Time       `json:"evaluatedAt"`
	Summary     string          `json:"summary,omitempty"`
	Checks      []ImpactCheck   `json:"checks,omitempty"`
	Rollback    *RollbackAdvice `json:"rollback,omitempty"`
}

type ImpactCheck struct {
	Name           string  `json:"name"`
	Query          string  `json:"query,omitempty"`
	Direction      string  `json:"direction,omitempty"`
	Before         float64 `json:"before"`
	After          float64 `json:"after"`
	RelativeChange float64 `json:"relativeChange"`
	PValue         float64 `json:"pValue,omitempty"`
	Samples        int     `json:"samples,omitempty"`
	Passed         bool    `json:"passed"`
	Reason         string  `json:"reason,omitempty"`
}

type RollbackAdvice struct {
	ToVersion  string   `json:"toVersion,omitempty"`
	ToCommit   string   `json:"toCommit,omitempty"`
	ToArtifact string   `json:"toArtifact,omitempty"`
	Commands   []string `json:"commands,omitempty"`
}

type ImpactJob struct {
	ID          string    `json:"id"`
	Service     string    `json:"service"`
	Environment string    `json:"environment"`
	EventID     string    `json:"eventId"`
	DueAt       time.Time `json:"dueAt"`
	Attempts    int       `json:"attempts"`
}
