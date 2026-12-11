/*
Honeycomb sink: creates a marker through the Honeycomb Markers API so
deployments and incidents show as vertical lines on query graphs.

Markers go to one dataset, or to every dataset of the environment when the
dataset is "__all__" (the default). The marker type is the notification
kind, the message is the title, and resolved incidents get an end time.
The API key is sent in the X-Honeycomb-Team header.
*/
package sinks

import (
	"context"
	"net/url"
	"strings"
)

const (
	defaultHoneycombURL     = "https://api.honeycomb.io"
	defaultHoneycombDataset = "__all__"
)

type HoneycombOptions struct {
	Name    string
	URL     string
	APIKey  string
	Dataset string
}

type Honeycomb struct {
	opts   HoneycombOptions
	client *httpClient
}

func NewHoneycomb(opts HoneycombOptions, client *httpClient) *Honeycomb {
	if opts.Name == "" {
		opts.Name = TypeHoneycomb
	}
	if opts.URL == "" {
		opts.URL = defaultHoneycombURL
	}
	if opts.Dataset == "" {
		opts.Dataset = defaultHoneycombDataset
	}
	opts.URL = strings.TrimRight(opts.URL, "/")
	return &Honeycomb{opts: opts, client: client}
}

func (h *Honeycomb) Name() string { return h.opts.Name }

func (h *Honeycomb) Deliver(ctx context.Context, n *Notification) error {
	payload := map[string]any{
		"message":    n.Title,
		"type":       n.Kind,
		"start_time": n.Timestamp.Unix(),
	}
	if n.URL != "" {
		payload["url"] = n.URL
	}
	if n.Kind == KindIncidentResolved && n.Incident != nil && !n.Incident.DetectedAt.IsZero() {
		payload["start_time"] = n.Incident.DetectedAt.Unix()
		payload["end_time"] = n.Timestamp.Unix()
	}
	headers := map[string]string{"X-Honeycomb-Team": h.opts.APIKey}
	endpoint := h.opts.URL + "/1/markers/" + url.PathEscape(h.opts.Dataset)
	return h.client.postJSON(ctx, h.opts.Name, endpoint, headers, payload)
}
