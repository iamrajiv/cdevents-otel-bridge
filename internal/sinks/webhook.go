/*
Webhook sink: posts the full Notification as JSON to any HTTP endpoint.

The request carries X-Bridge-Event (the kind), X-Bridge-Delivery (the
CDEvent id, stable across retries so receivers can deduplicate) and, when a
secret is configured, X-Bridge-Signature-256 with an HMAC-SHA256 of the
body in the "sha256=<hex>" format so receivers can verify the sender.
Extra static headers can be added for receivers that expect their own
authentication.
*/
package sinks

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/signature"
)

type WebhookOptions struct {
	Name    string
	URL     string
	Secret  string
	Headers map[string]string
}

type Webhook struct {
	opts   WebhookOptions
	client *httpClient
}

func NewWebhook(opts WebhookOptions, client *httpClient) *Webhook {
	if opts.Name == "" {
		opts.Name = TypeWebhook
	}
	return &Webhook{opts: opts, client: client}
}

func (w *Webhook) Name() string { return w.opts.Name }

func (w *Webhook) Deliver(ctx context.Context, n *Notification) error {
	body, err := json.Marshal(n)
	if err != nil {
		return fmt.Errorf("%w: %s: encode notification: %v", ErrPermanent, w.opts.Name, err)
	}
	headers := map[string]string{
		"X-Bridge-Event":     n.Kind,
		"X-Bridge-Delivery":  n.EventID(),
		"X-Bridge-Timestamp": time.Now().UTC().Format(time.RFC3339),
	}
	if w.opts.Secret != "" {
		headers["X-Bridge-Signature-256"] = signature.Sign(w.opts.Secret, body)
	}
	for key, value := range w.opts.Headers {
		headers[key] = value
	}
	return w.client.post(ctx, w.opts.Name, w.opts.URL, headers, body)
}
