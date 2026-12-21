/*
Slack sink: posts a short mrkdwn message to a Slack incoming webhook URL.
The title is bold, the descriptive lines follow, and the notification's
link is attached as a "Details" link when present.
*/
package sinks

import (
	"context"
	"strings"
)

type SlackOptions struct {
	Name string
	URL  string
}

type Slack struct {
	opts   SlackOptions
	client *httpClient
}

func NewSlack(opts SlackOptions, client *httpClient) *Slack {
	if opts.Name == "" {
		opts.Name = TypeSlack
	}
	return &Slack{opts: opts, client: client}
}

func (s *Slack) Name() string { return s.opts.Name }

func (s *Slack) Deliver(ctx context.Context, n *Notification) error {
	var b strings.Builder
	b.WriteString("*")
	b.WriteString(n.Title)
	b.WriteString("*")
	if n.Text != "" {
		b.WriteString("\n")
		b.WriteString(n.Text)
	}
	if n.URL != "" {
		b.WriteString("\n<")
		b.WriteString(n.URL)
		b.WriteString("|Details>")
	}
	return s.client.postJSON(ctx, s.opts.Name, s.opts.URL, nil, map[string]any{fieldText: b.String()})
}
