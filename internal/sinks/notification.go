/*
Notification is the sink-facing view of an ingested event.

The ingest pipeline produces a Result with the raw CDEvent and whatever it
derived from it (a deployment, an incident, a change). Sinks should not
repeat that interpretation, so FromResult flattens a Result into one
Notification with a kind, the service and environment concerned, a
human-readable title and text, tags and a link. Every sink renders the
same Notification in its own format.

Kinds: deployment, rollback, deployment_failed, removal, incident,
incident_resolved, change, and event for everything else (pipeline runs,
merged changes and other CDEvents that produce no derived record). Filters
that name no kinds receive every kind except event.
*/
package sinks

import (
	"fmt"
	"strings"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/ingest"
	"github.com/iamrajiv/cdevents-otel-bridge/pkg/models"
)

const (
	KindDeployment       = "deployment"
	KindRollback         = "rollback"
	KindDeploymentFailed = "deployment_failed"
	KindRemoval          = "removal"
	KindIncident         = "incident"
	KindIncidentResolved = "incident_resolved"
	KindChange           = "change"
	KindEvent            = "event"
)

var Kinds = []string{
	KindDeployment,
	KindRollback,
	KindDeploymentFailed,
	KindRemoval,
	KindIncident,
	KindIncidentResolved,
	KindChange,
	KindEvent,
}

func KnownKind(kind string) bool {
	for _, k := range Kinds {
		if k == kind {
			return true
		}
	}
	return false
}

type Notification struct {
	Kind        string             `json:"kind"`
	Tenant      string             `json:"tenant,omitempty"`
	Timestamp   time.Time          `json:"timestamp"`
	Service     string             `json:"service,omitempty"`
	Environment string             `json:"environment,omitempty"`
	Title       string             `json:"title"`
	Text        string             `json:"text,omitempty"`
	URL         string             `json:"url,omitempty"`
	Tags        []string           `json:"tags,omitempty"`
	Deployment  *models.Deployment `json:"deployment,omitempty"`
	Incident    *models.Incident   `json:"incident,omitempty"`
	Change      *models.Change     `json:"change,omitempty"`
	Event       *cdevents.CDEvent  `json:"event,omitempty"`
}

func (n *Notification) EventID() string {
	if n.Event != nil {
		return n.Event.Context.ID
	}
	return ""
}

func (n *Notification) EventType() string {
	if n.Event != nil {
		return n.Event.Context.Type
	}
	return ""
}

func FromResult(tenant string, result *ingest.Result) *Notification {
	n := &Notification{Tenant: tenant, Kind: KindEvent, Event: result.Event}
	if result.Event != nil {
		n.Timestamp = result.Event.Context.Timestamp
	}

	switch {
	case result.Deployment != nil:
		d := result.Deployment
		n.Kind = KindDeployment
		if d.Kind == models.DeploymentKindRolledback {
			n.Kind = KindRollback
		}
		n.Deployment = d
		n.Service = d.Service
		n.Environment = d.Environment
		n.Timestamp = d.DeployedAt
		n.URL = firstNonEmpty(d.CompareURL, d.PipelineURL)
		n.Tags = tags(n.Kind, d.Service, d.Environment, "version:"+d.Version)
	case result.Removed || (result.Event != nil && result.Event.ShortType() == cdevents.KindServiceRemoved):
		d := cdevents.ToDeployment(result.Event)
		n.Kind = KindRemoval
		n.Service = d.Service
		n.Environment = d.Environment
		n.Tags = tags(n.Kind, d.Service, d.Environment, "")
	case result.Incident != nil:
		i := result.Incident
		n.Kind = KindIncident
		n.Timestamp = i.DetectedAt
		if i.Status == models.IncidentStatusResolved {
			n.Kind = KindIncidentResolved
			if i.ResolvedAt != nil {
				n.Timestamp = *i.ResolvedAt
			}
		}
		n.Incident = i
		n.Service = i.Service
		n.Environment = i.Environment
		n.URL = i.URL
		n.Tags = tags(n.Kind, i.Service, i.Environment, "severity:"+i.Severity)
	case result.Change != nil:
		c := result.Change
		n.Kind = KindChange
		if c.Kind == models.ChangeKindDeployment {
			n.Kind = KindDeploymentFailed
		}
		n.Change = c
		n.Service = c.Service
		n.Environment = c.Environment
		n.Timestamp = c.Timestamp
		n.URL = c.URL
		n.Tags = tags(n.Kind, c.Service, c.Environment, "change:"+c.Kind)
	default:
		if result.Stored != nil {
			n.Service = result.Stored.Service
			n.Environment = result.Stored.Environment
		}
		if result.Event != nil {
			n.Tags = tags(n.Kind, n.Service, n.Environment, "type:"+result.Event.ShortType())
		}
	}

	n.Title, n.Text = describe(n)
	return n
}

func describe(n *Notification) (string, string) {
	switch n.Kind {
	case KindDeployment, KindRollback:
		return describeDeployment(n)
	case KindRemoval:
		return fmt.Sprintf("%s removed from %s", n.Service, n.Environment), ""
	case KindDeploymentFailed:
		return describeFailedDeployment(n)
	case KindIncident, KindIncidentResolved:
		return describeIncident(n)
	case KindChange:
		return describeChange(n)
	default:
		if n.Event != nil {
			return cdevents.Summarize(n.Event), ""
		}
		return "CDEvent received", ""
	}
}

func describeDeployment(n *Notification) (string, string) {
	d := n.Deployment
	var title string
	switch {
	case n.Kind == KindRollback && d.Version != "":
		title = fmt.Sprintf("%s rolled back to %s in %s", d.Service, d.Version, d.Environment)
	case n.Kind == KindRollback:
		title = fmt.Sprintf("%s rolled back in %s", d.Service, d.Environment)
	case d.Version != "":
		title = fmt.Sprintf("%s %s deployed to %s", d.Service, d.Version, d.Environment)
	default:
		title = fmt.Sprintf("%s deployed to %s", d.Service, d.Environment)
	}

	var lines []string
	if d.DeployedBy != "" {
		lines = append(lines, "Deployed by "+d.DeployedBy)
	}
	if d.CommitSha != "" {
		line := "Commit " + shortSHA(d.CommitSha)
		if d.Branch != "" {
			line += " on " + d.Branch
		}
		lines = append(lines, line)
	}
	if d.PreviousVersion != "" {
		lines = append(lines, "Previous version "+d.PreviousVersion)
	}
	if d.Repository != "" {
		lines = append(lines, "Repository "+d.Repository)
	}
	if d.CompareURL != "" {
		lines = append(lines, "Compare "+d.CompareURL)
	}
	if d.PipelineURL != "" {
		lines = append(lines, "Pipeline "+d.PipelineURL)
	}
	return title, strings.Join(lines, "\n")
}

func describeFailedDeployment(n *Notification) (string, string) {
	c := n.Change
	version := ""
	if c.Attributes != nil {
		version = c.Attributes["version"]
	}
	title := fmt.Sprintf("%s deployment to %s failed", c.Service, c.Environment)
	if version != "" {
		title = fmt.Sprintf("%s deployment of %s to %s failed", c.Service, version, c.Environment)
	}
	var lines []string
	if c.Summary != "" && c.Summary != title {
		lines = append(lines, c.Summary)
	}
	if c.Actor != "" {
		lines = append(lines, "Triggered by "+c.Actor)
	}
	if c.URL != "" {
		lines = append(lines, "Details "+c.URL)
	}
	return title, strings.Join(lines, "\n")
}

func describeIncident(n *Notification) (string, string) {
	i := n.Incident
	where := i.Service
	if i.Environment != "" {
		where += " in " + i.Environment
	}
	if n.Kind == KindIncidentResolved {
		return fmt.Sprintf("Incident on %s resolved", where), i.Description
	}
	severity := i.Severity
	if severity == "" {
		severity = "unknown severity"
	}
	title := fmt.Sprintf("%s incident on %s", severity, where)
	var lines []string
	if i.Description != "" {
		lines = append(lines, i.Description)
	}
	if i.Source != "" {
		lines = append(lines, "Source "+i.Source)
	}
	if i.URL != "" {
		lines = append(lines, "Details "+i.URL)
	}
	return title, strings.Join(lines, "\n")
}

func describeChange(n *Notification) (string, string) {
	c := n.Change
	title := fmt.Sprintf("%s change: %s", c.Kind, c.Summary)
	if c.Service != "" {
		title = fmt.Sprintf("%s change on %s: %s", c.Kind, c.Service, c.Summary)
	}
	var lines []string
	if c.Actor != "" {
		lines = append(lines, "By "+c.Actor)
	}
	if c.URL != "" {
		lines = append(lines, "Details "+c.URL)
	}
	return title, strings.Join(lines, "\n")
}

func tags(kind, service, environment, extra string) []string {
	out := []string{kind}
	if service != "" {
		out = append(out, "service:"+service)
	}
	if environment != "" {
		out = append(out, "environment:"+environment)
	}
	if extra != "" && !strings.HasSuffix(extra, ":") {
		out = append(out, extra)
	}
	return out
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
