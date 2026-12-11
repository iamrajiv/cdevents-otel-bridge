/*
Package storage provides the abstraction for persisting everything the
bridge knows.

This file carries the tenant through a context. Authentication resolves an
API key to a tenant and stores it with WithTenant; every storage method reads
it back with TenantFrom and scopes keys or rows accordingly. Requests without
a tenant (open mode, health checks, background jobs) use DefaultTenant.
*/
package storage

import (
	"context"
	"strings"
)

const DefaultTenant = "default"

type tenantKey struct{}

func WithTenant(ctx context.Context, tenant string) context.Context {
	tenant = strings.TrimSpace(tenant)
	if tenant == "" {
		tenant = DefaultTenant
	}
	return context.WithValue(ctx, tenantKey{}, tenant)
}

func TenantFrom(ctx context.Context) string {
	if ctx == nil {
		return DefaultTenant
	}
	if tenant, ok := ctx.Value(tenantKey{}).(string); ok && tenant != "" {
		return tenant
	}
	return DefaultTenant
}
