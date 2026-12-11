/*
Spec describes one configured sink independently of the configuration
package, and Build turns a list of specs into dispatcher targets. Keeping
the translation here means the configuration layer only validates shapes
while this package owns which fields each sink type needs.
*/
package sinks

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

const (
	TypeGrafana   = "grafana"
	TypeHoneycomb = "honeycomb"
	TypeOTLP      = "otlp"
	TypeWebhook   = "webhook"
	TypeSlack     = "slack"
	TypePagerDuty = "pagerduty"
	TypeCDEvents  = "cdevents"
)

var Types = []string{TypeGrafana, TypeHoneycomb, TypeOTLP, TypeWebhook, TypeSlack, TypePagerDuty, TypeCDEvents}

func KnownType(t string) bool {
	return contains(Types, t)
}

type Spec struct {
	Name         string
	Type         string
	URL          string
	Token        string
	Secret       string
	Dataset      string
	Endpoint     string
	Protocol     string
	Insecure     bool
	Headers      map[string]string
	Events       []string
	Services     []string
	Environments []string
	Timeout      time.Duration
	DashboardUID string
	PanelID      int
}

type BuildOptions struct {
	Version    string
	HTTPClient *http.Client
	Logger     *slog.Logger
}

func Build(ctx context.Context, specs []Spec, opts BuildOptions) ([]Target, error) {
	client := newHTTPClient(opts.HTTPClient, opts.Version)
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	targets := make([]Target, 0, len(specs))
	for i, spec := range specs {
		sink, err := buildSink(ctx, spec, client, opts.Version)
		if err != nil {
			return nil, fmt.Errorf("sinks[%d]: %w", i, err)
		}
		targets = append(targets, Target{
			Sink:    sink,
			Filter:  Filter{Events: spec.Events, Services: spec.Services, Environments: spec.Environments},
			Timeout: spec.Timeout,
		})
		logger.Info("sink configured", "sink", sink.Name(), "type", spec.Type, "events", spec.Events)
	}
	return targets, nil
}

func buildSink(ctx context.Context, spec Spec, client *httpClient, version string) (Sink, error) {
	switch strings.ToLower(spec.Type) {
	case TypeGrafana:
		return NewGrafana(GrafanaOptions{Name: spec.Name, URL: spec.URL, Token: spec.Token, DashboardUID: spec.DashboardUID, PanelID: spec.PanelID}, client), nil
	case TypeHoneycomb:
		return NewHoneycomb(HoneycombOptions{Name: spec.Name, URL: spec.URL, APIKey: spec.Token, Dataset: spec.Dataset}, client), nil
	case TypeOTLP:
		return NewOTLP(ctx, OTLPOptions{Name: spec.Name, Endpoint: spec.Endpoint, Protocol: spec.Protocol, Insecure: spec.Insecure, Headers: spec.Headers, Version: version})
	case TypeWebhook:
		return NewWebhook(WebhookOptions{Name: spec.Name, URL: spec.URL, Secret: spec.Secret, Headers: spec.Headers}, client), nil
	case TypeSlack:
		return NewSlack(SlackOptions{Name: spec.Name, URL: spec.URL}, client), nil
	case TypePagerDuty:
		return NewPagerDuty(PagerDutyOptions{Name: spec.Name, URL: spec.URL, RoutingKey: spec.Token}, client), nil
	case TypeCDEvents:
		return NewCDEventsOut(CDEventsOptions{Name: spec.Name, URL: spec.URL, Headers: spec.Headers}, client), nil
	default:
		return nil, fmt.Errorf("unknown sink type %q (one of %s)", spec.Type, strings.Join(Types, ", "))
	}
}
