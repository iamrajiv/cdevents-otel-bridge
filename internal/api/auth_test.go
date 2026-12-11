/*
Unit tests for API key and webhook signature authentication.
*/
package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/storage"
)

func request(headers map[string]string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/events", nil)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	return r
}

func TestOpenModeAllowsEverything(t *testing.T) {
	a := NewAuthenticator(AuthConfig{})
	if !a.IngestOpen() || !a.ReadOpen() {
		t.Fatal("no credentials means open")
	}
	p, err := a.AuthorizeIngest(request(nil), []byte("x"))
	if err != nil || p.Tenant != storage.DefaultTenant {
		t.Errorf("open ingest: %+v %v", p, err)
	}
	if _, err := a.AuthorizeRead(request(nil)); err != nil {
		t.Errorf("open read: %v", err)
	}
	if NewAuthenticator(AuthConfig{APIKeys: []APIKey{{Key: "", Roles: []string{RoleAdmin}}}}).IngestOpen() != true {
		t.Error("empty keys are ignored")
	}
}

func TestAPIKeys(t *testing.T) {
	a := NewAuthenticator(AuthConfig{APIKeys: []APIKey{
		{Key: "ingest-key", Tenant: "team-a", Roles: []string{RoleIngest}},
		{Key: "read-key", Roles: []string{RoleRead}},
		{Key: "admin-key", Tenant: "ops", Roles: []string{RoleAdmin}},
	}})
	if a.IngestOpen() || a.ReadOpen() {
		t.Fatal("keys should close both capabilities")
	}

	p, err := a.AuthorizeIngest(request(map[string]string{"Authorization": "Bearer ingest-key"}), nil)
	if err != nil || p.Tenant != "team-a" {
		t.Errorf("bearer ingest: %+v %v", p, err)
	}
	p, err = a.AuthorizeIngest(request(map[string]string{"X-API-Key": "admin-key"}), nil)
	if err != nil || p.Tenant != "ops" {
		t.Errorf("admin can ingest: %+v %v", p, err)
	}
	if _, err := a.AuthorizeIngest(request(map[string]string{"X-API-Key": "read-key"}), nil); !errors.Is(err, ErrForbidden) {
		t.Errorf("read key must not ingest, got %v", err)
	}
	if _, err := a.AuthorizeIngest(request(map[string]string{"X-API-Key": "wrong"}), nil); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("unknown key: %v", err)
	}
	if _, err := a.AuthorizeIngest(request(nil), nil); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("missing key: %v", err)
	}

	p, err = a.AuthorizeRead(request(map[string]string{"Authorization": "bearer read-key"}))
	if err != nil || p.Tenant != storage.DefaultTenant {
		t.Errorf("read key: %+v %v", p, err)
	}
	if _, err := a.AuthorizeRead(request(map[string]string{"X-API-Key": "ingest-key"})); !errors.Is(err, ErrForbidden) {
		t.Errorf("ingest key must not read, got %v", err)
	}
	if _, err := a.AuthorizeRead(request(nil)); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("missing read key: %v", err)
	}
}

func TestReadStaysOpenWithOnlyIngestKeys(t *testing.T) {
	a := NewAuthenticator(AuthConfig{APIKeys: []APIKey{{Key: "ingest-key", Tenant: "team-a", Roles: []string{RoleIngest}}}})
	if !a.ReadOpen() {
		t.Fatal("read should stay open")
	}
	p, err := a.AuthorizeRead(request(map[string]string{"X-API-Key": "ingest-key"}))
	if err != nil || p.Tenant != "team-a" {
		t.Errorf("a presented key still selects the tenant in open mode: %+v %v", p, err)
	}
	p, _ = a.AuthorizeRead(request(nil))
	if p.Tenant != storage.DefaultTenant {
		t.Error("anonymous read uses the default tenant")
	}
}

func TestWebhookSignatures(t *testing.T) {
	body := []byte(`{"hello":"world"}`)
	a := NewAuthenticator(AuthConfig{Webhooks: []WebhookSecret{
		{Name: "github", Scheme: SchemeGitHubSHA256, Secret: "gh-secret", Tenant: "team-gh"},
		{Name: "generic", Scheme: SchemeGenericSHA256, Secret: "gen-secret"},
		{Name: "gitlab", Scheme: SchemeGitLabToken, Secret: "gl-token"},
	}})
	if a.IngestOpen() {
		t.Fatal("webhook secrets should close ingest")
	}

	p, err := a.AuthorizeIngest(request(map[string]string{"X-Hub-Signature-256": SignBody("gh-secret", body)}), body)
	if err != nil || p.Tenant != "team-gh" || p.Name != "webhook:github" {
		t.Errorf("github signature: %+v %v", p, err)
	}
	upper := "SHA256=" + SignBody("gh-secret", body)[7:]
	if _, err := a.AuthorizeIngest(request(map[string]string{"X-Hub-Signature-256": upper}), body); err != nil {
		t.Errorf("signature prefix should be case-insensitive: %v", err)
	}
	if _, err := a.AuthorizeIngest(request(map[string]string{"X-Bridge-Signature-256": SignBody("gen-secret", body)}), body); err != nil {
		t.Errorf("generic signature: %v", err)
	}
	if _, err := a.AuthorizeIngest(request(map[string]string{"X-Gitlab-Token": "gl-token"}), body); err != nil {
		t.Errorf("gitlab token: %v", err)
	}

	tampered := append([]byte{}, body...)
	tampered[0] = '['
	if _, err := a.AuthorizeIngest(request(map[string]string{"X-Hub-Signature-256": SignBody("gh-secret", body)}), tampered); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("tampered body must fail, got %v", err)
	}
	if _, err := a.AuthorizeIngest(request(map[string]string{"X-Hub-Signature-256": "sha256=zz"}), body); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("invalid hex must fail, got %v", err)
	}
	if _, err := a.AuthorizeIngest(request(map[string]string{"X-Hub-Signature-256": SignBody("other", body)}), body); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("wrong secret must fail, got %v", err)
	}
	if _, err := a.AuthorizeIngest(request(map[string]string{"X-Gitlab-Token": "nope"}), body); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("wrong token must fail, got %v", err)
	}
	if _, err := a.AuthorizeIngest(request(nil), body); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("no credentials must fail, got %v", err)
	}
}

func TestRequireReadMiddleware(t *testing.T) {
	a := NewAuthenticator(AuthConfig{APIKeys: []APIKey{{Key: "read-key", Tenant: "acme", Roles: []string{RoleRead}}}})
	var seenTenant string
	handler := a.RequireRead(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenTenant = storage.TenantFrom(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, request(map[string]string{"X-API-Key": "read-key"}))
	if rec.Code != http.StatusOK || seenTenant != "acme" {
		t.Errorf("authorized request: %d tenant=%q", rec.Code, seenTenant)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, request(nil))
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") == "" {
		t.Errorf("unauthenticated request: %d", rec.Code)
	}

	forbidden := NewAuthenticator(AuthConfig{APIKeys: []APIKey{{Key: "k", Roles: []string{RoleRead}}, {Key: "i", Roles: []string{RoleIngest}}}})
	rec = httptest.NewRecorder()
	forbidden.RequireRead(handler).ServeHTTP(rec, request(map[string]string{"X-API-Key": "i"}))
	if rec.Code != http.StatusForbidden {
		t.Errorf("forbidden request: %d", rec.Code)
	}
}
