/*
Unit tests for the native webhook endpoint: adapter lookup, ignored and
invalid payloads, deployments derived from GitHub and simple payloads,
deduplication of redelivered webhooks, signature authentication and the
adapter listing.
*/
package api

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/storage"
	"github.com/iamrajiv/cdevents-otel-bridge/pkg/models"
)

func githubFixture(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "adapters", "testdata", "github_deployment_status_success.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return string(data)
}

func TestWebhookGitHubDeployment(t *testing.T) {
	store := storage.NewMemoryStorage()
	h := newTestHandler(t, store)
	body := githubFixture(t)

	rec := do(t, h, http.MethodPost, "/api/v1/webhooks/github", body, "X-GitHub-Event", "deployment_status")
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp WebhookResponse
	decode(t, rec, &resp)
	if resp.Status != "accepted" || resp.Adapter != "github" || resp.Accepted != 1 || len(resp.Events) != 1 {
		t.Errorf("response = %+v", resp)
	}
	if resp.Events[0].Deployment == nil || resp.Events[0].Deployment.Service != "checkout" || resp.Events[0].Deployment.Version != "v2.4.0" || !resp.Events[0].Deployment.Current {
		t.Errorf("deployment outcome = %+v", resp.Events[0].Deployment)
	}

	rec = do(t, h, http.MethodPost, "/api/v1/webhooks/github", body, "X-GitHub-Event", "deployment_status")
	resp = WebhookResponse{}
	decode(t, rec, &resp)
	if rec.Code != http.StatusOK || resp.Status != "duplicate" || resp.Duplicates != 1 || resp.Accepted != 0 {
		t.Errorf("redelivery should be a duplicate: %d %+v", rec.Code, resp)
	}

	current := do(t, h, http.MethodGet, "/api/v1/deployments/checkout?environment=production", "")
	var got struct {
		Deployment *models.Deployment `json:"deployment"`
	}
	decode(t, current, &got)
	if got.Deployment == nil || got.Deployment.CommitSha != "a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0" || got.Deployment.DeployedBy != "github" {
		t.Errorf("stored deployment = %+v", got.Deployment)
	}
}

func TestWebhookIgnoredInvalidAndUnknown(t *testing.T) {
	h := newTestHandler(t, nil)

	rec := do(t, h, http.MethodPost, "/api/v1/webhooks/github", `{"zen": "keep it logically awesome"}`, "X-GitHub-Event", "ping")
	if rec.Code != http.StatusOK {
		t.Fatalf("ping status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp WebhookResponse
	decode(t, rec, &resp)
	if resp.Status != "ignored" || resp.Reason == "" {
		t.Errorf("ping response = %+v", resp)
	}

	assertError(t, do(t, h, http.MethodPost, "/api/v1/webhooks/github", `{not json`), http.StatusBadRequest, "invalid_webhook")
	assertError(t, do(t, h, http.MethodPost, "/api/v1/webhooks/simple", `{"environment": "prod"}`), http.StatusBadRequest, "invalid_webhook")
	assertError(t, do(t, h, http.MethodPost, "/api/v1/webhooks/nope", `{}`), http.StatusNotFound, "unknown_adapter")
}

func TestWebhookSimpleAndFailed(t *testing.T) {
	h := newTestHandler(t, nil)

	rec := do(t, h, http.MethodPost, "/api/v1/webhooks/simple", `{"service": "web", "environment": "production", "version": "v7", "commit": "abc", "repository": "github.com/org/web"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp WebhookResponse
	decode(t, rec, &resp)
	if resp.Accepted != 1 || resp.Events[0].Deployment == nil || resp.Events[0].Deployment.Version != "v7" {
		t.Errorf("response = %+v", resp)
	}

	rec = do(t, h, http.MethodPost, "/api/v1/webhooks/simple", `{"service": "web", "environment": "production", "version": "v8", "status": "failed"}`)
	resp = WebhookResponse{}
	decode(t, rec, &resp)
	if rec.Code != http.StatusCreated || resp.Events[0].Change == nil || resp.Events[0].Change.Kind != "deployment" || resp.Events[0].Deployment != nil {
		t.Errorf("failed deployment should produce a change record: %d %+v", rec.Code, resp)
	}

	current := do(t, h, http.MethodGet, "/api/v1/deployments/web", "")
	var got struct {
		Deployment *models.Deployment `json:"deployment"`
	}
	decode(t, current, &got)
	if got.Deployment.Version != "v7" {
		t.Errorf("a failed deployment must not change the current version, got %q", got.Deployment.Version)
	}
}

func TestWebhookAuthentication(t *testing.T) {
	server := newTestServer(t, nil, func(o *Options) {
		o.Auth = AuthConfig{Webhooks: []WebhookSecret{{Name: "github", Scheme: SchemeGitHubSHA256, Secret: "gh-secret"}}}
	})
	h := server.Handler()
	body := githubFixture(t)

	assertError(t, do(t, h, http.MethodPost, "/api/v1/webhooks/github", body, "X-GitHub-Event", "deployment_status"), http.StatusUnauthorized, "unauthorized")
	rec := do(t, h, http.MethodPost, "/api/v1/webhooks/github", body, "X-GitHub-Event", "deployment_status", "X-Hub-Signature-256", SignBody("gh-secret", []byte(body)))
	if rec.Code != http.StatusCreated {
		t.Errorf("signed webhook should be accepted: %d %s", rec.Code, rec.Body.String())
	}
}

func TestListWebhooks(t *testing.T) {
	rec := do(t, newTestHandler(t, nil), http.MethodGet, "/api/v1/webhooks", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var resp struct {
		Adapters []string `json:"adapters"`
	}
	decode(t, rec, &resp)
	if len(resp.Adapters) != 5 || resp.Adapters[0] != "argocd" {
		t.Errorf("adapters = %v", resp.Adapters)
	}
}
