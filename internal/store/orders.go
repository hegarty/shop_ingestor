// Package store persists normalized orders to PostgreSQL.
package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hegarty/shop_platform/event"

	"github.com/hegarty/shop_ingestor/internal/normalize"
)

// OrderStore upserts normalized orders, keyed on (tenant_id,
// shopify_order_id) — reprocessing the same order (a duplicate webhook that
// slipped past idempotency, or a deliberate reconciliation re-fetch) is
// always safe.
type OrderStore struct {
	pool *pgxpool.Pool
}

func NewOrderStore(pool *pgxpool.Pool) *OrderStore {
	return &OrderStore{pool: pool}
}

// UpsertOrder resolves the Collective partner (if any) and writes the order
// row, its attribution and its lines in one transaction. The order's lines
// are replaced, so an edit or refund in Shopify is reflected exactly.
// sourceEventID is the RawEnvelope.event_id that produced this write,
// recorded for traceability back to the raw archive.
func (s *OrderStore) UpsertOrder(ctx context.Context, tenantID string, attrs event.OrderAttributes, detail normalize.Detail, sourceEventID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var partnerID *int64
	if attrs.CollectivePartnerName != nil {
		id, err := upsertCollectivePartner(ctx, tx, tenantID, *attrs.CollectivePartnerName)
		if err != nil {
			return err
		}
		partnerID = &id
	}

	a := detail.Attribution
	var orderID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO orders (
			tenant_id, shopify_order_id, order_number,
			created_at, updated_at, processed_at,
			currency,
			gross_sales, discounts, returns, net_sales, shipping, tax, total_sales,
			channel, collective_partner_id,
			financial_status, fulfillment_status,
			classification_version, source_event_id, raw_metadata,
			journey_ready, last_visit_source, last_visit_source_type, last_visit_at,
			last_visit_referrer_host, last_visit_landing_path,
			utm_source, utm_medium, utm_campaign, utm_content, utm_term,
			attribution_channel, attribution_version
		) VALUES (
			$1, $2, $3,
			$4, $5, $6,
			$7,
			$8, $9, $10, $11, $12, $13, $14,
			$15, $16,
			$17, $18,
			$19, $20, $21,
			$22, $23, $24, $25,
			$26, $27,
			$28, $29, $30, $31, $32,
			$33, $34
		)
		ON CONFLICT (tenant_id, shopify_order_id) DO UPDATE SET
			order_number             = EXCLUDED.order_number,
			updated_at               = EXCLUDED.updated_at,
			processed_at             = EXCLUDED.processed_at,
			gross_sales              = EXCLUDED.gross_sales,
			discounts                = EXCLUDED.discounts,
			returns                  = EXCLUDED.returns,
			net_sales                = EXCLUDED.net_sales,
			shipping                 = EXCLUDED.shipping,
			tax                      = EXCLUDED.tax,
			total_sales              = EXCLUDED.total_sales,
			channel                  = EXCLUDED.channel,
			collective_partner_id    = EXCLUDED.collective_partner_id,
			financial_status         = EXCLUDED.financial_status,
			fulfillment_status       = EXCLUDED.fulfillment_status,
			classification_version   = EXCLUDED.classification_version,
			source_event_id          = EXCLUDED.source_event_id,
			raw_metadata             = EXCLUDED.raw_metadata,
			journey_ready            = EXCLUDED.journey_ready,
			last_visit_source        = EXCLUDED.last_visit_source,
			last_visit_source_type   = EXCLUDED.last_visit_source_type,
			last_visit_at            = EXCLUDED.last_visit_at,
			last_visit_referrer_host = EXCLUDED.last_visit_referrer_host,
			last_visit_landing_path  = EXCLUDED.last_visit_landing_path,
			utm_source               = EXCLUDED.utm_source,
			utm_medium               = EXCLUDED.utm_medium,
			utm_campaign             = EXCLUDED.utm_campaign,
			utm_content              = EXCLUDED.utm_content,
			utm_term                 = EXCLUDED.utm_term,
			attribution_channel      = EXCLUDED.attribution_channel,
			attribution_version      = EXCLUDED.attribution_version
		RETURNING id
	`,
		tenantID, attrs.ShopifyOrderID, attrs.OrderNumber,
		attrs.CreatedAt, attrs.UpdatedAt, attrs.ProcessedAt,
		attrs.Currency,
		attrs.GrossSales.DecimalString(), attrs.Discounts.DecimalString(), attrs.Returns.DecimalString(),
		attrs.NetSales.DecimalString(), attrs.Shipping.DecimalString(), attrs.Tax.DecimalString(), attrs.TotalSales.DecimalString(),
		string(attrs.Channel), partnerID,
		attrs.FinancialStatus, attrs.FulfillmentStatus,
		attrs.ClassificationVersion, sourceEventID, attrs.RawMetadata,
		a.Ready, a.Source, a.SourceType, a.OccurredAt,
		a.ReferrerHost, a.LandingPath,
		a.UTMSource, a.UTMMedium, a.UTMCampaign, a.UTMContent, a.UTMTerm,
		a.Channel, a.AttributionVersion,
	).Scan(&orderID)
	if err != nil {
		return fmt.Errorf("store: upsert order %s: %w", attrs.ShopifyOrderID, err)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM order_line_items WHERE order_id = $1`, orderID); err != nil {
		return fmt.Errorf("store: clear lines of order %s: %w", attrs.ShopifyOrderID, err)
	}
	for _, l := range detail.Lines {
		if _, err := tx.Exec(ctx, `
			INSERT INTO order_line_items (
				order_id, tenant_id, shopify_line_item_id, title, quantity, price,
				variant_id, product_id, sku, variant_title, current_quantity,
				original_total, discounts, net_sales
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		`, orderID, tenantID, l.ShopifyLineItemID, l.Title, l.Quantity, l.UnitPrice.DecimalString(),
			l.VariantID, l.ProductID, l.SKU, l.VariantTitle, l.CurrentQuantity,
			l.OriginalTotal.DecimalString(), l.Discounts.DecimalString(), l.NetSales.DecimalString(),
		); err != nil {
			return fmt.Errorf("store: insert line %s of order %s: %w", l.ShopifyLineItemID, attrs.ShopifyOrderID, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit order %s: %w", attrs.ShopifyOrderID, err)
	}
	return nil
}

func upsertCollectivePartner(ctx context.Context, tx pgx.Tx, tenantID, name string) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `
		INSERT INTO collective_partners (tenant_id, name) VALUES ($1, $2)
		ON CONFLICT (tenant_id, name) DO UPDATE SET name = EXCLUDED.name
		RETURNING id
	`, tenantID, name).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("store: upsert collective partner %q: %w", name, err)
	}
	return id, nil
}
