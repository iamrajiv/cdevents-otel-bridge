/*
Unit tests for the native webhook adapters, driven by recorded payloads under
testdata. Each adapter is checked for the CDEvent it produces (type, id,
service, environment, version, commit), for the payloads it ignores, and for
the payloads it rejects.
*/
package adapters

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
	"github.com/iamrajiv/cdevents-otel-bridge/pkg/models"
)

var fixedNow = func() time.Time { return time.Date(2026, 1, 15, 9, 0, 0, 0, time.UTC) }

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return data
}

func requestWith(headers map[string]string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/x", nil)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	return r
}

func translateOne(t *testing.T, a Adapter, r *http.Request, body []byte) *cdevents.CDEvent {
	t.Helper()
	events, err := a.Translate(r, body)
	if err != nil {
		t.Fatalf("%s Translate failed: %v", a.Name(), err)
	}
	if len(events) != 1 {
		t.Fatalf("%s produced %d events, want 1", a.Name(), len(events))
	}
	if err := cdevents.Validate(events[0]); err != nil {
		t.Fatalf("%s produced an invalid CDEvent: %v", a.Name(), err)
	}
	return events[0]
}

func TestGitHubDeploymentSuccess(t *testing.T) {
	a := NewGitHubAdapter(fixedNow)
	event := translateOne(t, a, requestWith(map[string]string{"X-GitHub-Event": "deployment_status"}), fixture(t, "github_deployment_status_success.json"))

	if event.ShortType() != cdevents.KindServiceDeployed || event.Context.ID != "github-deployment-1001-2001" {
		t.Errorf("type/id = %s/%s", event.Context.Type, event.Context.ID)
	}
	if event.Context.Source != "https://github.com/demo/checkout" || !event.Context.Timestamp.Equal(time.Date(2026, 1, 15, 10, 30, 0, 0, time.UTC)) {
		t.Errorf("source/time = %s/%s", event.Context.Source, event.Context.Timestamp)
	}
	d := cdevents.ToDeployment(event)
	if d.Service != "checkout" || d.Environment != "production" || d.Version != "v2.4.0" {
		t.Errorf("service/env/version = %s/%s/%s", d.Service, d.Environment, d.Version)
	}
	if d.CommitSha != "a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0" || d.Branch != "main" || d.Repository != "https://github.com/demo/checkout" {
		t.Errorf("commit/branch/repo = %s/%s/%s", d.CommitSha, d.Branch, d.Repository)
	}
	if d.PipelineID != "9001" || d.PipelineURL != "https://github.com/demo/checkout/actions/runs/9001" || d.DeployedBy != "github" || d.Author != "octocat" {
		t.Errorf("pipeline/deployer/author = %s/%s/%s/%s", d.PipelineID, d.PipelineURL, d.DeployedBy, d.Author)
	}
	if d.ArtifactID != "checkout:v2.4.0" {
		t.Errorf("artifact = %q", d.ArtifactID)
	}
}

func TestGitHubDeploymentFailureAndIgnored(t *testing.T) {
	a := NewGitHubAdapter(fixedNow)
	event := translateOne(t, a, requestWith(nil), fixture(t, "github_deployment_status_failure.json"))
	if !event.IsCustom() || event.ShortType() != "github-deployment.failed" {
		t.Errorf("failure should be a custom failed event, got %s", event.Context.Type)
	}
	change := cdevents.ToChange(event)
	if change.Service != "checkout" || change.Environment != "staging" || change.Kind != "deployment" {
		t.Errorf("change = %+v", change)
	}
	d := cdevents.ToDeployment(event)
	if d.Version != "ffffffffffff" || d.Branch != "main" {
		t.Errorf("branch ref should yield short sha version and branch: %s/%s", d.Version, d.Branch)
	}

	pending := strings.Replace(string(fixture(t, "github_deployment_status_success.json")), `"state": "success"`, `"state": "in_progress"`, 1)
	if _, err := a.Translate(requestWith(nil), []byte(pending)); !errors.Is(err, ErrIgnored) {
		t.Errorf("non-terminal state should be ignored, got %v", err)
	}
	if _, err := a.Translate(requestWith(map[string]string{"X-GitHub-Event": "ping"}), []byte(`{"zen": "hi"}`)); !errors.Is(err, ErrIgnored) {
		t.Errorf("ping should be ignored, got %v", err)
	}
	if _, err := a.Translate(requestWith(nil), []byte(`{not json`)); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad json should be invalid, got %v", err)
	}
	if _, err := a.Translate(requestWith(nil), []byte(`{"action": "created"}`)); !errors.Is(err, ErrInvalid) {
		t.Errorf("missing fields should be invalid, got %v", err)
	}
}

func TestPayloadService(t *testing.T) {
	tests := map[string]string{
		`{"service": "a"}`:              "a",
		`{"service_name": "b"}`:         "b",
		`"{\"serviceName\":\"c\"}"`:     "c",
		`{"app": "d"}`:                  "d",
		`""`:                            "",
		`{"other": 1}`:                  "",
		`42`:                            "",
		``:                              "",
		`{"service": {"nested": true}}`: "",
	}
	for raw, want := range tests {
		if got := payloadService([]byte(raw)); got != want {
			t.Errorf("payloadService(%s) = %q, want %q", raw, got, want)
		}
	}
}

func TestGitLabDeployment(t *testing.T) {
	a := NewGitLabAdapter(fixedNow)
	event := translateOne(t, a, requestWith(map[string]string{"X-Gitlab-Event": "Deployment Hook"}), fixture(t, "gitlab_deployment_success.json"))

	if event.ShortType() != cdevents.KindServiceDeployed || event.Context.ID != "gitlab-deployment-42-15-success" {
		t.Errorf("type/id = %s/%s", event.Context.Type, event.Context.ID)
	}
	if !event.Context.Timestamp.Equal(time.Date(2026, 1, 15, 12, 30, 0, 0, time.UTC)) {
		t.Errorf("timestamp = %s", event.Context.Timestamp)
	}
	d := cdevents.ToDeployment(event)
	if d.Service != "payments" || d.Environment != "production" || d.Version != "279484c09fbe" {
		t.Errorf("service/env/version = %s/%s/%s", d.Service, d.Environment, d.Version)
	}
	if d.CommitSha != "279484c09fbe69ededfced8c1bb6e6d24616b468" || d.Branch != "main" || d.PipelineID != "796" || d.DeployedBy != "gitlab" || d.Author != "root" {
		t.Errorf("deployment = %+v", d)
	}

	failed := strings.Replace(string(fixture(t, "gitlab_deployment_success.json")), `"status": "success"`, `"status": "failed"`, 1)
	event = translateOne(t, a, requestWith(nil), []byte(failed))
	if event.ShortType() != "gitlab-deployment.failed" {
		t.Errorf("failed status should be a custom event, got %s", event.Context.Type)
	}

	running := strings.Replace(string(fixture(t, "gitlab_deployment_success.json")), `"status": "success"`, `"status": "running"`, 1)
	if _, err := a.Translate(requestWith(nil), []byte(running)); !errors.Is(err, ErrIgnored) {
		t.Errorf("running should be ignored, got %v", err)
	}
	if _, err := a.Translate(requestWith(map[string]string{"X-Gitlab-Event": "Push Hook"}), []byte(`{}`)); !errors.Is(err, ErrIgnored) {
		t.Errorf("push hook should be ignored, got %v", err)
	}
	if _, err := a.Translate(requestWith(nil), []byte(`{"object_kind": "pipeline"}`)); !errors.Is(err, ErrIgnored) {
		t.Errorf("other object kinds should be ignored, got %v", err)
	}
	if _, err := a.Translate(requestWith(nil), []byte(`{"object_kind": "deployment"}`)); !errors.Is(err, ErrInvalid) {
		t.Errorf("deployment without status should be invalid, got %v", err)
	}
}

func TestArgoCD(t *testing.T) {
	a := NewArgoCDAdapter(fixedNow)
	event := translateOne(t, a, requestWith(nil), fixture(t, "argocd_succeeded.json"))

	if event.ShortType() != cdevents.KindServiceDeployed || event.Context.ID != "argocd-inventory-0123456789ab-20260115T130000Z" {
		t.Errorf("type/id = %s/%s", event.Context.Type, event.Context.ID)
	}
	d := cdevents.ToDeployment(event)
	if d.Service != "inventory" || d.Environment != "production" || d.Version != "3.1.0" || d.ArtifactID != "registry.example.com/shop/inventory:3.1.0" {
		t.Errorf("deployment = %+v", d)
	}
	if d.CommitSha != "0123456789abcdef0123456789abcdef01234567" || d.Repository != "https://github.com/demo/inventory-deploy" || d.DeployedBy != "argocd" {
		t.Errorf("commit/repo/deployer = %s/%s/%s", d.CommitSha, d.Repository, d.DeployedBy)
	}

	noImages := strings.Replace(strings.Replace(string(fixture(t, "argocd_succeeded.json")), `"environment": "production",`, ``, 1), `"images": ["registry.example.com/shop/inventory:3.1.0"]`, `"images": []`, 1)
	event = translateOne(t, a, requestWith(nil), []byte(noImages))
	d = cdevents.ToDeployment(event)
	if d.Environment != "shop-prod" || d.Version != "0123456789ab" {
		t.Errorf("fallbacks: env=%s version=%s", d.Environment, d.Version)
	}

	failed := strings.Replace(string(fixture(t, "argocd_succeeded.json")), `"phase": "Succeeded"`, `"phase": "Failed"`, 1)
	if event = translateOne(t, a, requestWith(nil), []byte(failed)); event.ShortType() != "argocd-deployment.failed" {
		t.Errorf("failed phase should be custom event, got %s", event.Context.Type)
	}
	running := strings.Replace(string(fixture(t, "argocd_succeeded.json")), `"phase": "Succeeded"`, `"phase": "Running"`, 1)
	if _, err := a.Translate(requestWith(nil), []byte(running)); !errors.Is(err, ErrIgnored) {
		t.Errorf("running phase should be ignored, got %v", err)
	}
	if _, err := a.Translate(requestWith(nil), []byte(`{"phase": "Succeeded"}`)); !errors.Is(err, ErrInvalid) {
		t.Errorf("missing application should be invalid, got %v", err)
	}
}

func TestImageTag(t *testing.T) {
	tests := map[string]string{
		"registry.example.com/shop/inventory:3.1.0": "3.1.0",
		"localhost:5000/app:v2":                     "v2",
		"nginx":                                     "",
		"repo/app@sha256:abc":                       "sha256:abc",
		"localhost:5000/app":                        "",
	}
	for image, want := range tests {
		if got := imageTag([]string{image}); got != want {
			t.Errorf("imageTag(%q) = %q, want %q", image, got, want)
		}
	}
	if imageTag(nil) != "" {
		t.Error("no images should give empty tag")
	}
}

func TestFlux(t *testing.T) {
	a := NewFluxAdapter(fixedNow)
	event := translateOne(t, a, requestWith(nil), fixture(t, "flux_reconciliation_succeeded.json"))

	if event.ShortType() != cdevents.KindServiceDeployed || event.Context.ID != "flux-kustomization-shop-prod-cart-main-sha1-9f8e7d6c5b4a39281706f5e4d3c2b1a0f9e8d7c6" {
		t.Errorf("type/id = %s/%s", event.Context.Type, event.Context.ID)
	}
	d := cdevents.ToDeployment(event)
	if d.Service != "cart" || d.Environment != "production" || d.Version != "9f8e7d6c5b4a" || d.Branch != "main" || d.CommitSha != "9f8e7d6c5b4a39281706f5e4d3c2b1a0f9e8d7c6" {
		t.Errorf("deployment = %+v", d)
	}
	if d.Repository != "https://github.com/demo/cart-deploy" || d.DeployedBy != "flux" {
		t.Errorf("repo/deployer = %s/%s", d.Repository, d.DeployedBy)
	}

	again := translateOne(t, a, requestWith(nil), fixture(t, "flux_reconciliation_succeeded.json"))
	if again.Context.ID != event.Context.ID {
		t.Error("same revision must produce the same id so reconciliations dedupe")
	}

	helm := translateOne(t, a, requestWith(nil), fixture(t, "flux_helmrelease_upgraded.json"))
	d = cdevents.ToDeployment(helm)
	if d.Service != "search" || d.Environment != "shop-staging" || d.Version != "6.5.4" || d.CommitSha != "" {
		t.Errorf("helm release deployment = %+v", d)
	}

	failed := strings.Replace(string(fixture(t, "flux_reconciliation_succeeded.json")), `"reason": "ReconciliationSucceeded"`, `"reason": "HealthCheckFailed"`, 1)
	if event = translateOne(t, a, requestWith(nil), []byte(failed)); event.ShortType() != "flux-deployment.failed" || !strings.HasSuffix(event.Context.ID, "-healthcheckfailed") {
		t.Errorf("failed reason should be a custom event: %s %s", event.Context.Type, event.Context.ID)
	}
	progressing := strings.Replace(string(fixture(t, "flux_reconciliation_succeeded.json")), `"reason": "ReconciliationSucceeded"`, `"reason": "Progressing"`, 1)
	if _, err := a.Translate(requestWith(nil), []byte(progressing)); !errors.Is(err, ErrIgnored) {
		t.Errorf("progressing should be ignored, got %v", err)
	}
	if _, err := a.Translate(requestWith(nil), []byte(`{"reason": "x"}`)); !errors.Is(err, ErrInvalid) {
		t.Errorf("missing object should be invalid, got %v", err)
	}
}

func TestParseFluxRevision(t *testing.T) {
	tests := []struct {
		in, branch, commit, version string
	}{
		{"main@sha1:abcdef0123456789", "main", "abcdef0123456789", "abcdef012345"},
		{"main/abcdef0123456789", "main", "abcdef0123456789", "abcdef012345"},
		{"6.5.4", "", "", "6.5.4"},
		{"v1.2.3-rc.1", "", "", "v1.2.3-rc.1"},
		{"abcdef0123456789", "", "abcdef0123456789", "abcdef012345"},
		{"", "", "", ""},
	}
	for _, tt := range tests {
		branch, commit, version := parseFluxRevision(tt.in)
		if branch != tt.branch || commit != tt.commit || version != tt.version {
			t.Errorf("parseFluxRevision(%q) = %q/%q/%q, want %q/%q/%q", tt.in, branch, commit, version, tt.branch, tt.commit, tt.version)
		}
	}
}

func TestSimple(t *testing.T) {
	a := NewSimpleAdapter(fixedNow)
	event := translateOne(t, a, requestWith(nil), []byte(`{"service": "web", "environment": "production", "version": "v3", "commit": "abc", "repository": "github.com/org/web", "pipelineId": "7", "deployer": "jenkins"}`))
	if event.ShortType() != cdevents.KindServiceDeployed || event.Context.ID != "simple-web-production-v3-20260115T090000Z" {
		t.Errorf("type/id = %s/%s", event.Context.Type, event.Context.ID)
	}
	d := cdevents.ToDeployment(event)
	if d.Service != "web" || d.Environment != "production" || d.Version != "v3" || d.CommitSha != "abc" || d.PipelineID != "7" || d.DeployedBy != "jenkins" || d.ArtifactID != "web:v3" {
		t.Errorf("deployment = %+v", d)
	}

	event = translateOne(t, a, requestWith(nil), []byte(`{"id": "custom-1", "service": "web", "environment": "prod", "commitSha": "0123456789abcdef", "timestamp": "2026-01-15T10:00:00Z"}`))
	d = cdevents.ToDeployment(event)
	if event.Context.ID != "custom-1" || d.Version != "0123456789ab" || !event.Context.Timestamp.Equal(time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("explicit id / short sha version / timestamp: %s %s %s", event.Context.ID, d.Version, event.Context.Timestamp)
	}

	event = translateOne(t, a, requestWith(nil), []byte(`{"service": "web", "environment": "prod", "version": "v4", "status": "failed"}`))
	if event.ShortType() != "simple-deployment.failed" {
		t.Errorf("failed status should be custom event, got %s", event.Context.Type)
	}
	if cdevents.ToChange(event).Kind != "deployment" {
		t.Errorf("failed deployment change kind = %q", cdevents.ToChange(event).Kind)
	}

	for name, body := range map[string]string{
		"missing service": `{"environment": "prod"}`,
		"bad status":      `{"service": "web", "environment": "prod", "status": "meh"}`,
		"bad json":        `{`,
	} {
		if _, err := a.Translate(requestWith(nil), []byte(body)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: expected ErrInvalid, got %v", name, err)
		}
	}
}

func TestVersionFromRef(t *testing.T) {
	tests := []struct {
		ref, sha, version, branch string
	}{
		{"v2.4.0", "abc", "v2.4.0", ""},
		{"refs/tags/1.2.3", "abc", "1.2.3", ""},
		{"main", "abcdef0123456789", "abcdef012345", "main"},
		{"refs/heads/feature/x", "abc", "abc", "feature/x"},
		{"", "", "", ""},
		{"main", "", "main", "main"},
	}
	for _, tt := range tests {
		version, branch := versionFromRef(tt.ref, tt.sha)
		if version != tt.version || branch != tt.branch {
			t.Errorf("versionFromRef(%q,%q) = %q/%q, want %q/%q", tt.ref, tt.sha, version, branch, tt.version, tt.branch)
		}
	}
}

func TestRegistry(t *testing.T) {
	reg := DefaultRegistry()
	names := reg.Names()
	want := []string{"argocd", "flux", "github", "gitlab", "simple"}
	if len(names) != len(want) {
		t.Fatalf("names = %v", names)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Errorf("names[%d] = %s, want %s", i, names[i], want[i])
		}
	}
	if _, ok := reg.Get("GitHub"); !ok {
		t.Error("lookup should be case-insensitive")
	}
	if _, ok := reg.Get("unknown"); ok {
		t.Error("unknown adapter should not resolve")
	}
}

func TestFailedDeploymentEventShape(t *testing.T) {
	event := failedDeploymentEvent("tool", "id-1", "src", fixedNow(), "svc", "prod", "v1", map[string]any{"a": "", "b": "x", "c": nil, "d": 3})
	if event.Context.Type != "dev.cdeventsx.tool-deployment.failed.0.1.0" || event.Subject.Type != "deployment" {
		t.Errorf("event = %+v", event.Context)
	}
	if _, ok := event.CustomData["a"]; ok {
		t.Error("empty strings should be dropped")
	}
	if _, ok := event.CustomData["c"]; ok {
		t.Error("nil values should be dropped")
	}
	if event.CustomData["d"] != 3 || event.CustomData["changeType"] != "deployment" {
		t.Errorf("custom data = %v", event.CustomData)
	}
	if event.Subject.Content["status"] != models.DeploymentStatusFailed {
		t.Error("content status should be failed")
	}
}
