/*
Package api provides the HTTP API for the CDEvents-OTel Bridge.

This file implements authentication and authorization:

  - API keys, presented as "Authorization: Bearer <key>" or "X-API-Key",
    each mapped to a tenant and a set of roles (ingest, read, admin).
  - Webhook signatures for producers that cannot send an API key:
    GitHub-style HMAC-SHA256 in X-Hub-Signature-256, a generic HMAC-SHA256
    in X-Bridge-Signature-256, and GitLab's shared token in X-Gitlab-Token.

Each capability is "open" until at least one credential grants it: with no
ingest keys and no webhook secrets, anyone can post events; with no read or
admin keys, anyone can query. Once a credential exists for a capability the
corresponding routes require it. Every comparison is constant time, and the
resolved tenant is placed in the request context for the storage layer.
*/
package api

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/signature"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/storage"
)

const (
	RoleIngest = "ingest"
	RoleRead   = "read"
	RoleAdmin  = "admin"

	SchemeGitHubSHA256  = "github-sha256"
	SchemeGenericSHA256 = "generic-sha256"
	SchemeGitLabToken   = "gitlab-token"

	headerAPIKey          = "X-API-Key"
	headerGitHubSignature = "X-Hub-Signature-256"
	headerBridgeSignature = "X-Bridge-Signature-256"
	headerGitLabToken     = "X-Gitlab-Token"
)

var (
	ErrUnauthenticated = errors.New("authentication required")
	ErrForbidden       = errors.New("insufficient permissions")
)

type APIKey struct {
	Key    string
	Tenant string
	Roles  []string
}

type WebhookSecret struct {
	Name   string
	Scheme string
	Secret string
	Tenant string
}

type AuthConfig struct {
	APIKeys  []APIKey
	Webhooks []WebhookSecret
}

type Principal struct {
	Name   string
	Tenant string
	Roles  []string
}

func (p Principal) HasRole(role string) bool {
	for _, r := range p.Roles {
		if r == role || r == RoleAdmin {
			return true
		}
	}
	return false
}

type Authenticator struct {
	keys     []APIKey
	webhooks []WebhookSecret
	ingest   bool
	read     bool
}

func NewAuthenticator(cfg AuthConfig) *Authenticator {
	a := &Authenticator{}
	for _, key := range cfg.APIKeys {
		if key.Key == "" {
			continue
		}
		if key.Tenant == "" {
			key.Tenant = storage.DefaultTenant
		}
		a.keys = append(a.keys, key)
		principal := Principal{Roles: key.Roles}
		if principal.HasRole(RoleIngest) {
			a.ingest = true
		}
		if principal.HasRole(RoleRead) {
			a.read = true
		}
	}
	for _, hook := range cfg.Webhooks {
		if hook.Secret == "" {
			continue
		}
		if hook.Tenant == "" {
			hook.Tenant = storage.DefaultTenant
		}
		a.webhooks = append(a.webhooks, hook)
		a.ingest = true
	}
	return a
}

func (a *Authenticator) IngestOpen() bool {
	return a == nil || !a.ingest
}

func (a *Authenticator) ReadOpen() bool {
	return a == nil || !a.read
}

func anonymous() Principal {
	return Principal{Name: "anonymous", Tenant: storage.DefaultTenant, Roles: []string{RoleIngest, RoleRead}}
}

func bearerOrAPIKey(r *http.Request) string {
	if auth := r.Header.Get("Authorization"); auth != "" {
		parts := strings.SplitN(auth, " ", 2)
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			return strings.TrimSpace(parts[1])
		}
	}
	return strings.TrimSpace(r.Header.Get(headerAPIKey))
}

func (a *Authenticator) lookupKey(presented string) (Principal, bool) {
	if presented == "" {
		return Principal{}, false
	}
	var found *APIKey
	for i := range a.keys {
		if subtle.ConstantTimeCompare([]byte(a.keys[i].Key), []byte(presented)) == 1 {
			found = &a.keys[i]
		}
	}
	if found == nil {
		return Principal{}, false
	}
	return Principal{Name: "api-key", Tenant: found.Tenant, Roles: found.Roles}, true
}

func (a *Authenticator) AuthorizeRead(r *http.Request) (Principal, error) {
	if a.ReadOpen() {
		if p, ok := a.lookupKey(bearerOrAPIKey(r)); ok {
			return p, nil
		}
		return anonymous(), nil
	}
	p, ok := a.lookupKey(bearerOrAPIKey(r))
	if !ok {
		return Principal{}, ErrUnauthenticated
	}
	if !p.HasRole(RoleRead) {
		return Principal{}, ErrForbidden
	}
	return p, nil
}

func (a *Authenticator) AuthorizeIngest(r *http.Request, body []byte) (Principal, error) {
	if p, ok := a.lookupKey(bearerOrAPIKey(r)); ok {
		if !p.HasRole(RoleIngest) {
			return Principal{}, ErrForbidden
		}
		return p, nil
	}
	if p, ok := a.verifyWebhook(r, body); ok {
		return p, nil
	}
	if a.IngestOpen() {
		return anonymous(), nil
	}
	return Principal{}, ErrUnauthenticated
}

func (a *Authenticator) verifyWebhook(r *http.Request, body []byte) (Principal, bool) {
	for _, hook := range a.webhooks {
		var ok bool
		switch hook.Scheme {
		case SchemeGitHubSHA256:
			ok = verifyHMAC(r.Header.Get(headerGitHubSignature), hook.Secret, body)
		case SchemeGenericSHA256:
			ok = verifyHMAC(r.Header.Get(headerBridgeSignature), hook.Secret, body)
		case SchemeGitLabToken:
			token := r.Header.Get(headerGitLabToken)
			ok = token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(hook.Secret)) == 1
		}
		if ok {
			return Principal{Name: "webhook:" + hook.Name, Tenant: hook.Tenant, Roles: []string{RoleIngest}}, true
		}
	}
	return Principal{}, false
}

func verifyHMAC(presented, secret string, body []byte) bool {
	return signature.Verify(presented, secret, body)
}

func SignBody(secret string, body []byte) string {
	return signature.Sign(secret, body)
}

func (a *Authenticator) RequireRead(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, err := a.AuthorizeRead(r)
		if err != nil {
			respondAuthError(w, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(storage.WithTenant(r.Context(), principal.Tenant)))
	})
}

func respondAuthError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrForbidden) {
		respondError(w, http.StatusForbidden, "forbidden", "The credential does not grant this operation")
		return
	}
	w.Header().Set("WWW-Authenticate", `Bearer realm="cdevents-otel-bridge"`)
	respondError(w, http.StatusUnauthorized, "unauthorized", "A valid API key or webhook signature is required")
}
