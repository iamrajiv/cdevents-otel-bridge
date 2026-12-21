/*
Package sinks pushes what the bridge learns to the places teams already
look: Grafana annotations, Honeycomb markers, an OTLP log event for any
OpenTelemetry backend, a signed generic webhook, Slack, PagerDuty Change
Events and a CDEvents consumer (CloudEvents binary mode).

A Sink renders a Notification in its own format and delivers it once;
the Dispatcher decides which sinks receive which notifications (per-sink
filters on kind, service and environment), queues deliveries so ingestion
never waits on a third party, retries failures with exponential backoff and
counts every outcome in Prometheus. Errors that will not succeed on retry
(4xx responses other than 408 and 429, malformed payloads) are wrapped
with ErrPermanent or carried as a StatusError that reports Permanent().
*/
package sinks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	contentTypeJSON  = "application/json"
	defaultTimeout   = 10 * time.Second
	maxErrorBodySize = 512

	fieldText        = "text"
	fieldService     = "service"
	fieldEnvironment = "environment"
)

var ErrPermanent = errors.New("permanent delivery failure")

type Sink interface {
	Name() string
	Deliver(ctx context.Context, n *Notification) error
}

type Closer interface {
	Close(ctx context.Context) error
}

type Filter struct {
	Events       []string
	Services     []string
	Environments []string
}

func (f Filter) Matches(n *Notification) bool {
	if len(f.Events) == 0 {
		if n.Kind == KindEvent {
			return false
		}
	} else if !contains(f.Events, n.Kind) {
		return false
	}
	if len(f.Services) > 0 && !contains(f.Services, n.Service) {
		return false
	}
	if len(f.Environments) > 0 && !contains(f.Environments, n.Environment) {
		return false
	}
	return true
}

type Target struct {
	Sink    Sink
	Filter  Filter
	Timeout time.Duration
}

type StatusError struct {
	Sink   string
	Status int
	Body   string
}

func (e *StatusError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("%s responded %d", e.Sink, e.Status)
	}
	return fmt.Sprintf("%s responded %d: %s", e.Sink, e.Status, e.Body)
}

func (e *StatusError) Permanent() bool {
	if e.Status < 400 || e.Status >= 500 {
		return false
	}
	return e.Status != http.StatusRequestTimeout && e.Status != http.StatusTooManyRequests
}

func Permanent(err error) bool {
	if errors.Is(err, ErrPermanent) {
		return true
	}
	var statusErr *StatusError
	if errors.As(err, &statusErr) {
		return statusErr.Permanent()
	}
	return false
}

type httpClient struct {
	client    *http.Client
	userAgent string
}

func newHTTPClient(client *http.Client, version string) *httpClient {
	if client == nil {
		client = &http.Client{Timeout: defaultTimeout}
	}
	if version == "" {
		version = "dev"
	}
	return &httpClient{client: client, userAgent: "cdevents-otel-bridge/" + version}
}

func (c *httpClient) post(ctx context.Context, sink, url string, headers map[string]string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrPermanent, sink, err)
	}
	req.Header.Set("Content-Type", contentTypeJSON)
	req.Header.Set("User-Agent", c.userAgent)
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", sink, err)
	}
	defer resp.Body.Close()

	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodySize))
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return &StatusError{Sink: sink, Status: resp.StatusCode, Body: strings.TrimSpace(string(snippet))}
}

func (c *httpClient) postJSON(ctx context.Context, sink, url string, headers map[string]string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("%w: %s: encode payload: %v", ErrPermanent, sink, err)
	}
	return c.post(ctx, sink, url, headers, body)
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}
