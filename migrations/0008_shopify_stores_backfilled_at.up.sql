-- When the reconciler last completed a full-history run (the backfill) for
-- the shop without a single failed order. NULL: not yet, so the next run
-- fetches the whole history again (shop_docs ADR-0021).
ALTER TABLE shopify_stores ADD COLUMN backfilled_at TIMESTAMPTZ;
