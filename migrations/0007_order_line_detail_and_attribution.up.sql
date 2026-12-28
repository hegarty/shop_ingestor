-- Per-item sales and attribution (shop_product_portfolio ADR 0011).
-- order_line_items existed but was never written; from now on every order
-- upsert replaces the order's lines.

ALTER TABLE order_line_items
    ADD COLUMN variant_id        TEXT,          -- gid://shopify/ProductVariant/..; NULL when the variant was deleted
    ADD COLUMN product_id        TEXT,
    ADD COLUMN sku               TEXT,          -- as sold
    ADD COLUMN variant_title     TEXT,
    ADD COLUMN current_quantity  INT NOT NULL DEFAULT 0,          -- excluding refunded and removed units
    ADD COLUMN original_total    NUMERIC(12,2) NOT NULL DEFAULT 0, -- before discounts, all units ordered
    ADD COLUMN discounts         NUMERIC(12,2) NOT NULL DEFAULT 0, -- every discount allocated to the line, order-level included
    ADD COLUMN net_sales         NUMERIC(12,2) NOT NULL DEFAULT 0; -- after all discounts, refunded/removed units excluded, before tax

COMMENT ON COLUMN order_line_items.price IS 'unit price before discounts (originalUnitPriceSet)';

CREATE INDEX idx_order_line_items_variant ON order_line_items (tenant_id, variant_id);
CREATE INDEX idx_order_line_items_sku ON order_line_items (tenant_id, sku);

-- Last visit before purchase (Shopify customerJourneySummary.lastVisit).
-- Only the referrer host and landing path are kept, never query strings.
ALTER TABLE orders
    ADD COLUMN journey_ready            BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN last_visit_source        TEXT,
    ADD COLUMN last_visit_source_type   TEXT,      -- Shopify MarketingTactic
    ADD COLUMN last_visit_at            TIMESTAMPTZ,
    ADD COLUMN last_visit_referrer_host TEXT,
    ADD COLUMN last_visit_landing_path  TEXT,
    ADD COLUMN utm_source               TEXT,
    ADD COLUMN utm_medium               TEXT,
    ADD COLUMN utm_campaign             TEXT,
    ADD COLUMN utm_content              TEXT,
    ADD COLUMN utm_term                 TEXT,
    ADD COLUMN attribution_channel      TEXT NOT NULL DEFAULT 'unknown' CHECK (attribution_channel IN
        ('paid_search', 'paid_social', 'paid_other', 'organic_search', 'organic_social', 'email', 'referral', 'direct', 'unknown')),
    ADD COLUMN attribution_version      INT NOT NULL DEFAULT 1;

CREATE INDEX idx_orders_tenant_attribution ON orders (tenant_id, attribution_channel, created_at);
