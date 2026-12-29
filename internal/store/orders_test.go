package store

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hegarty/shop_platform/db"
	"github.com/hegarty/shop_platform/event"
	"github.com/hegarty/shop_platform/money"

	"github.com/hegarty/shop_ingestor/internal/normalize"
	"github.com/hegarty/shop_ingestor/migrations"
)

func freePort(t *testing.T) uint32 {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return uint32(l.Addr().(*net.TCPAddr).Port)
}

// migrated starts a throwaway Postgres with every migration applied.
func migrated(t *testing.T) (*pgxpool.Pool, []db.Migration) {
	t.Helper()
	port := freePort(t)
	pg := embeddedpostgres.NewDatabase(embeddedpostgres.DefaultConfig().Version(embeddedpostgres.V16).Port(port).
		RuntimePath(t.TempDir()).DataPath(t.TempDir()).Logger(nil))
	if err := pg.Start(); err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = pg.Stop() })
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, fmt.Sprintf("postgres://postgres:postgres@127.0.0.1:%d/postgres?sslmode=disable", port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ms, err := db.LoadMigrations(migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.MigrateTable(ctx, pool, ms, migrations.Table); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var shared int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_name='schema_migrations'`).Scan(&shared); err != nil || shared != 0 {
		t.Fatalf("migrations recorded in the shared schema_migrations table (%d, %v)", shared, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO tenants (id, name, timezone) VALUES ('devmoto', 'DevMoto', 'America/New_York')`); err != nil {
		t.Fatal(err)
	}
	return pool, ms
}

func amt(s string) money.Amount {
	a, err := money.FromDecimalString(s)
	if err != nil {
		panic(err)
	}
	return a
}

func sp(s string) *string { return &s }

// TestUpsertOrder_StoresLinesAndAttributionAndReplacesThemOnUpdate: an
// order is written with its lines (variant, SKU, quantities, discounts,
// net sales) and last-visit attribution in one transaction; re-upserting
// after a refund or edit replaces the lines rather than adding to them.
// Migration 0007 also rolls back cleanly.
func TestUpsertOrder_StoresLinesAndAttributionAndReplacesThemOnUpdate(t *testing.T) {
	pool, ms := migrated(t)
	ctx := context.Background()
	st := NewOrderStore(pool)
	created := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	attrs := event.OrderAttributes{
		ShopifyOrderID: "gid://shopify/Order/9", OrderNumber: "#1009", CreatedAt: created, UpdatedAt: created, Currency: "USD",
		GrossSales: amt("272.00"), Discounts: amt("15.50"), NetSales: amt("256.50"), TotalSales: amt("256.50"),
		Channel: event.ChannelShop, FinancialStatus: "paid", FulfillmentStatus: "unfulfilled", ClassificationVersion: 1, RawMetadata: []byte(`{}`),
	}
	visit := created.Add(-time.Hour)
	detail := normalize.Detail{
		Lines: []normalize.Line{
			{ShopifyLineItemID: "L1", Title: "Foot Pegs", VariantID: sp("gid://shopify/ProductVariant/2002"), ProductID: sp("gid://shopify/Product/1002"),
				SKU: sp("PEG-UB-BK"), VariantTitle: sp("Black"), Quantity: 3, CurrentQuantity: 3,
				UnitPrice: amt("89.00"), OriginalTotal: amt("267.00"), Discounts: amt("15.50"), NetSales: amt("251.50")},
			{ShopifyLineItemID: "L2", Title: "Old sample", Quantity: 1, CurrentQuantity: 1, UnitPrice: amt("5.00"), OriginalTotal: amt("5.00"), NetSales: amt("5.00")},
		},
		Attribution: normalize.Attribution{Ready: true, Source: sp("google"), SourceType: sp("AD"), OccurredAt: &visit,
			ReferrerHost: sp("www.google.com"), LandingPath: sp("/products/pegs"), UTMSource: sp("google"), UTMMedium: sp("cpc"), UTMCampaign: sp("winter"),
			Channel: normalize.ChannelPaidSearch, AttributionVersion: 1},
	}
	if err := st.UpsertOrder(ctx, "devmoto", attrs, detail, "evt-1"); err != nil {
		t.Fatal(err)
	}

	var n, qty, cur int
	var sku, net, disc, channel, medium, host string
	var ready bool
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM order_line_items`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("lines: %d, %v", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT sku, quantity, current_quantity, net_sales::text, discounts::text FROM order_line_items
		WHERE tenant_id='devmoto' AND variant_id='gid://shopify/ProductVariant/2002'`).Scan(&sku, &qty, &cur, &net, &disc); err != nil {
		t.Fatal(err)
	}
	if sku != "PEG-UB-BK" || qty != 3 || cur != 3 || net != "251.50" || disc != "15.50" {
		t.Errorf("line: %s %d %d %s %s", sku, qty, cur, net, disc)
	}
	if err := pool.QueryRow(ctx, `SELECT attribution_channel, utm_medium, last_visit_referrer_host, journey_ready FROM orders`).Scan(&channel, &medium, &host, &ready); err != nil {
		t.Fatal(err)
	}
	if channel != "paid_search" || medium != "cpc" || host != "www.google.com" || !ready {
		t.Errorf("attribution: %s %s %s %v", channel, medium, host, ready)
	}

	// One peg refunded and the sample removed: lines are replaced.
	detail.Lines = detail.Lines[:1]
	detail.Lines[0].CurrentQuantity, detail.Lines[0].NetSales = 2, amt("167.67")
	detail.Attribution = normalize.Attribution{Channel: normalize.ChannelUnknown, AttributionVersion: 1}
	if err := st.UpsertOrder(ctx, "devmoto", attrs, detail, "evt-2"); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*), sum(current_quantity), sum(net_sales)::text FROM order_line_items`).Scan(&n, &cur, &net); err != nil {
		t.Fatal(err)
	}
	if n != 1 || cur != 2 || net != "167.67" {
		t.Errorf("after update: %d lines, %d units, %s net", n, cur, net)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM orders`).Scan(&n); err != nil || n != 1 {
		t.Errorf("orders: %d, %v", n, err)
	}

	// An invalid channel is refused by the schema, and nothing is half-written.
	detail.Attribution.Channel = "tv"
	if err := st.UpsertOrder(ctx, "devmoto", attrs, detail, "evt-3"); err == nil {
		t.Error("an unknown channel should be refused")
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM order_line_items`).Scan(&n); err != nil || n != 1 {
		t.Errorf("a failed upsert changed the lines: %d, %v", n, err)
	}

	// 0008 then 0007 roll back cleanly.
	if err := db.RollbackTable(ctx, pool, ms, 2, migrations.Table); err != nil {
		t.Fatalf("roll back 0008 and 0007: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_name='shopify_stores' AND column_name='backfilled_at'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("0008 down left backfilled_at: %d, %v", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_name='orders' AND column_name='attribution_channel'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("0007 down left attribution_channel: %d, %v", n, err)
	}
}

// TestRegisterTenant_CreatesOnceAndNeverRepointsAShop: the tenant and its
// shop domain are created on a fresh database and left alone afterwards;
// a shop domain already owned by another tenant is refused.
func TestRegisterTenant_CreatesOnceAndNeverRepointsAShop(t *testing.T) {
	pool, _ := migrated(t)
	ctx := context.Background()
	t1 := Tenant{ID: "acme", Name: "Acme", Timezone: "America/Chicago", ShopDomain: "acme.myshopify.com"}
	for i := 0; i < 2; i++ {
		if err := RegisterTenant(ctx, pool, t1); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}
	if got, err := NewStoreResolver(pool).ResolveTenant(ctx, "acme.myshopify.com"); err != nil || got != "acme" {
		t.Fatalf("%q, %v", got, err)
	}
	if done, err := Backfilled(ctx, pool, "acme.myshopify.com"); err != nil || done {
		t.Errorf("a new shop is not backfilled: %v %v", done, err)
	}
	if err := MarkBackfilled(ctx, pool, "acme.myshopify.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if done, err := Backfilled(ctx, pool, "acme.myshopify.com"); err != nil || !done {
		t.Errorf("marked shop should be backfilled: %v %v", done, err)
	}
	if err := MarkBackfilled(ctx, pool, "nobody.myshopify.com", time.Now()); err == nil {
		t.Error("marking an unregistered shop should fail")
	}
	// "devmoto" already exists (seeded by migrated) with another name: kept.
	if err := RegisterTenant(ctx, pool, Tenant{ID: "devmoto", Timezone: "UTC", ShopDomain: "zz.myshopify.com"}); err != nil {
		t.Fatal(err)
	}
	var name, tz string
	if err := pool.QueryRow(ctx, `SELECT name, timezone FROM tenants WHERE id='devmoto'`).Scan(&name, &tz); err != nil || name != "DevMoto" || tz != "America/New_York" {
		t.Errorf("existing tenant changed: %q %q %v", name, tz, err)
	}
	if err := RegisterTenant(ctx, pool, Tenant{ID: "devmoto", Timezone: "UTC", ShopDomain: "acme.myshopify.com"}); err == nil || !strings.Contains(err.Error(), "registered to tenant") {
		t.Errorf("re-pointing a shop should fail: %v", err)
	}
	if err := RegisterTenant(ctx, pool, Tenant{ID: "x"}); err == nil {
		t.Error("a tenant without timezone or shop should fail")
	}
}
