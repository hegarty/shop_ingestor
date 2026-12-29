package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Tenant is the single tenant this deployment serves (ADR-0007) and its
// Shopify store.
type Tenant struct {
	ID, Name, Timezone, ShopDomain string
}

// RegisterTenant makes sure the tenant and its shop domain are recorded,
// at start-up of the reconciler and the ingestor: orders reference
// tenants(id), and webhooks are routed to a tenant by shop domain
// (shopify_stores). Nothing else creates these rows, so on a fresh database
// every order upsert failed its foreign key. Existing rows are left as they
// are; a shop domain already registered to another tenant is an error,
// never re-pointed.
func RegisterTenant(ctx context.Context, pool *pgxpool.Pool, t Tenant) error {
	if strings.TrimSpace(t.ID) == "" || strings.TrimSpace(t.Timezone) == "" || strings.TrimSpace(t.ShopDomain) == "" {
		return fmt.Errorf("store: tenant needs an ID, a timezone and a shop domain")
	}
	if t.Name == "" {
		t.Name = t.ID
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: register tenant: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx,
		`INSERT INTO tenants (id, name, timezone) VALUES ($1, $2, $3) ON CONFLICT (id) DO NOTHING`,
		t.ID, t.Name, t.Timezone); err != nil {
		return fmt.Errorf("store: register tenant %s: %w", t.ID, err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO shopify_stores (tenant_id, shop_domain) VALUES ($1, $2) ON CONFLICT (shop_domain) DO NOTHING`,
		t.ID, t.ShopDomain); err != nil {
		return fmt.Errorf("store: register shop %s: %w", t.ShopDomain, err)
	}
	var owner string
	if err := tx.QueryRow(ctx, `SELECT tenant_id FROM shopify_stores WHERE shop_domain = $1`, t.ShopDomain).Scan(&owner); err != nil {
		return fmt.Errorf("store: register shop %s: %w", t.ShopDomain, err)
	}
	if owner != t.ID {
		return fmt.Errorf("store: shop %s is registered to tenant %q, not %q", t.ShopDomain, owner, t.ID)
	}
	return tx.Commit(ctx)
}

// Backfilled reports whether a full-history run has completed for the shop
// with no failed order. Until then each reconciler run backfills.
func Backfilled(ctx context.Context, pool *pgxpool.Pool, shopDomain string) (bool, error) {
	var at *time.Time
	if err := pool.QueryRow(ctx, `SELECT backfilled_at FROM shopify_stores WHERE shop_domain = $1`, shopDomain).Scan(&at); err != nil {
		return false, fmt.Errorf("store: backfill state for %s: %w", shopDomain, err)
	}
	return at != nil, nil
}

// MarkBackfilled records that a full-history run completed cleanly.
func MarkBackfilled(ctx context.Context, pool *pgxpool.Pool, shopDomain string, at time.Time) error {
	tag, err := pool.Exec(ctx, `UPDATE shopify_stores SET backfilled_at = $2 WHERE shop_domain = $1`, shopDomain, at)
	if err != nil {
		return fmt.Errorf("store: mark %s backfilled: %w", shopDomain, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("store: mark %s backfilled: shop not registered", shopDomain)
	}
	return nil
}
