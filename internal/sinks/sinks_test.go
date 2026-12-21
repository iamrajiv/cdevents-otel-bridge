/*
Tests for the HTTP sinks against httptest servers: each sink hits the right
path with the right headers and payload, error responses become
StatusErrors classified as permanent or retryable, and Build creates the
right sink for every type.
*/
package sinks

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/config"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/signature"
)

type capture struct {
	mu      sync.Mutex
	method  string
	path    string
	headers http.Header
	body    []byte
	status  int
}

func newCaptureServer(t *testing.T, status int) (*httptest.Server, *capture) {
	t.Helper()
	c := &capture{status: status}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.method = r.Method
		c.path = r.URL.Path
		c.headers = r.Header.Clone()
		c.body = body
		c.mu.Unlock()
		w.WriteHeader(c.status)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(server.Close)
	return server, c
}

func (c *capture) decode(t *testing.T) map[string]any {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	var out map[string]any
	if err := json.Unmarshal(c.body, &out); err != nil {
		t.Fatalf("decode body %s: %v", c.body, err)
	}
	return out
}

func testClient(server *httptest.Server) *httpClient {
	return newHTTPClient(server.Client(), "test")
}

func TestGrafanaAnnotation(t *testing.T) {
	server, c := newCaptureServer(t, http.StatusOK)
	sink := NewGrafana(GrafanaOptions{URL: server.URL + "/", Token: "sa-token", DashboardUID: "abc", PanelID: 3}, testClient(server))
	n := FromResult("", deploymentResult("checkout", "production", "v2.4.0"))
	if err := sink.Deliver(context.Background(), n); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if c.path != "/api/annotations" || c.headers.Get("Authorization") != "Bearer sa-token" {
		t.Fatalf("unexpected request: %s %s %v", c.method, c.path, c.headers)
	}
	if c.headers.Get("User-Agent") != "cdevents-otel-bridge/test" || c.headers.Get("Content-Type") != contentTypeJSON {
		t.Fatalf("unexpected headers: %v", c.headers)
	}
	body := c.decode(t)
	if body["time"].(float64) != float64(n.Timestamp.UnixMilli()) || body["dashboardUID"] != "abc" || body["panelId"].(float64) != 3 {
		t.Fatalf("unexpected payload: %v", body)
	}
	if !strings.HasPrefix(body["text"].(string), n.Title) || len(body["tags"].([]any)) != 4 {
		t.Fatalf("unexpected text or tags: %v", body)
	}

	resolved := FromResult("", incidentResult("checkout", "production", true))
	if err := sink.Deliver(context.Background(), resolved); err != nil {
		t.Fatalf("deliver resolved: %v", err)
	}
	body = c.decode(t)
	if body["timeEnd"] == nil || body["time"].(float64) != float64(resolved.Incident.DetectedAt.UnixMilli()) {
		t.Fatalf("resolved incident should span detection to resolution: %v", body)
	}
}

func TestHoneycombMarker(t *testing.T) {
	server, c := newCaptureServer(t, http.StatusCreated)
	sink := NewHoneycomb(HoneycombOptions{URL: server.URL, APIKey: "hc-key"}, testClient(server))
	n := FromResult("", deploymentResult("checkout", "production", "v2.4.0"))
	if err := sink.Deliver(context.Background(), n); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if c.path != "/1/markers/__all__" || c.headers.Get("X-Honeycomb-Team") != "hc-key" {
		t.Fatalf("unexpected request: %s %v", c.path, c.headers)
	}
	body := c.decode(t)
	if body["type"] != KindDeployment || body["message"] != n.Title || body["start_time"].(float64) != float64(n.Timestamp.Unix()) || body["url"] != n.URL {
		t.Fatalf("unexpected payload: %v", body)
	}
}

func TestSlackMessage(t *testing.T) {
	server, c := newCaptureServer(t, http.StatusOK)
	sink := NewSlack(SlackOptions{URL: server.URL + "/services/T/B/x"}, testClient(server))
	n := FromResult("", deploymentResult("checkout", "production", "v2.4.0"))
	if err := sink.Deliver(context.Background(), n); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	text := c.decode(t)["text"].(string)
	if !strings.HasPrefix(text, "*"+n.Title+"*") || !strings.Contains(text, "<"+n.URL+"|Details>") {
		t.Fatalf("unexpected slack text: %s", text)
	}
}

func TestPagerDutyChangeEvent(t *testing.T) {
	server, c := newCaptureServer(t, http.StatusAccepted)
	sink := NewPagerDuty(PagerDutyOptions{URL: server.URL, RoutingKey: "rk"}, testClient(server))
	n := FromResult("", deploymentResult("checkout", "production", "v2.4.0"))
	if err := sink.Deliver(context.Background(), n); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if c.path != "/v2/change/enqueue" {
		t.Fatalf("unexpected path %s", c.path)
	}
	body := c.decode(t)
	payload := body["payload"].(map[string]any)
	details := payload["custom_details"].(map[string]any)
	if body["routing_key"] != "rk" || payload["summary"] != n.Title || payload["source"] != "cdevents-otel-bridge" || details["version"] != "v2.4.0" {
		t.Fatalf("unexpected payload: %v", body)
	}
	if links := body["links"].([]any); len(links) != 1 || links[0].(map[string]any)["href"] != n.URL {
		t.Fatalf("unexpected links: %v", body["links"])
	}
}

func TestWebhookIsSigned(t *testing.T) {
	server, c := newCaptureServer(t, http.StatusNoContent)
	sink := NewWebhook(WebhookOptions{URL: server.URL + "/hook", Secret: "s3cret", Headers: map[string]string{"X-Custom": "yes"}}, testClient(server))
	n := FromResult("acme", deploymentResult("checkout", "production", "v2.4.0"))
	if err := sink.Deliver(context.Background(), n); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if c.headers.Get("X-Bridge-Event") != KindDeployment || c.headers.Get("X-Bridge-Delivery") != n.EventID() || c.headers.Get("X-Custom") != "yes" {
		t.Fatalf("unexpected headers: %v", c.headers)
	}
	if !signature.Verify(c.headers.Get("X-Bridge-Signature-256"), "s3cret", c.body) {
		t.Fatal("signature does not verify")
	}
	var decoded Notification
	if err := json.Unmarshal(c.body, &decoded); err != nil || decoded.Kind != KindDeployment || decoded.Tenant != "acme" || decoded.Deployment == nil || decoded.Event == nil {
		t.Fatalf("body should be the notification: %v %+v", err, decoded)
	}
}

func TestCDEventsOutIsBinaryCloudEvent(t *testing.T) {
	server, c := newCaptureServer(t, http.StatusCreated)
	sink := NewCDEventsOut(CDEventsOptions{URL: server.URL + "/api/v1/events", Headers: map[string]string{"X-API-Key": "k"}}, testClient(server))
	n := FromResult("", deploymentResult("checkout", "production", "v2.4.0"))
	if err := sink.Deliver(context.Background(), n); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if c.headers.Get("ce-specversion") != "1.0" || c.headers.Get("ce-id") != n.EventID() || c.headers.Get("ce-type") != n.EventType() || c.headers.Get("ce-subject") != "checkout" || c.headers.Get("X-API-Key") != "k" {
		t.Fatalf("unexpected headers: %v", c.headers)
	}
	event, err := cdevents.Parse(c.body)
	if err != nil || event.Context.ID != n.EventID() {
		t.Fatalf("body should be the CDEvent: %v", err)
	}
	if err := sink.Deliver(context.Background(), &Notification{Kind: KindDeployment}); !Permanent(err) {
		t.Fatalf("missing event should be permanent, got %v", err)
	}
}

func TestStatusErrors(t *testing.T) {
	cases := []struct {
		status    int
		permanent bool
	}{
		{http.StatusInternalServerError, false},
		{http.StatusBadGateway, false},
		{http.StatusTooManyRequests, false},
		{http.StatusRequestTimeout, false},
		{http.StatusBadRequest, true},
		{http.StatusNotFound, true},
		{http.StatusUnauthorized, true},
	}
	for _, tc := range cases {
		server, _ := newCaptureServer(t, tc.status)
		sink := NewSlack(SlackOptions{URL: server.URL}, testClient(server))
		err := sink.Deliver(context.Background(), FromResult("", deploymentResult("a", "b", "c")))
		if err == nil {
			t.Fatalf("status %d should be an error", tc.status)
		}
		if Permanent(err) != tc.permanent {
			t.Fatalf("status %d permanent=%v, want %v (%v)", tc.status, Permanent(err), tc.permanent, err)
		}
		if !strings.Contains(err.Error(), "responded") {
			t.Fatalf("error should mention the response: %v", err)
		}
	}
}

func TestBuildCreatesEveryType(t *testing.T) {
	specs := []Spec{
		{Type: TypeGrafana, URL: "http://grafana:3000", Token: "t", Events: []string{KindDeployment}},
		{Name: "hc", Type: TypeHoneycomb, Token: "k", Dataset: "prod"},
		{Type: TypeOTLP, Endpoint: "localhost:4317", Insecure: true},
		{Type: TypeOTLP, Name: "otlp-http", Endpoint: "http://collector:4318", Protocol: ProtocolHTTP},
		{Type: TypeWebhook, URL: "http://hooks/x", Secret: "s", Timeout: 3 * time.Second},
		{Type: TypeSlack, URL: "http://slack/x"},
		{Type: TypePagerDuty, Token: "rk"},
		{Type: TypeCDEvents, URL: "http://bridge/api/v1/events"},
	}
	targets, err := Build(context.Background(), specs, BuildOptions{Version: "1.2.3"})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(targets) != len(specs) {
		t.Fatalf("expected %d targets, got %d", len(specs), len(targets))
	}
	names := make([]string, 0, len(targets))
	for _, target := range targets {
		names = append(names, target.Sink.Name())
	}
	if strings.Join(names, ",") != "grafana,hc,otlp,otlp-http,webhook,slack,pagerduty,cdevents" {
		t.Fatalf("unexpected names: %v", names)
	}
	if targets[0].Filter.Events[0] != KindDeployment || targets[4].Timeout != 3*time.Second {
		t.Fatal("filters and timeouts should be carried over")
	}
	for _, target := range targets {
		if closer, ok := target.Sink.(Closer); ok {
			_ = closer.Close(context.Background())
		}
	}

	if _, err := Build(context.Background(), []Spec{{Type: "pigeon"}}, BuildOptions{}); err == nil || !strings.Contains(err.Error(), "unknown sink type") {
		t.Fatalf("unknown type should fail: %v", err)
	}
	if _, err := Build(context.Background(), []Spec{{Type: TypeOTLP, Endpoint: "x", Protocol: "smoke"}}, BuildOptions{}); err == nil {
		t.Fatal("bad otlp protocol should fail")
	}
}

func TestTypeAndKindListsMatchConfig(t *testing.T) {
	if strings.Join(Types, ",") != strings.Join(config.SinkTypes, ",") {
		t.Fatalf("sink types differ: %v vs %v", Types, config.SinkTypes)
	}
	if strings.Join(Kinds, ",") != strings.Join(config.SinkEvents, ",") {
		t.Fatalf("event kinds differ: %v vs %v", Kinds, config.SinkEvents)
	}
}
