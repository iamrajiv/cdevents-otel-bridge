/*
Grafana sink: creates an annotation through the Grafana HTTP API for every
notification, so deployments, rollbacks and incidents appear as markers on
any dashboard whose annotation query matches the tags.

The annotation carries the notification's tags (kind, service, environment,
version or severity), its title and text, and a time range for resolved
incidents. Authentication is a service account token sent as a bearer
token; credentials embedded in the URL (http://user:pass@host) are sent as
basic auth by the HTTP client. dashboardUID and panelId pin the annotation
to one panel instead of the organization-wide list.
*/
package sinks

import (
	"context"
	"strings"
)

type GrafanaOptions struct {
	Name         string
	URL          string
	Token        string
	DashboardUID string
	PanelID      int
}

type Grafana struct {
	opts   GrafanaOptions
	client *httpClient
}

func NewGrafana(opts GrafanaOptions, client *httpClient) *Grafana {
	if opts.Name == "" {
		opts.Name = TypeGrafana
	}
	opts.URL = strings.TrimRight(opts.URL, "/")
	return &Grafana{opts: opts, client: client}
}

func (g *Grafana) Name() string { return g.opts.Name }

func (g *Grafana) Deliver(ctx context.Context, n *Notification) error {
	payload := map[string]any{
		"time":    n.Timestamp.UnixMilli(),
		"tags":    n.Tags,
		fieldText: annotationText(n),
	}
	if n.Kind == KindIncidentResolved && n.Incident != nil && !n.Incident.DetectedAt.IsZero() {
		payload["time"] = n.Incident.DetectedAt.UnixMilli()
		payload["timeEnd"] = n.Timestamp.UnixMilli()
	}
	if g.opts.DashboardUID != "" {
		payload["dashboardUID"] = g.opts.DashboardUID
		if g.opts.PanelID > 0 {
			payload["panelId"] = g.opts.PanelID
		}
	}

	headers := map[string]string{}
	if g.opts.Token != "" {
		headers["Authorization"] = "Bearer " + g.opts.Token
	}
	return g.client.postJSON(ctx, g.opts.Name, g.opts.URL+"/api/annotations", headers, payload)
}

func annotationText(n *Notification) string {
	parts := []string{n.Title}
	if n.Text != "" {
		parts = append(parts, n.Text)
	}
	if n.URL != "" && !strings.Contains(n.Text, n.URL) {
		parts = append(parts, n.URL)
	}
	return strings.Join(parts, "\n")
}
