/*
Package otelbridge enriches OpenTelemetry spans with deployment context
obtained from a CDEvents-OTel Bridge.

Add it to any Go service that already uses the OpenTelemetry SDK:

	client := otelbridge.NewClient("http://bridge:8080",
		otelbridge.WithEnvironment("production"))
	resolver := otelbridge.NewCachedResolver(client)
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithBatcher(exporter),
		sdktrace.WithSpanProcessor(otelbridge.NewSpanProcessor(resolver)),
	)

Every span the provider creates then carries the attributes listed in this
file, so a trace in Jaeger or Tempo shows which version, commit and pipeline
produced it.

Attribute names follow the OpenTelemetry semantic conventions for
deployments, version control and CI/CD (deployment.*, vcs.*, cicd.*,
artifact.*). A handful of bridge-specific facts that the conventions do not
cover use the deployment.* and cdevents.* namespaces. LegacyAttributes
produces the names this package emitted before it adopted the conventions,
for dashboards that still key on them. Empty values are omitted so spans
stay compact.
*/
package otelbridge

import (
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/scm"
	"github.com/iamrajiv/cdevents-otel-bridge/pkg/models"
)

const (
	DeploymentEnvironmentNameKey = attribute.Key("deployment.environment.name")
	DeploymentIDKey              = attribute.Key("deployment.id")
	DeploymentNameKey            = attribute.Key("deployment.name")
	DeploymentStatusKey          = attribute.Key("deployment.status")
	DeploymentKindKey            = attribute.Key("deployment.kind")
	DeploymentDeployedAtKey      = attribute.Key("deployment.deployed_at")
	DeploymentDeployedByKey      = attribute.Key("deployment.deployed_by")
	DeploymentAgeSecondsKey      = attribute.Key("deployment.age_seconds")
	DeploymentRecentKey          = attribute.Key("deployment.recent")
	VCSRefHeadRevisionKey        = attribute.Key("vcs.ref.head.revision")
	VCSRefHeadNameKey            = attribute.Key("vcs.ref.head.name")
	VCSRepositoryURLFullKey      = attribute.Key("vcs.repository.url.full")
	VCSRepositoryNameKey         = attribute.Key("vcs.repository.name")
	VCSChangeIDKey               = attribute.Key("vcs.change.id")
	CICDPipelineRunIDKey         = attribute.Key("cicd.pipeline.run.id")
	CICDPipelineRunURLFullKey    = attribute.Key("cicd.pipeline.run.url.full")
	ArtifactVersionKey           = attribute.Key("artifact.version")
	ArtifactPurlKey              = attribute.Key("artifact.purl")
	ArtifactHashKey              = attribute.Key("artifact.hash")
	CDEventsEventIDKey           = attribute.Key("cdevents.event.id")

	LegacyDeploymentVersionKey     = attribute.Key("deployment.version")
	LegacyDeploymentCommitKey      = attribute.Key("deployment.commit")
	LegacyDeploymentEnvironmentKey = attribute.Key("deployment.environment")
	LegacyDeploymentPipelineIDKey  = attribute.Key("deployment.pipeline_id")
	LegacyDeploymentRepositoryKey  = attribute.Key("deployment.repository")
	LegacyDeploymentBranchKey      = attribute.Key("deployment.branch")
	LegacyDeploymentEventIDKey     = attribute.Key("deployment.event_id")
)

func Attributes(d *models.Deployment) []attribute.KeyValue {
	if d == nil {
		return nil
	}

	attrs := make([]attribute.KeyValue, 0, 20)
	add := func(key attribute.Key, value string) {
		if value != "" {
			attrs = append(attrs, key.String(value))
		}
	}

	id := d.ID
	if id == "" {
		id = d.EventID
	}
	status := d.Status
	if status == "" {
		status = models.DeploymentStatusSucceeded
	}

	add(DeploymentEnvironmentNameKey, d.Environment)
	add(DeploymentIDKey, id)
	add(DeploymentNameKey, d.Service)
	add(DeploymentStatusKey, status)
	add(DeploymentKindKey, d.Kind)
	add(VCSRefHeadRevisionKey, d.CommitSha)
	add(VCSRefHeadNameKey, d.Branch)
	if url := scm.NormalizeURL(d.Repository); url != "" {
		add(VCSRepositoryURLFullKey, url)
		add(VCSRepositoryNameKey, scm.RepositoryName(url))
	} else {
		add(VCSRepositoryNameKey, d.Repository)
	}
	add(VCSChangeIDKey, d.ChangeID)
	add(CICDPipelineRunIDKey, d.PipelineID)
	add(CICDPipelineRunURLFullKey, d.PipelineURL)
	add(ArtifactVersionKey, d.Version)
	if strings.HasPrefix(d.ArtifactID, "pkg:") {
		add(ArtifactPurlKey, d.ArtifactID)
	}
	add(ArtifactHashKey, d.ArtifactDigest)
	if !d.DeployedAt.IsZero() {
		add(DeploymentDeployedAtKey, d.DeployedAt.UTC().Format(time.RFC3339))
	}
	add(DeploymentDeployedByKey, d.DeployedBy)
	add(CDEventsEventIDKey, d.EventID)

	return attrs
}

func LegacyAttributes(d *models.Deployment) []attribute.KeyValue {
	if d == nil {
		return nil
	}

	attrs := make([]attribute.KeyValue, 0, 7)
	add := func(key attribute.Key, value string) {
		if value != "" {
			attrs = append(attrs, key.String(value))
		}
	}

	add(LegacyDeploymentVersionKey, d.Version)
	add(LegacyDeploymentCommitKey, d.CommitSha)
	add(LegacyDeploymentEnvironmentKey, d.Environment)
	add(LegacyDeploymentPipelineIDKey, d.PipelineID)
	add(LegacyDeploymentRepositoryKey, d.Repository)
	add(LegacyDeploymentBranchKey, d.Branch)
	add(LegacyDeploymentEventIDKey, d.EventID)

	return attrs
}

func AgeAttributes(d *models.Deployment, now time.Time, recentWindow time.Duration) []attribute.KeyValue {
	if d == nil || d.DeployedAt.IsZero() || recentWindow <= 0 {
		return nil
	}
	age := now.Sub(d.DeployedAt)
	if age < 0 {
		age = 0
	}
	return []attribute.KeyValue{
		DeploymentAgeSecondsKey.Int64(int64(age.Seconds())),
		DeploymentRecentKey.Bool(age < recentWindow),
	}
}
