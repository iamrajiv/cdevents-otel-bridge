/*
PagerDuty sink: sends a Change Event to the PagerDuty Events API v2 so
responders see deployments next to the alerts they may have caused.

Each notification becomes one change event with the title as summary, the
notification time, the bridge as source, structured custom details (kind,
service, environment, version, commit, deployer) and a link to the compare
or pipeline URL. The integration routing key comes from a PagerDuty Change
Events integration on the service.
*/
package sinks

import (
	"context"
	"time"
)

const defaultPagerDutyURL = "https://events.pagerduty.com"

type PagerDutyOptions struct {
	Name       string
	URL        string
	RoutingKey string
}

type PagerDuty struct {
	opts   PagerDutyOptions
	client *httpClient
}

func NewPagerDuty(opts PagerDutyOptions, client *httpClient) *PagerDuty {
	if opts.Name == "" {
		opts.Name = TypePagerDuty
	}
	if opts.URL == "" {
		opts.URL = defaultPagerDutyURL
	}
	return &PagerDuty{opts: opts, client: client}
}

func (p *PagerDuty) Name() string { return p.opts.Name }

func (p *PagerDuty) Deliver(ctx context.Context, n *Notification) error {
	details := map[string]any{
		"kind":           n.Kind,
		fieldService:     n.Service,
		fieldEnvironment: n.Environment,
	}
	if n.Text != "" {
		details[fieldText] = n.Text
	}
	if d := n.Deployment; d != nil {
		details["version"] = d.Version
		details["commit"] = d.CommitSha
		details["deployedBy"] = d.DeployedBy
		details["previousVersion"] = d.PreviousVersion
	}
	if i := n.Incident; i != nil {
		details["severity"] = i.Severity
		details["status"] = i.Status
	}
	if c := n.Change; c != nil {
		details["changeKind"] = c.Kind
		details["actor"] = c.Actor
	}

	payload := map[string]any{
		"routing_key": p.opts.RoutingKey,
		"payload": map[string]any{
			"summary":        n.Title,
			"timestamp":      n.Timestamp.UTC().Format(time.RFC3339),
			"source":         "cdevents-otel-bridge",
			"custom_details": details,
		},
	}
	if n.URL != "" {
		payload["links"] = []map[string]string{{"href": n.URL, fieldText: "Details"}}
	}
	return p.client.postJSON(ctx, p.opts.Name, p.opts.URL+"/v2/change/enqueue", nil, payload)
}
