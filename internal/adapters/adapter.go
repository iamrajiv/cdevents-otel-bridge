/*
Package adapters translates the native webhooks of CI/CD and GitOps tools
into CDEvents so teams get deployment tracking without changing their
pipelines.

Each Adapter understands one producer's payload (GitHub deployment_status,
GitLab deployment hooks, Argo CD notifications, Flux notification-controller
events, or the bridge's own "simple deploy" JSON) and returns zero or more
CDEvents that then flow through the normal ingest pipeline. Event ids are
derived deterministically from the producer's identifiers, so a redelivered
webhook becomes a harmless duplicate instead of a second deployment.

Payloads that are valid but not interesting (a ping, a deployment that is
still in progress) return ErrIgnored so the HTTP layer can acknowledge them
with a 200 without storing anything.
*/
package adapters

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
	"github.com/iamrajiv/cdevents-otel-bridge/pkg/models"
)

var (
	ErrIgnored = errors.New("webhook ignored")
	ErrInvalid = errors.New("invalid webhook payload")
)

const (
	serviceDeployedType = "dev.cdevents.service.deployed.0.1.1"
	specVersion         = "0.4.1"
	subjectDeployment   = "deployment"

	keyCommitSha   = "commitSha"
	keyBranch      = "branch"
	keyRepository  = "repository"
	keyDeployer    = "deployer"
	keyAuthor      = "author"
	keyMessage     = "message"
	keyPipelineID  = "pipelineId"
	keyPipelineURL = "pipelineUrl"

	toolGitHub = "github"
	toolGitLab = "gitlab"
	toolArgoCD = "argocd"
	toolFlux   = "flux"
	toolSimple = "simple"

	stateSuccess = "success"
	stateFailed  = "failed"
	stateError   = "error"
)

var semverLike = regexp.MustCompile(`^v?\d+\.\d+(\.\d+)?([-+][0-9A-Za-z.-]+)?$`)

type Adapter interface {
	Name() string
	Translate(r *http.Request, body []byte) ([]*cdevents.CDEvent, error)
}

type Registry struct {
	adapters map[string]Adapter
}

func NewRegistry(adapters ...Adapter) *Registry {
	r := &Registry{adapters: make(map[string]Adapter, len(adapters))}
	for _, a := range adapters {
		r.adapters[a.Name()] = a
	}
	return r
}

func DefaultRegistry() *Registry {
	now := time.Now
	return NewRegistry(
		NewGitHubAdapter(now),
		NewGitLabAdapter(now),
		NewArgoCDAdapter(now),
		NewFluxAdapter(now),
		NewSimpleAdapter(now),
	)
}

func (r *Registry) Get(name string) (Adapter, bool) {
	a, ok := r.adapters[strings.ToLower(name)]
	return a, ok
}

func (r *Registry) Names() []string {
	names := make([]string, 0, len(r.adapters))
	for name := range r.adapters {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func ignored(reason string) error {
	return fmt.Errorf("%w: %s", ErrIgnored, reason)
}

func invalid(reason string) error {
	return fmt.Errorf("%w: %s", ErrInvalid, reason)
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func versionFromRef(ref, sha string) (string, string) {
	ref = strings.TrimPrefix(strings.TrimPrefix(ref, "refs/tags/"), "refs/heads/")
	if ref != "" && semverLike.MatchString(ref) {
		return ref, ""
	}
	if sha != "" {
		return shortSHA(sha), ref
	}
	return ref, ref
}

func deployedEvent(id, source string, ts time.Time, service, environment, version, artifactID string, custom map[string]any) *cdevents.CDEvent {
	content := map[string]any{}
	if environment != "" {
		content["environment"] = map[string]any{"id": environment}
	}
	if artifactID != "" {
		content["artifactId"] = artifactID
	}
	if version != "" {
		content["service"] = map[string]any{"name": service, "version": version}
	}
	return &cdevents.CDEvent{
		Context: cdevents.EventContext{
			Version:   specVersion,
			ID:        id,
			Source:    source,
			Type:      serviceDeployedType,
			Timestamp: ts.UTC(),
		},
		Subject:    cdevents.EventSubject{ID: service, Type: "service", Content: content},
		CustomData: compact(custom),
	}
}

func failedDeploymentEvent(tool, id, source string, ts time.Time, service, environment, version string, custom map[string]any) *cdevents.CDEvent {
	content := map[string]any{"service": service, "status": models.DeploymentStatusFailed}
	if environment != "" {
		content["environment"] = environment
	}
	if version != "" {
		content["version"] = version
	}
	custom["changeType"] = models.ChangeKindDeployment
	if version != "" {
		custom["version"] = version
	}
	return &cdevents.CDEvent{
		Context: cdevents.EventContext{
			Version:   specVersion,
			ID:        id,
			Source:    source,
			Type:      cdevents.CustomType(tool+"-"+subjectDeployment, stateFailed, "0.1.0"),
			Timestamp: ts.UTC(),
		},
		Subject:    cdevents.EventSubject{ID: service, Type: subjectDeployment, Content: content},
		CustomData: compact(custom),
	}
}

func compact(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		switch value := v.(type) {
		case string:
			if value != "" {
				out[k] = value
			}
		case nil:
		default:
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func parseTime(value string, layouts []string, fallback time.Time) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, value); err == nil {
			return t.UTC()
		}
	}
	return fallback
}

func getString(m map[string]any, keys ...string) string {
	current := m
	for i, key := range keys {
		if current == nil {
			return ""
		}
		val, ok := current[key]
		if !ok {
			return ""
		}
		if i == len(keys)-1 {
			switch v := val.(type) {
			case string:
				return v
			case float64:
				if v == float64(int64(v)) {
					return fmt.Sprintf("%d", int64(v))
				}
				return fmt.Sprintf("%v", v)
			case bool:
				return fmt.Sprintf("%t", v)
			}
			return ""
		}
		next, ok := val.(map[string]any)
		if !ok {
			return ""
		}
		current = next
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
