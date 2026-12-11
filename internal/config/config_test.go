/*
Unit tests for configuration loading, layering and validation.
*/
package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDefaultIsValid(t *testing.T) {
	if err := Default().Validate(); err != nil {
		t.Errorf("Default() should validate: %v", err)
	}
}

func TestLoadWithoutFileUsesDefaults(t *testing.T) {
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load(\"\") failed: %v", err)
	}
	if cfg.Server.Port != 8080 || cfg.Storage.Type != StorageMemory || cfg.Log.Format != LogFormatJSON {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("expected error for missing file")
	}
}

func TestLoadInvalidYAML(t *testing.T) {
	path := writeConfig(t, "server: [not a map")
	if _, err := Load(path); err == nil {
		t.Error("expected error for invalid YAML")
	}
}

func TestLoadPartialFileKeepsDefaults(t *testing.T) {
	path := writeConfig(t, "server:\n  port: 9090\nlog:\n  level: debug\n")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.Server.Port != 9090 {
		t.Errorf("Port = %d, want 9090", cfg.Server.Port)
	}
	if cfg.Server.Host != "0.0.0.0" {
		t.Errorf("Host = %q, want default", cfg.Server.Host)
	}
	if cfg.Log.Level != "debug" || cfg.Log.Format != LogFormatJSON {
		t.Errorf("Log = %+v, want debug/json", cfg.Log)
	}
	if cfg.Storage.RedisTTL != 86400 {
		t.Errorf("RedisTTL = %d, want default 86400", cfg.Storage.RedisTTL)
	}
	if cfg.OTel.ServiceName != "cdevents-otel-bridge" || !cfg.OTel.Insecure {
		t.Errorf("OTel = %+v, want defaults", cfg.OTel)
	}
}

func TestLoadFullFile(t *testing.T) {
	path := writeConfig(t, `
server:
  host: "127.0.0.1"
  port: 8181
storage:
  type: redis
  redisURL: redis://localhost:6379/1
  redisTTL: 3600
otel:
  enabled: true
  endpoint: collector:4317
  insecure: false
  serviceName: bridge-test
log:
  level: warn
  format: text
`)

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.Server.Host != "127.0.0.1" || cfg.Server.Port != 8181 {
		t.Errorf("Server = %+v", cfg.Server)
	}
	if cfg.Storage.Type != StorageRedis || cfg.Storage.RedisURL != "redis://localhost:6379/1" || cfg.Storage.TTL() != time.Hour {
		t.Errorf("Storage = %+v", cfg.Storage)
	}
	if !cfg.OTel.Enabled || cfg.OTel.Endpoint != "collector:4317" || cfg.OTel.Insecure || cfg.OTel.ServiceName != "bridge-test" {
		t.Errorf("OTel = %+v", cfg.OTel)
	}
	if cfg.Log.Level != "warn" || cfg.Log.Format != LogFormatText {
		t.Errorf("Log = %+v", cfg.Log)
	}
}

func TestEnvOverridesFile(t *testing.T) {
	path := writeConfig(t, "server:\n  port: 9090\nstorage:\n  type: memory\n")

	t.Setenv("BRIDGE_HOST", "localhost")
	t.Setenv("BRIDGE_PORT", "7070")
	t.Setenv("BRIDGE_STORAGE_TYPE", "redis")
	t.Setenv("BRIDGE_REDIS_URL", "redis://redis:6379")
	t.Setenv("BRIDGE_REDIS_TTL", "120")
	t.Setenv("BRIDGE_OTEL_ENABLED", "true")
	t.Setenv("BRIDGE_OTEL_ENDPOINT", "jaeger:4317")
	t.Setenv("BRIDGE_OTEL_INSECURE", "false")
	t.Setenv("BRIDGE_OTEL_SERVICE_NAME", "custom")
	t.Setenv("BRIDGE_LOG_LEVEL", "error")
	t.Setenv("BRIDGE_LOG_FORMAT", "text")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.Server.Host != "localhost" || cfg.Server.Port != 7070 {
		t.Errorf("Server = %+v", cfg.Server)
	}
	if cfg.Storage.Type != StorageRedis || cfg.Storage.RedisURL != "redis://redis:6379" || cfg.Storage.RedisTTL != 120 {
		t.Errorf("Storage = %+v", cfg.Storage)
	}
	if !cfg.OTel.Enabled || cfg.OTel.Endpoint != "jaeger:4317" || cfg.OTel.Insecure || cfg.OTel.ServiceName != "custom" {
		t.Errorf("OTel = %+v", cfg.OTel)
	}
	if cfg.Log.Level != "error" || cfg.Log.Format != LogFormatText {
		t.Errorf("Log = %+v", cfg.Log)
	}
}

func TestEnvOverridesApplyWithoutFile(t *testing.T) {
	t.Setenv("BRIDGE_PORT", "1234")
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Port != 1234 {
		t.Errorf("Port = %d, want 1234", cfg.Server.Port)
	}
}

func TestInvalidEnvValues(t *testing.T) {
	tests := []struct {
		name  string
		key   string
		value string
	}{
		{"port", "BRIDGE_PORT", "eighty"},
		{"ttl", "BRIDGE_REDIS_TTL", "1h"},
		{"otel enabled", "BRIDGE_OTEL_ENABLED", "yes please"},
		{"otel insecure", "BRIDGE_OTEL_INSECURE", "maybe"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(tt.key, tt.value)
			if _, err := Load(""); err == nil || !strings.Contains(err.Error(), tt.key) {
				t.Errorf("expected error mentioning %s, got %v", tt.key, err)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Config)
		wantErr string
	}{
		{name: "port too low", mutate: func(c *Config) { c.Server.Port = 0 }, wantErr: "server port"},
		{name: "port too high", mutate: func(c *Config) { c.Server.Port = 70000 }, wantErr: "server port"},
		{name: "unknown storage", mutate: func(c *Config) { c.Storage.Type = "postgres" }, wantErr: "storage type"},
		{name: "redis without url", mutate: func(c *Config) { c.Storage.Type = StorageRedis }, wantErr: "redisURL"},
		{name: "negative ttl", mutate: func(c *Config) { c.Storage.RedisTTL = -1 }, wantErr: "redis TTL"},
		{name: "bad log level", mutate: func(c *Config) { c.Log.Level = "verbose" }, wantErr: "log level"},
		{name: "bad log format", mutate: func(c *Config) { c.Log.Format = "xml" }, wantErr: "log format"},
		{name: "otel without endpoint", mutate: func(c *Config) { c.OTel.Enabled = true; c.OTel.Endpoint = "" }, wantErr: "otel.endpoint"},
		{name: "otel without service name", mutate: func(c *Config) { c.OTel.Enabled = true; c.OTel.ServiceName = "" }, wantErr: "otel.serviceName"},
		{name: "redis with url is valid", mutate: func(c *Config) { c.Storage.Type = StorageRedis; c.Storage.RedisURL = "redis://x" }},
		{name: "otel disabled ignores endpoint", mutate: func(c *Config) { c.OTel.Endpoint = "" }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Default()
			tt.mutate(cfg)
			err := cfg.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("expected error containing %q, got %v", tt.wantErr, err)
			}
		})
	}
}

func TestAuthAndRateLimitConfig(t *testing.T) {
	t.Setenv("MY_KEY", "from-env")
	t.Setenv("MY_SECRET", "hook-secret")
	path := writeConfig(t, `
server:
  rateLimit:
    rps: 20
    burst: 40
auth:
  apiKeys:
    - key: literal-key
      tenant: team-a
      roles: [ingest, read]
    - keyEnv: MY_KEY
      roles: [admin]
  webhooks:
    - name: gh
      scheme: github-sha256
      secretEnv: MY_SECRET
    - scheme: gitlab-token
      secret: token
`)
	t.Setenv("BRIDGE_INGEST_API_KEYS", "env-ingest-1, env-ingest-2")
	t.Setenv("BRIDGE_READ_API_KEYS", "env-read")
	t.Setenv("BRIDGE_ADMIN_API_KEYS", "env-admin")
	t.Setenv("BRIDGE_WEBHOOK_SECRET", "generic")
	t.Setenv("BRIDGE_GITHUB_WEBHOOK_SECRET", "gh-env")
	t.Setenv("BRIDGE_GITLAB_WEBHOOK_TOKEN", "gl-env")
	t.Setenv("BRIDGE_OTEL_LEGACY_ATTRIBUTES", "true")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.Server.RateLimit.RPS != 20 || cfg.Server.RateLimit.Burst != 40 {
		t.Errorf("rate limit = %+v", cfg.Server.RateLimit)
	}
	if !cfg.OTel.LegacyAttributes {
		t.Error("legacy attributes env override not applied")
	}
	if len(cfg.Auth.APIKeys) != 6 {
		t.Fatalf("expected 6 api keys, got %d", len(cfg.Auth.APIKeys))
	}
	if cfg.Auth.APIKeys[1].Key != "from-env" || cfg.Auth.APIKeys[1].Roles[0] != RoleAdmin {
		t.Errorf("keyEnv not resolved: %+v", cfg.Auth.APIKeys[1])
	}
	if cfg.Auth.APIKeys[2].Key != "env-ingest-1" || cfg.Auth.APIKeys[3].Key != "env-ingest-2" || cfg.Auth.APIKeys[4].Roles[0] != RoleRead || cfg.Auth.APIKeys[5].Roles[0] != RoleAdmin {
		t.Errorf("env keys: %+v", cfg.Auth.APIKeys[2:])
	}
	if len(cfg.Auth.Webhooks) != 5 {
		t.Fatalf("expected 5 webhooks, got %d", len(cfg.Auth.Webhooks))
	}
	if cfg.Auth.Webhooks[0].Secret != "hook-secret" || cfg.Auth.Webhooks[1].Name != "gitlab-token" {
		t.Errorf("webhook resolution: %+v", cfg.Auth.Webhooks[:2])
	}
	if cfg.Auth.Webhooks[2].Scheme != SchemeGenericSHA256 || cfg.Auth.Webhooks[3].Scheme != SchemeGitHubSHA256 || cfg.Auth.Webhooks[4].Scheme != SchemeGitLabToken {
		t.Errorf("env webhooks: %+v", cfg.Auth.Webhooks[2:])
	}
}

func TestAuthValidation(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{"empty key", "auth:\n  apiKeys:\n    - roles: [read]\n", "key is empty"},
		{"missing env", "auth:\n  apiKeys:\n    - keyEnv: DOES_NOT_EXIST_XYZ\n      roles: [read]\n", "DOES_NOT_EXIST_XYZ"},
		{"no roles", "auth:\n  apiKeys:\n    - key: k\n", "at least one role"},
		{"bad role", "auth:\n  apiKeys:\n    - key: k\n      roles: [root]\n", "invalid role"},
		{"bad scheme", "auth:\n  webhooks:\n    - scheme: md5\n      secret: s\n", "invalid scheme"},
		{"empty secret", "auth:\n  webhooks:\n    - scheme: github-sha256\n", "secret is empty"},
		{"negative rate", "server:\n  rateLimit:\n    rps: -1\n", "rateLimit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, tt.yaml))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("expected error containing %q, got %v", tt.wantErr, err)
			}
		})
	}
	for _, v := range []string{"BRIDGE_RATE_LIMIT_RPS", "BRIDGE_RATE_LIMIT_BURST", "BRIDGE_OTEL_LEGACY_ATTRIBUTES"} {
		t.Run("invalid "+v, func(t *testing.T) {
			t.Setenv(v, "nope")
			if _, err := Load(""); err == nil || !strings.Contains(err.Error(), v) {
				t.Errorf("expected error mentioning %s, got %v", v, err)
			}
		})
	}
}

func TestSinksFromFileAndEnv(t *testing.T) {
	t.Setenv("HOOK_SECRET", "hook-secret")
	t.Setenv("BRIDGE_SLACK_WEBHOOK_URL", "https://hooks.slack.com/services/T/B/x")
	t.Setenv("BRIDGE_GRAFANA_URL", "http://admin:admin@grafana:3000")
	path := writeConfig(t, `
sinks:
  queueSize: 10
  workers: 2
  targets:
    - type: grafana
      url: http://grafana:3000
      token: sa-token
      events: [deployment, rollback]
      environments: [production]
    - name: audit
      type: webhook
      url: https://audit.example.com/hook
      secretEnv: HOOK_SECRET
      timeout: 3
    - type: otlp
      endpoint: collector:4317
      insecure: true
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Sinks.QueueSize != 10 || cfg.Sinks.Workers != 2 || cfg.Sinks.MaxAttempts != 5 {
		t.Fatalf("unexpected dispatcher settings: %+v", cfg.Sinks)
	}
	if len(cfg.Sinks.Targets) != 5 {
		t.Fatalf("expected 3 file sinks and 2 env sinks, got %d", len(cfg.Sinks.Targets))
	}
	grafana := cfg.Sinks.Targets[0]
	if grafana.Name != "grafana" || grafana.Token != "sa-token" || len(grafana.Events) != 2 || grafana.Environments[0] != "production" {
		t.Fatalf("unexpected grafana sink: %+v", grafana)
	}
	audit := cfg.Sinks.Targets[1]
	if audit.Name != "audit" || audit.Secret != "hook-secret" || audit.Timeout != 3 {
		t.Fatalf("unexpected webhook sink: %+v", audit)
	}
	if cfg.Sinks.Targets[2].Name != "otlp" || !cfg.Sinks.Targets[2].Insecure {
		t.Fatalf("unexpected otlp sink: %+v", cfg.Sinks.Targets[2])
	}
	if cfg.Sinks.Targets[3].Type != SinkGrafana || cfg.Sinks.Targets[3].Name != "grafana-env" || cfg.Sinks.Targets[4].Type != SinkSlack {
		t.Fatalf("env sinks missing: %+v", cfg.Sinks.Targets[3:])
	}
}

func TestSinksValidation(t *testing.T) {
	cases := map[string]string{
		"unknown type":       "sinks:\n  targets:\n    - type: pigeon\n",
		"missing url":        "sinks:\n  targets:\n    - type: slack\n",
		"missing token":      "sinks:\n  targets:\n    - type: pagerduty\n",
		"missing endpoint":   "sinks:\n  targets:\n    - type: otlp\n",
		"bad protocol":       "sinks:\n  targets:\n    - type: otlp\n      endpoint: c:4317\n      protocol: smoke\n",
		"bad event":          "sinks:\n  targets:\n    - type: slack\n      url: http://x\n      events: [launch]\n",
		"duplicate names":    "sinks:\n  targets:\n    - type: slack\n      url: http://x\n    - type: slack\n      url: http://y\n",
		"negative timeout":   "sinks:\n  targets:\n    - type: slack\n      url: http://x\n      timeout: -1\n",
		"missing secret env": "sinks:\n  targets:\n    - type: webhook\n      url: http://x\n      secretEnv: DEFINITELY_NOT_SET_FOR_TEST\n",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeConfig(t, content)); err == nil {
				t.Fatalf("expected an error for %s", name)
			}
		})
	}
}
