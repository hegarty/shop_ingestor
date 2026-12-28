DROP INDEX IF EXISTS idx_orders_tenant_attribution;
ALTER TABLE orders
    DROP COLUMN attribution_version,
    DROP COLUMN attribution_channel,
    DROP COLUMN utm_term,
    DROP COLUMN utm_content,
    DROP COLUMN utm_campaign,
    DROP COLUMN utm_medium,
    DROP COLUMN utm_source,
    DROP COLUMN last_visit_landing_path,
    DROP COLUMN last_visit_referrer_host,
    DROP COLUMN last_visit_at,
    DROP COLUMN last_visit_source_type,
    DROP COLUMN last_visit_source,
    DROP COLUMN journey_ready;

DROP INDEX IF EXISTS idx_order_line_items_sku;
DROP INDEX IF EXISTS idx_order_line_items_variant;
COMMENT ON COLUMN order_line_items.price IS NULL;
ALTER TABLE order_line_items
    DROP COLUMN net_sales,
    DROP COLUMN discounts,
    DROP COLUMN original_total,
    DROP COLUMN current_quantity,
    DROP COLUMN variant_title,
    DROP COLUMN sku,
    DROP COLUMN product_id,
    DROP COLUMN variant_id;
