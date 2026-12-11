/*
CDEvents sink: forwards the original CDEvent to another consumer as a
CloudEvent in HTTP binary mode (ce-* headers, the CDEvent as the JSON
body), so the bridge can feed another bridge, a CDEvents-aware pipeline
tool or any CloudEvents receiver. Extra static headers cover receivers
that require an API key.
*/
package sinks

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

type CDEventsOptions struct {
	Name    string
	URL     string
	Headers map[string]string
}

type CDEventsOut struct {
	opts   CDEventsOptions
	client *httpClient
}

func NewCDEventsOut(opts CDEventsOptions, client *httpClient) *CDEventsOut {
	if opts.Name == "" {
		opts.Name = TypeCDEvents
	}
	return &CDEventsOut{opts: opts, client: client}
}

func (c *CDEventsOut) Name() string { return c.opts.Name }

func (c *CDEventsOut) Deliver(ctx context.Context, n *Notification) error {
	if n.Event == nil {
		return fmt.Errorf("%w: %s: notification carries no event", ErrPermanent, c.opts.Name)
	}
	body, err := json.Marshal(n.Event)
	if err != nil {
		return fmt.Errorf("%w: %s: encode event: %v", ErrPermanent, c.opts.Name, err)
	}
	headers := map[string]string{
		"ce-specversion": "1.0",
		"ce-id":          n.Event.Context.ID,
		"ce-type":        n.Event.Context.Type,
		"ce-source":      n.Event.Context.Source,
		"ce-time":        n.Event.Context.Timestamp.UTC().Format(time.RFC3339Nano),
	}
	if n.Event.Subject.ID != "" {
		headers["ce-subject"] = n.Event.Subject.ID
	}
	for key, value := range c.opts.Headers {
		headers[key] = value
	}
	return c.client.post(ctx, c.opts.Name, c.opts.URL, headers, body)
}
