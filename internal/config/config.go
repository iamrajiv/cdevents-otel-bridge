/*
Package config provides configuration management for the CDEvents-OTel Bridge.

Configuration is resolved in three layers, each overriding the previous one:

 1. Built-in defaults (Default).

 2. An optional YAML file. Keys that are absent keep their default value.

 3. Environment variables:

    BRIDGE_HOST                  server.host
    BRIDGE_PORT                  server.port
    BRIDGE_RATE_LIMIT_RPS        server.rateLimit.rps     (0 disables)
    BRIDGE_RATE_LIMIT_BURST      server.rateLimit.burst
    BRIDGE_STORAGE_TYPE          storage.type             ("memory" or "redis")
    BRIDGE_REDIS_URL             storage.redisURL         (redis://[:password@]host:port[/db])
    BRIDGE_REDIS_TTL             storage.redisTTL         (seconds, 0 = keep forever)
    BRIDGE_OTEL_ENABLED          otel.enabled
    BRIDGE_OTEL_ENDPOINT         otel.endpoint            (host:port or http(s)://host:port)
    BRIDGE_OTEL_INSECURE         otel.insecure            (plain gRPC without TLS)
    BRIDGE_OTEL_SERVICE_NAME     otel.serviceName
    BRIDGE_OTEL_LEGACY_ATTRIBUTES otel.legacyAttributes   (also emit pre-semconv names)
    BRIDGE_LOG_LEVEL             log.level                (debug, info, warn, error)
    BRIDGE_LOG_FORMAT            log.format               (json or text)
    BRIDGE_INGEST_API_KEYS       comma-separated keys with the ingest role
    BRIDGE_READ_API_KEYS         comma-separated keys with the read role
    BRIDGE_ADMIN_API_KEYS        comma-separated keys with the admin role
    BRIDGE_WEBHOOK_SECRET        generic HMAC-SHA256 webhook secret
    BRIDGE_GITHUB_WEBHOOK_SECRET GitHub HMAC-SHA256 webhook secret
    BRIDGE_GITLAB_WEBHOOK_TOKEN  GitLab shared webhook token
    BRIDGE_GRAFANA_URL           adds a Grafana annotation sink (with BRIDGE_GRAFANA_TOKEN)
    BRIDGE_SLACK_WEBHOOK_URL     adds a Slack sink
    BRIDGE_SINK_WEBHOOK_URL      adds a signed generic webhook sink (with BRIDGE_SINK_WEBHOOK_SECRET)
    BRIDGE_SINK_OTLP_ENDPOINT    adds an OTLP log event sink (gRPC, plain text unless a URL says https)

API keys, webhook secrets and sink credentials in the YAML file may
reference an environment variable with keyEnv / secretEnv / tokenEnv /
urlEnv instead of embedding the value. The result
is validated before it is returned so the rest of the program can trust every
field.
*/
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	StorageMemory = "memory"
	StorageRedis  = "redis"

	LogFormatJSON = "json"
	LogFormatText = "text"

	RoleIngest = "ingest"
	RoleRead   = "read"
	RoleAdmin  = "admin"

	SchemeGitHubSHA256  = "github-sha256"
	SchemeGenericSHA256 = "generic-sha256"
	SchemeGitLabToken   = "gitlab-token"

	SinkGrafana   = "grafana"
	SinkHoneycomb = "honeycomb"
	SinkOTLP      = "otlp"
	SinkWebhook   = "webhook"
	SinkSlack     = "slack"
	SinkPagerDuty = "pagerduty"
	SinkCDEvents  = "cdevents"
)

var SinkTypes = []string{SinkGrafana, SinkHoneycomb, SinkOTLP, SinkWebhook, SinkSlack, SinkPagerDuty, SinkCDEvents}

var SinkEvents = []string{"deployment", "rollback", "deployment_failed", "removal", "incident", "incident_resolved", "change", "event"}

type Config struct {
	Server  ServerConfig  `yaml:"server"`
	Storage StorageConfig `yaml:"storage"`
	OTel    OTelConfig    `yaml:"otel"`
	Log     LogConfig     `yaml:"log"`
	Auth    AuthConfig    `yaml:"auth"`
	Sinks   SinksConfig   `yaml:"sinks"`
}

type ServerConfig struct {
	Host      string          `yaml:"host"`
	Port      int             `yaml:"port"`
	RateLimit RateLimitConfig `yaml:"rateLimit"`
}

type RateLimitConfig struct {
	RPS   float64 `yaml:"rps"`
	Burst int     `yaml:"burst"`
}

type StorageConfig struct {
	Type     string `yaml:"type"`
	RedisURL string `yaml:"redisURL,omitempty"`
	RedisTTL int    `yaml:"redisTTL,omitempty"`
}

type OTelConfig struct {
	Enabled          bool   `yaml:"enabled"`
	Endpoint         string `yaml:"endpoint"`
	Insecure         bool   `yaml:"insecure"`
	ServiceName      string `yaml:"serviceName"`
	LegacyAttributes bool   `yaml:"legacyAttributes"`
}

type LogConfig struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

type AuthConfig struct {
	APIKeys  []APIKeyConfig        `yaml:"apiKeys"`
	Webhooks []WebhookSecretConfig `yaml:"webhooks"`
}

type APIKeyConfig struct {
	Key    string   `yaml:"key,omitempty"`
	KeyEnv string   `yaml:"keyEnv,omitempty"`
	Tenant string   `yaml:"tenant,omitempty"`
	Roles  []string `yaml:"roles"`
}

type WebhookSecretConfig struct {
	Name      string `yaml:"name"`
	Scheme    string `yaml:"scheme"`
	Secret    string `yaml:"secret,omitempty"`
	SecretEnv string `yaml:"secretEnv,omitempty"`
	Tenant    string `yaml:"tenant,omitempty"`
}

type SinksConfig struct {
	QueueSize   int          `yaml:"queueSize"`
	Workers     int          `yaml:"workers"`
	MaxAttempts int          `yaml:"maxAttempts"`
	Targets     []SinkConfig `yaml:"targets"`
}

type SinkConfig struct {
	Name         string            `yaml:"name,omitempty"`
	Type         string            `yaml:"type"`
	URL          string            `yaml:"url,omitempty"`
	URLEnv       string            `yaml:"urlEnv,omitempty"`
	Token        string            `yaml:"token,omitempty"`
	TokenEnv     string            `yaml:"tokenEnv,omitempty"`
	Secret       string            `yaml:"secret,omitempty"`
	SecretEnv    string            `yaml:"secretEnv,omitempty"`
	Dataset      string            `yaml:"dataset,omitempty"`
	Endpoint     string            `yaml:"endpoint,omitempty"`
	Protocol     string            `yaml:"protocol,omitempty"`
	Insecure     bool              `yaml:"insecure,omitempty"`
	Headers      map[string]string `yaml:"headers,omitempty"`
	Events       []string          `yaml:"events,omitempty"`
	Services     []string          `yaml:"services,omitempty"`
	Environments []string          `yaml:"environments,omitempty"`
	Timeout      int               `yaml:"timeout,omitempty"`
	DashboardUID string            `yaml:"dashboardUID,omitempty"`
	PanelID      int               `yaml:"panelId,omitempty"`
}

func Default() *Config {
	return &Config{
		Server: ServerConfig{
			Host: "0.0.0.0",
			Port: 8080,
		},
		Storage: StorageConfig{
			Type:     StorageMemory,
			RedisTTL: 86400,
		},
		OTel: OTelConfig{
			Enabled:     false,
			Endpoint:    "localhost:4317",
			Insecure:    true,
			ServiceName: "cdevents-otel-bridge",
		},
		Log: LogConfig{
			Level:  "info",
			Format: LogFormatJSON,
		},
		Sinks: SinksConfig{
			QueueSize:   1024,
			Workers:     4,
			MaxAttempts: 5,
		},
	}
}

func Load(path string) (*Config, error) {
	cfg := Default()

	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("failed to read config file: %w", err)
		}
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("failed to parse config file %s: %w", path, err)
		}
	}

	if err := applyEnvOverrides(cfg); err != nil {
		return nil, err
	}

	if err := cfg.resolveSecrets(); err != nil {
		return nil, err
	}

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}

	return cfg, nil
}

func (c *Config) Validate() error {
	if c.Server.Port <= 0 || c.Server.Port > 65535 {
		return fmt.Errorf("invalid server port: %d", c.Server.Port)
	}
	if c.Server.RateLimit.RPS < 0 || c.Server.RateLimit.Burst < 0 {
		return errors.New("server.rateLimit values must not be negative")
	}

	switch c.Storage.Type {
	case StorageMemory:
	case StorageRedis:
		if c.Storage.RedisURL == "" {
			return errors.New("redis storage requires storage.redisURL to be set")
		}
	default:
		return fmt.Errorf("invalid storage type: %q (must be %q or %q)", c.Storage.Type, StorageMemory, StorageRedis)
	}

	if c.Storage.RedisTTL < 0 {
		return fmt.Errorf("invalid redis TTL: %d (must be >= 0)", c.Storage.RedisTTL)
	}

	switch c.Log.Level {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("invalid log level: %q (must be debug, info, warn, or error)", c.Log.Level)
	}

	switch c.Log.Format {
	case LogFormatJSON, LogFormatText:
	default:
		return fmt.Errorf("invalid log format: %q (must be json or text)", c.Log.Format)
	}

	if c.OTel.Enabled {
		if c.OTel.Endpoint == "" {
			return errors.New("otel.endpoint is required when otel is enabled")
		}
		if c.OTel.ServiceName == "" {
			return errors.New("otel.serviceName is required when otel is enabled")
		}
	}

	for i, key := range c.Auth.APIKeys {
		if key.Key == "" {
			return fmt.Errorf("auth.apiKeys[%d]: key is empty (set key or keyEnv)", i)
		}
		if len(key.Roles) == 0 {
			return fmt.Errorf("auth.apiKeys[%d]: at least one role is required", i)
		}
		for _, role := range key.Roles {
			switch role {
			case RoleIngest, RoleRead, RoleAdmin:
			default:
				return fmt.Errorf("auth.apiKeys[%d]: invalid role %q (must be ingest, read, or admin)", i, role)
			}
		}
	}

	for i, hook := range c.Auth.Webhooks {
		switch hook.Scheme {
		case SchemeGitHubSHA256, SchemeGenericSHA256, SchemeGitLabToken:
		default:
			return fmt.Errorf("auth.webhooks[%d]: invalid scheme %q (must be github-sha256, generic-sha256, or gitlab-token)", i, hook.Scheme)
		}
		if hook.Secret == "" {
			return fmt.Errorf("auth.webhooks[%d]: secret is empty (set secret or secretEnv)", i)
		}
	}

	return c.Sinks.validate()
}

func (s SinksConfig) validate() error {
	if s.QueueSize < 0 || s.Workers < 0 || s.MaxAttempts < 0 {
		return errors.New("sinks.queueSize, sinks.workers and sinks.maxAttempts must not be negative")
	}
	names := make(map[string]int, len(s.Targets))
	for i, sink := range s.Targets {
		if !containsString(SinkTypes, sink.Type) {
			return fmt.Errorf("sinks.targets[%d]: invalid type %q (must be one of %s)", i, sink.Type, strings.Join(SinkTypes, ", "))
		}
		if previous, dup := names[sink.Name]; dup {
			return fmt.Errorf("sinks.targets[%d]: name %q is already used by sinks.targets[%d]; set a distinct name", i, sink.Name, previous)
		}
		names[sink.Name] = i
		switch sink.Type {
		case SinkGrafana, SinkSlack, SinkWebhook, SinkCDEvents:
			if sink.URL == "" {
				return fmt.Errorf("sinks.targets[%d] (%s): url is required (set url or urlEnv)", i, sink.Type)
			}
		case SinkHoneycomb, SinkPagerDuty:
			if sink.Token == "" {
				return fmt.Errorf("sinks.targets[%d] (%s): token is required (set token or tokenEnv)", i, sink.Type)
			}
		case SinkOTLP:
			if sink.Endpoint == "" {
				return fmt.Errorf("sinks.targets[%d] (otlp): endpoint is required", i)
			}
			switch sink.Protocol {
			case "", "grpc", "http":
			default:
				return fmt.Errorf("sinks.targets[%d] (otlp): invalid protocol %q (grpc or http)", i, sink.Protocol)
			}
		}
		for _, event := range sink.Events {
			if !containsString(SinkEvents, event) {
				return fmt.Errorf("sinks.targets[%d]: unknown event kind %q (must be one of %s)", i, event, strings.Join(SinkEvents, ", "))
			}
		}
		if sink.Timeout < 0 {
			return fmt.Errorf("sinks.targets[%d]: timeout must not be negative", i)
		}
	}
	return nil
}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func (s StorageConfig) TTL() time.Duration {
	return time.Duration(s.RedisTTL) * time.Second
}

func (c *Config) resolveSecrets() error {
	for i := range c.Auth.APIKeys {
		key := &c.Auth.APIKeys[i]
		if key.Key == "" && key.KeyEnv != "" {
			key.Key = os.Getenv(key.KeyEnv)
			if key.Key == "" {
				return fmt.Errorf("auth.apiKeys[%d]: environment variable %s is not set", i, key.KeyEnv)
			}
		}
	}
	for i := range c.Auth.Webhooks {
		hook := &c.Auth.Webhooks[i]
		if hook.Secret == "" && hook.SecretEnv != "" {
			hook.Secret = os.Getenv(hook.SecretEnv)
			if hook.Secret == "" {
				return fmt.Errorf("auth.webhooks[%d]: environment variable %s is not set", i, hook.SecretEnv)
			}
		}
		if hook.Name == "" {
			hook.Name = hook.Scheme
		}
	}
	for i := range c.Sinks.Targets {
		sink := &c.Sinks.Targets[i]
		if err := resolveEnv(&sink.URL, sink.URLEnv, fmt.Sprintf("sinks.targets[%d].urlEnv", i)); err != nil {
			return err
		}
		if err := resolveEnv(&sink.Token, sink.TokenEnv, fmt.Sprintf("sinks.targets[%d].tokenEnv", i)); err != nil {
			return err
		}
		if err := resolveEnv(&sink.Secret, sink.SecretEnv, fmt.Sprintf("sinks.targets[%d].secretEnv", i)); err != nil {
			return err
		}
		if sink.Name == "" {
			sink.Name = sink.Type
		}
	}
	return nil
}

func resolveEnv(value *string, envName, field string) error {
	if *value != "" || envName == "" {
		return nil
	}
	*value = os.Getenv(envName)
	if *value == "" {
		return fmt.Errorf("%s: environment variable %s is not set", field, envName)
	}
	return nil
}

func splitList(value string) []string {
	var result []string
	for _, item := range strings.Split(value, ",") {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

func applyEnvOverrides(cfg *Config) error {
	if v := os.Getenv("BRIDGE_HOST"); v != "" {
		cfg.Server.Host = v
	}

	if v := os.Getenv("BRIDGE_PORT"); v != "" {
		port, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("invalid BRIDGE_PORT %q: %w", v, err)
		}
		cfg.Server.Port = port
	}

	if v := os.Getenv("BRIDGE_RATE_LIMIT_RPS"); v != "" {
		rps, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return fmt.Errorf("invalid BRIDGE_RATE_LIMIT_RPS %q: %w", v, err)
		}
		cfg.Server.RateLimit.RPS = rps
	}

	if v := os.Getenv("BRIDGE_RATE_LIMIT_BURST"); v != "" {
		burst, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("invalid BRIDGE_RATE_LIMIT_BURST %q: %w", v, err)
		}
		cfg.Server.RateLimit.Burst = burst
	}

	if v := os.Getenv("BRIDGE_STORAGE_TYPE"); v != "" {
		cfg.Storage.Type = v
	}

	if v := os.Getenv("BRIDGE_REDIS_URL"); v != "" {
		cfg.Storage.RedisURL = v
	}

	if v := os.Getenv("BRIDGE_REDIS_TTL"); v != "" {
		ttl, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("invalid BRIDGE_REDIS_TTL %q: %w", v, err)
		}
		cfg.Storage.RedisTTL = ttl
	}

	if v := os.Getenv("BRIDGE_OTEL_ENABLED"); v != "" {
		enabled, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid BRIDGE_OTEL_ENABLED %q: %w", v, err)
		}
		cfg.OTel.Enabled = enabled
	}

	if v := os.Getenv("BRIDGE_OTEL_ENDPOINT"); v != "" {
		cfg.OTel.Endpoint = v
	}

	if v := os.Getenv("BRIDGE_OTEL_INSECURE"); v != "" {
		insecure, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid BRIDGE_OTEL_INSECURE %q: %w", v, err)
		}
		cfg.OTel.Insecure = insecure
	}

	if v := os.Getenv("BRIDGE_OTEL_SERVICE_NAME"); v != "" {
		cfg.OTel.ServiceName = v
	}

	if v := os.Getenv("BRIDGE_OTEL_LEGACY_ATTRIBUTES"); v != "" {
		legacy, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid BRIDGE_OTEL_LEGACY_ATTRIBUTES %q: %w", v, err)
		}
		cfg.OTel.LegacyAttributes = legacy
	}

	if v := os.Getenv("BRIDGE_LOG_LEVEL"); v != "" {
		cfg.Log.Level = v
	}

	if v := os.Getenv("BRIDGE_LOG_FORMAT"); v != "" {
		cfg.Log.Format = v
	}

	for _, key := range splitList(os.Getenv("BRIDGE_INGEST_API_KEYS")) {
		cfg.Auth.APIKeys = append(cfg.Auth.APIKeys, APIKeyConfig{Key: key, Roles: []string{RoleIngest}})
	}
	for _, key := range splitList(os.Getenv("BRIDGE_READ_API_KEYS")) {
		cfg.Auth.APIKeys = append(cfg.Auth.APIKeys, APIKeyConfig{Key: key, Roles: []string{RoleRead}})
	}
	for _, key := range splitList(os.Getenv("BRIDGE_ADMIN_API_KEYS")) {
		cfg.Auth.APIKeys = append(cfg.Auth.APIKeys, APIKeyConfig{Key: key, Roles: []string{RoleAdmin}})
	}
	if v := os.Getenv("BRIDGE_WEBHOOK_SECRET"); v != "" {
		cfg.Auth.Webhooks = append(cfg.Auth.Webhooks, WebhookSecretConfig{Name: "generic", Scheme: SchemeGenericSHA256, Secret: v})
	}
	if v := os.Getenv("BRIDGE_GITHUB_WEBHOOK_SECRET"); v != "" {
		cfg.Auth.Webhooks = append(cfg.Auth.Webhooks, WebhookSecretConfig{Name: "github", Scheme: SchemeGitHubSHA256, Secret: v})
	}
	if v := os.Getenv("BRIDGE_GITLAB_WEBHOOK_TOKEN"); v != "" {
		cfg.Auth.Webhooks = append(cfg.Auth.Webhooks, WebhookSecretConfig{Name: "gitlab", Scheme: SchemeGitLabToken, Secret: v})
	}

	if v := os.Getenv("BRIDGE_GRAFANA_URL"); v != "" {
		cfg.Sinks.Targets = append(cfg.Sinks.Targets, SinkConfig{Name: "grafana-env", Type: SinkGrafana, URL: v, Token: os.Getenv("BRIDGE_GRAFANA_TOKEN")})
	}
	if v := os.Getenv("BRIDGE_SLACK_WEBHOOK_URL"); v != "" {
		cfg.Sinks.Targets = append(cfg.Sinks.Targets, SinkConfig{Name: "slack-env", Type: SinkSlack, URL: v})
	}
	if v := os.Getenv("BRIDGE_SINK_WEBHOOK_URL"); v != "" {
		cfg.Sinks.Targets = append(cfg.Sinks.Targets, SinkConfig{Name: "webhook-env", Type: SinkWebhook, URL: v, Secret: os.Getenv("BRIDGE_SINK_WEBHOOK_SECRET")})
	}
	if v := os.Getenv("BRIDGE_SINK_OTLP_ENDPOINT"); v != "" {
		cfg.Sinks.Targets = append(cfg.Sinks.Targets, SinkConfig{Name: "otlp-env", Type: SinkOTLP, Endpoint: v, Protocol: "grpc", Insecure: true})
	}

	return nil
}
